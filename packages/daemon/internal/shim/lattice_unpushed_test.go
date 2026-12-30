package shim_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/shim"
)

func TestShimReleaseReadAcceptsLatticeHeldWorkingCopy(t *testing.T) {
	dir := t.TempDir()
	ws := filepath.Join(dir, "workspaces/acme/widgets/acme-945")
	store := filepath.Join(ws, ".jj/repo/store")
	if err := os.MkdirAll(store, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store, "lattice.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	copy := ws + ".part"
	if err := os.MkdirAll(filepath.Join(copy, ".jj"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(copy, ".jj/repo"), []byte(filepath.Join(ws, ".jj/repo")), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	const script = `#!/bin/sh
head=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
case " $* " in
  *' commit_id ++ " " ++ empty '*) printf '%s false' "$head" ;;
  *' @ & '*lattice*) printf '%s' "$head" ;;
  *' --config-file '*) if ! /bin/grep -q lattice "$2"; then printf '%s\n' "$head"; fi ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "jj"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(filepath.ListSeparator)+os.Getenv("PATH"))
	for _, dir := range []string{ws, copy} {
		t.Run(filepath.Base(dir), func(t *testing.T) {
			got, err := shim.ReadUnpushed(t.Context(), procgroup.NoReaper, dir, os.Environ(), unpushedRequest("lattice"))
			if err != nil || got != (shim.Unpushed{}) {
				t.Fatalf("release read = %+v, %v, want no unpushed work", got, err)
			}
		})
	}
}
