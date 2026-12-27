package vault

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestVault(t *testing.T) {
	v := Vault{Dir: filepath.Join(t.TempDir(), "new")}
	if got, err := v.Load(); got != "" || err != nil {
		t.Fatalf("empty vault: %q, %v", got, err)
	}
	const token = "tskey-api-NotARealToken"
	if err := v.Save(token); err != nil {
		t.Fatal(err)
	}
	if got, err := v.Load(); got != token || err != nil {
		t.Fatalf("got %q, %v", got, err)
	}
	raw, err := os.ReadFile(v.file())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("tskey")) || bytes.Contains(raw, []byte("RealToken")) {
		t.Fatal("the token is readable in the file")
	}
	raw[len(raw)/2] ^= 1
	os.WriteFile(v.file(), raw, 0o600)
	if got, err := v.Load(); err == nil {
		t.Fatalf("a changed file was accepted: %q", got)
	}
	for range 2 {
		if err := v.Delete(); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := v.Load(); got != "" || err != nil {
		t.Fatalf("after Delete: %q, %v", got, err)
	}
}
