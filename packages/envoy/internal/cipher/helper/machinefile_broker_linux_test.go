// packages/envoy/internal/cipher/helper/machinefile_broker_linux_test.go
//go:build linux

package helper

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cipheraddr"
)

// If this test fails because it is brittle, delete it.
func TestStartRemovesTheTempsASaveLeftUnderALiteralRoot(t *testing.T) {
	t.Parallel()
	for _, tc := range literalRootCases {
		t.Run(tc.name, func(t *testing.T) {
			parent := t.TempDir()
			dir := filepath.Join(parent, tc.root)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "machine.json")
			if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
			left := filepath.Join(dir, ".machine-interrupted.json.tmp")
			if err := os.WriteFile(left, []byte("an interrupted save\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			sibling := ""
			if tc.sibling != "" {
				sibling = filepath.Join(parent, tc.sibling, filepath.Base(left))
				if err := os.MkdirAll(filepath.Dir(sibling), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(sibling, []byte("sibling\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			b := &Broker{URL: cipheraddr.New("http://127.0.0.1:1"), MachineFile: path}
			t.Cleanup(b.Close)
			if err := b.Start(context.Background()); err == nil || errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), MachineFileNamed) {
				t.Fatalf("Start = %v, want the malformed machine file refused", err)
			}
			if b.HasCredential() {
				t.Error("Start installed a credential from the malformed file")
			}
			if _, err := os.Lstat(left); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the interrupted save's temporary file: %v, want it gone", err)
			}
			if body, err := os.ReadFile(path); err != nil || string(body) != "{" {
				t.Errorf("the malformed machine file = %q (%v), want it unchanged", body, err)
			}
			if sibling != "" {
				if body, err := os.ReadFile(sibling); err != nil || string(body) != "sibling\n" {
					t.Errorf("the sibling's temporary file = %q (%v), want it unchanged", body, err)
				}
			}
		})
	}
}
