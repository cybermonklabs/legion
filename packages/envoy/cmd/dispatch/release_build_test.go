package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheReleaseBuildIsTheStampedCommitOrTheExecutablesHash(t *testing.T) {
	t.Parallel()
	const commit = "0123456789abcdef0123456789abcdef01234567"
	const helloHash = "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"
	const worldHash = "486ea46224d1bb4fb680f34f7c9ad96a8f24ec88be73ea8e5a6c65260e9cb8a7"
	dir := t.TempDir()
	hello := filepath.Join(dir, "hello")
	world := filepath.Join(dir, "world")
	if err := os.WriteFile(hello, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(world, []byte("world"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, stamp, exe, want string }{
		{"stamped; executable not needed", commit, filepath.Join(dir, "absent"), commit},
		{"empty", "", hello, helloHash},
		{"non-hex", strings.Repeat("g", 40), hello, helloHash},
		{"uppercase", strings.ToUpper(commit), hello, helloHash},
		{"short", commit[:39], hello, helloHash},
		{"long", commit + "a", hello, helloHash},
		{"different executable", "", world, worldHash},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveReleaseBuild(tc.stamp, tc.exe)
			if err != nil || got != tc.want {
				t.Fatalf("resolveReleaseBuild = %q, %v; want %q, nil", got, err, tc.want)
			}
		})
	}
}
