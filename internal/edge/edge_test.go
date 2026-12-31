package edge

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.dragonsecurity.io/dragonrun/internal/registry"
	"git.dragonsecurity.io/dragonrun/internal/stack"
)

// The leaf lifetime is a per-site setting and the intermediate lifetime is a
// global one, so they are stated in two files. A leaf is truncated to its
// issuer's notAfter, which means a Caddyfile that drifted back to the 7-day
// default would silently shorten every certificate again -- exactly the bug
// these lifetimes were raised to fix.
func TestCaddyfileMatchesIntermediateLifetime(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DRAGONRUN_HOME", dir)
	if _, err := stack.Extract(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "stack", "caddy", "Caddyfile"))
	if err != nil {
		t.Fatal(err)
	}
	want := "intermediate_lifetime " + IntermediateLifetime
	if !strings.Contains(string(b), want) {
		t.Errorf("Caddyfile does not set %q", want)
	}
}

func TestGeneratedSitesCarryCertLifetime(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DRAGONRUN_HOME", dir)

	p := registry.Project{Name: "eyrie", Host: "eyrie.test", Upstream: 3000}
	if err := WriteSite(p); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteServiceSites(&registry.Config{Domain: "test"}); err != nil {
		t.Fatal(err)
	}

	want := "lifetime " + CertLifetime
	for _, name := range []string{"eyrie.caddy", "_services.caddy"} {
		b, err := os.ReadFile(filepath.Join(dir, "caddy", "sites", name))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), want) {
			t.Errorf("%s does not set %q:\n%s", name, want, b)
		}
	}
}

// anyShorterThan is what decides whether an upgraded stack still needs its
// certificates rotated, so it has to be right about the boundary: a full-length
// certificate must not trigger a rotation on every `up`.
func TestAnyShorterThan(t *testing.T) {
	want := 2160 * time.Hour

	cases := []struct {
		name      string
		lifetimes []time.Duration
		short     bool
	}{
		{"caddy's defaults", []time.Duration{12 * time.Hour, 7 * 24 * time.Hour}, true},
		{"leaf rotated, intermediate not", []time.Duration{want, 7 * 24 * time.Hour}, true},
		{"intermediate rotated, leaf cached", []time.Duration{12 * time.Hour, 8760 * time.Hour}, true},
		{"both at full length", []time.Duration{want, 8760 * time.Hour}, false},
		// Caddy signs a moment after it decides the lifetime, so an exact
		// match comes back a few seconds short. That must not count.
		{"a few seconds under", []time.Duration{want - 30*time.Second}, false},
		{"empty bundle", nil, false},
	}
	for _, tc := range cases {
		var bundle []byte
		for _, d := range tc.lifetimes {
			bundle = append(bundle, testCert(t, d)...)
		}
		if got := anyShorterThan(bundle, want); got != tc.short {
			t.Errorf("anyShorterThan(%s) = %v, want %v", tc.name, got, tc.short)
		}
	}
}

// testCert returns a PEM certificate valid for exactly d from now.
func testCert(t *testing.T, d time.Duration) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    now,
		NotAfter:     now.Add(d),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// A project registered before a built-in service existed already holds that
// hostname. Emitting both blocks makes caddy reject its whole config, which
// takes down every site rather than the one in dispute -- so the built-in one
// is dropped and reported instead.
func TestServiceSiteYieldsToAProjectHoldingItsHostname(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DRAGONRUN_HOME", dir)

	c := &registry.Config{Domain: "test", Projects: map[string]registry.Project{
		"auth": {Name: "auth", Host: "auth.test", Upstream: 3000},
	}}
	skipped, err := WriteServiceSites(c)
	if err != nil {
		t.Fatal(err)
	}
	if len(skipped) != 1 || !strings.Contains(skipped[0], "auth.test") {
		t.Fatalf("expected auth.test to be reported as skipped, got %v", skipped)
	}
	b, err := os.ReadFile(filepath.Join(dir, "caddy", "sites", "_services.caddy"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "auth.test {") {
		t.Errorf("_services.caddy still claims auth.test:\n%s", b)
	}
	// The services that were not in dispute must still be there.
	for _, host := range []string{"mail.test {", "bao.test {", "dex.test {"} {
		if !strings.Contains(string(b), host) {
			t.Errorf("_services.caddy is missing %q:\n%s", host, b)
		}
	}
}

func siteAddress(t *testing.T, p registry.Project) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("DRAGONRUN_HOME", dir)
	if err := WriteSite(p); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "caddy", "sites", p.Name+".caddy"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(string(b), "\n")[1]
}

// The wildcard is opt-in: a project without it must not start answering for
// names nobody asked it to serve.
func TestWildcardSiteAddress(t *testing.T) {
	p := registry.Project{Name: "saas", Host: "saas.test", Upstream: 3000}
	if got := siteAddress(t, p); got != "saas.test {" {
		t.Errorf("plain site address = %q", got)
	}
	p.Wildcard = true
	if got := siteAddress(t, p); got != "saas.test, *.saas.test {" {
		t.Errorf("wildcard site address = %q", got)
	}
}

// Caddy spells the wildcard differently on disk. Without the translation
// `status` reports a live wildcard certificate as an orphan.
func TestCertHost(t *testing.T) {
	for dir, want := range map[string]string{
		"saas.test":           "saas.test",
		"wildcard_.saas.test": "*.saas.test",
	} {
		if got := certHost(dir); got != want {
			t.Errorf("certHost(%q) = %q, want %q", dir, got, want)
		}
	}
}
