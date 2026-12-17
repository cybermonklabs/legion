//go:build e2e

package prompts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// NewFromRoles composes a copy of the embedded parts as New does, and refuses a copy without a part.
func TestNewFromRolesComposesAsNewAndRefusesAMissingPart(t *testing.T) {
	t.Parallel()
	roles := t.TempDir()
	if err := eachPart(func(name string, body []byte) error {
		path := filepath.Join(roles, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		return os.WriteFile(path, body, 0o600)
	}); err != nil {
		t.Fatal(err)
	}
	embedded, err := New(t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	copied, err := NewFromRoles(t.TempDir(), roles)
	if err != nil {
		t.Fatalf("NewFromRoles: %v", err)
	}
	text := func(c *Composer, compose func(*Composer) ([]string, error)) string {
		paths, err := compose(c)
		if err != nil || len(paths) != 1 {
			t.Fatalf("compose: %q, %v", paths, err)
		}
		body, err := os.ReadFile(paths[0])
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	for _, c := range everyComposition() {
		if got, want := text(copied, c.compose), text(embedded, c.compose); got != want {
			t.Errorf("NewFromRoles composes the %s in %d bytes, want New's %d", c.name, len(got), len(want))
		}
	}
	if err := os.Remove(filepath.Join(roles, podPart)); err != nil {
		t.Fatal(err)
	}
	if _, err := NewFromRoles(t.TempDir(), roles); err == nil || !strings.Contains(err.Error(), podPart) {
		t.Fatalf("NewFromRoles over roles without %s = %v, want a refusal naming it", podPart, err)
	}
}
