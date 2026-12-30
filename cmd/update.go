package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/mod/semver"
)

// latest is the Go module proxy's answer for a module's newest release.
//
// The proxy rather than the GitHub API because it is the SAME source `go
// install ...@latest` resolves against: if the proxy has not caught up with a
// brand new tag yet, `update` reporting the older version is the truth, since
// installing is exactly what it would get. It also needs no token and has no
// rate limit worth worrying about.
type latest struct {
	Version string    `json:"Version"`
	Time    time.Time `json:"Time"`
}

func fetchLatest(ctx context.Context, module string) (latest, error) {
	var l latest
	// Module paths are case-encoded for the proxy; dragonrun's is all
	// lowercase, but a fork's might not be.
	url := "https://proxy.golang.org/" + escapeModule(module) + "/@latest"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return l, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return l, fmt.Errorf("could not reach the module proxy: %w", err)
	}
	// Closing a response body cannot fail in a way this could act on, but it
	// is not optional either: the connection leaks without it.
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return l, fmt.Errorf("module proxy returned %s for %s — has anything been tagged yet?",
			resp.Status, module)
	}
	if err := json.NewDecoder(resp.Body).Decode(&l); err != nil {
		return l, err
	}
	return l, nil
}

// escapeModule applies the proxy's case encoding: an uppercase letter becomes
// "!" plus its lowercase form, so two paths differing only in case cannot
// collide on a case-insensitive filesystem.
func escapeModule(m string) string {
	var b strings.Builder
	for _, r := range m {
		if r >= 'A' && r <= 'Z' {
			b.WriteByte('!')
			b.WriteRune(r + ('a' - 'A'))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// runningBinary is the file `update` replaces: the one executing right now,
// with symlinks followed so a link on PATH keeps pointing where it did.
func runningBinary() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("could not work out which binary is running: %w", err)
	}
	if self, err = filepath.EvalSymlinks(self); err != nil {
		return "", fmt.Errorf("could not resolve the running binary: %w", err)
	}
	if inGoBuildDir(self) {
		return "", fmt.Errorf("this is running through `go run`, so there is no installed binary to replace")
	}
	return self, nil
}

// inGoBuildDir reports whether path is one `go run` executes from: a
// go-build123 temp directory, or the go-build cache itself, where overwriting
// an entry would corrupt it.
func inGoBuildDir(path string) bool {
	for _, part := range strings.Split(filepath.ToSlash(filepath.Dir(path)), "/") {
		if strings.HasPrefix(part, "go-build") {
			return true
		}
	}
	return false
}

// goInstall runs `go install target` with GOBIN pointed at dir. Overriding it
// is the point: version managers such as mise set GOBIN to a directory
// belonging to one Go version, and a binary left there disappears from PATH
// the next time Go is upgraded.
func goInstall(ctx context.Context, target, dir string) error {
	install := exec.CommandContext(ctx, "go", "install", target)
	install.Env = append(os.Environ(), "GOBIN="+dir)
	install.Stdout, install.Stderr = os.Stderr, os.Stderr // keep stdout clean for scripts
	if err := install.Run(); err != nil {
		return fmt.Errorf("go install failed: %w", err)
	}
	return nil
}

// replaceBinary has install put a new binary in a staging directory, then
// renames it over self.
//
// Staging sits beside self rather than in the system temp directory so the
// rename stays on one filesystem and is atomic: self is always either the
// whole old binary or the whole new one. It also means an unwritable directory
// is reported before anything is downloaded.
func replaceBinary(self string, install func(dir string) error) error {
	staging, err := os.MkdirTemp(filepath.Dir(self), ".dragonrun-update-")
	if err != nil {
		return fmt.Errorf("cannot replace %s, its directory is not writable: %w", self, err)
	}
	defer func() { _ = os.RemoveAll(staging) }()

	if err := install(staging); err != nil {
		return err
	}
	// Take whatever was built rather than assume its name: self may have been
	// renamed, and a fork's module need not be called dragonrun.
	built, err := os.ReadDir(staging)
	if err != nil {
		return err
	}
	if len(built) != 1 {
		return fmt.Errorf("expected one new binary in %s, found %d", staging, len(built))
	}
	if err := os.Rename(filepath.Join(staging, built[0].Name()), self); err != nil {
		return fmt.Errorf("could not replace %s: %w", self, err)
	}
	return nil
}

var updateCheck bool

var updateCmd = &cobra.Command{
	Use:     "update",
	GroupID: groupMachine,
	Short:   "Check for a newer dragonrun and install it",
	Long: `Asks the Go module proxy for the newest tagged release and, unless --check
is given, builds it with ` + "`go install`" + ` and replaces the binary you ran,
wherever that is. GOBIN is ignored, so an update never lands in a second
copy elsewhere on PATH.

It updates the BINARY only. Nothing about the running stack, the registry or
any registered project is touched, and no container is restarted. Run
` + "`dragonrun up`" + ` afterwards if a release changes the embedded stack.

Requires the Go toolchain. If dragonrun came from a release archive instead,
--check still works and prints where to get the new one.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		// Deliberately not load(): checking for a new version is useful on a
		// machine that has never run `dragonrun init`.
		module, current := Module(), Release()

		ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
		defer cancel()
		l, err := fetchLatest(ctx, module)
		if err != nil {
			return err
		}

		fmt.Printf("current  %s\n", current)
		fmt.Printf("latest   %s (%s)\n", l.Version, l.Time.Format("2006-01-02"))

		switch {
		case !semver.IsValid(current):
			// An unstamped or locally built binary has nothing to compare, so
			// treat the release as newer rather than claiming to be current.
			fmt.Printf("\nthis is not a released build — installing %s would replace it\n", l.Version)
		case semver.Compare(current, l.Version) >= 0:
			fmt.Println("\nalready on the latest release")
			return nil
		default:
			fmt.Printf("\n%s is available\n", l.Version)
		}

		target := module + "@" + l.Version
		if updateCheck {
			fmt.Printf("\ninstall it with:\n  dragonrun update\n")
			return nil
		}

		if _, err := exec.LookPath("go"); err != nil {
			return fmt.Errorf("the Go toolchain is not on PATH, so this cannot self-install — "+
				"download the archive for your platform from the release page, or install Go and "+
				"run `go install %s`", target)
		}

		self, err := runningBinary()
		if err != nil {
			return err
		}

		fmt.Printf("\ngo install %s\n", target)
		if err := replaceBinary(self, func(dir string) error {
			return goInstall(cmd.Context(), target, dir)
		}); err != nil {
			return err
		}
		fmt.Printf("\nreplaced %s with %s\n", self, l.Version)
		return nil
	},
}

func init() {
	updateCmd.Flags().BoolVar(&updateCheck, "check", false,
		"report whether an update exists and exit without installing")
	root.AddCommand(updateCmd)
}
