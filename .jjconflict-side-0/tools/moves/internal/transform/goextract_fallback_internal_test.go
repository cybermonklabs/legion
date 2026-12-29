package transform

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func shimGo(t *testing.T) string {
	t.Helper()
	real, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("no go on PATH (transform_test names the go tool, which with-tools.sh puts on PATH): %v", err)
	}
	root, err := exec.Command(real, "env", "GOROOT").Output()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	listing := filepath.Join(dir, "listing.json")
	shim := filepath.Join(dir, "bin", "go")
	if err := os.MkdirAll(filepath.Dir(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	script := strings.Join([]string{
		"#!/bin/sh",
		"if [ -n \"${GOCACHEPROG:-}\" ]; then",
		"  case \"$1\" in",
		"    env) printf '%s' \"$SHIM_GO_ROOT\" ;;",
		"    list) cat \"$SHIM_GO_LISTING\" ;;",
		"    *) exit 1 ;;",
		"  esac",
		"  exit 0",
		"fi",
		"exec \"$SHIM_GO_REAL\" \"$@\"",
		"",
	}, "\n")
	if err := os.WriteFile(shim, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHIM_GO_ROOT", strings.TrimSpace(string(root)))
	t.Setenv("SHIM_GO_LISTING", listing)
	t.Setenv("SHIM_GO_REAL", real)
	t.Setenv("PATH", filepath.Dir(shim)+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GOCACHEPROG", "/nonexistent/seedcache /nonexistent/seed")
	t.Setenv("SEEDCACHE_GOCACHEPROG", "/nonexistent/seedcache /nonexistent/seed")
	return listing
}

// TestStandardExportsRetriesWithoutTheHelper drives both failures that make standardExports list
// again without the cache helper: a package go could not build, and an export file the listing
// names that is not there. Each case ends with unicode/utf8's real export file, which only the
// second listing, running the declared go, can give. That listing uses the test's own GOCACHE, as a
// carry's does. unicode/utf8 imports nothing, so it compiles one small package, where a package
// with imports would compile each of them too.
func TestStandardExportsRetriesWithoutTheHelper(t *testing.T) {
	for _, tc := range []struct {
		name    string
		listing string
	}{
		{"a package go reports an error for", `{"ImportPath":"unicode/utf8","Standard":true,"Export":"%[1]s","Error":{"Err":"GOCACHEPROG: fork/exec /nonexistent/seedcache: no such file or directory"}}`},
		{"an export file the listing names but does not leave on disk", `{"ImportPath":"unicode/utf8","Standard":true,"Export":"%[1]s.gone"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listing := shimGo(t)
			if err := os.WriteFile(listing, []byte(strings.ReplaceAll(tc.listing, "%[1]s", listing)+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			e := &extraction{names: map[string]pkgName{"unicode/utf8": {"utf8", true}}}
			exports := e.standardExports(t.Context())
			export := exports["unicode/utf8"]
			if export == "" || export == listing || strings.HasSuffix(export, ".gone") {
				t.Fatalf("unicode/utf8's export is %q: standardExports kept the failed listing instead of listing again without the helper", export)
			}
			if info, err := os.Stat(export); err != nil || !info.Mode().IsRegular() {
				t.Fatalf("unicode/utf8's export %q: %v, %v", export, info, err)
			}
			if e.standardUnavailable {
				t.Error("standardUnavailable after a listing that worked")
			}
		})
	}
}

// TestStandardExportsRetriesWhenTheHelperStopsGo covers the third failure: go itself exits
// non-zero, as it does when its cache helper cannot start, so the first listing yields nothing.
func TestStandardExportsRetriesWhenTheHelperStopsGo(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Fatalf("no go on PATH (transform_test names the go tool): %v", err)
	}
	t.Setenv("GOCACHEPROG", "/nonexistent/seedcache")
	t.Setenv("SEEDCACHE_GOCACHEPROG", "/nonexistent/seedcache")
	e := &extraction{names: map[string]pkgName{"unicode/utf8": {"utf8", true}}}
	exports := e.standardExports(t.Context())
	if exports["unicode/utf8"] == "" {
		t.Fatalf("unicode/utf8 has no export: %v", exports)
	}
	if info, err := os.Stat(exports["unicode/utf8"]); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("unicode/utf8's export %q: %v, %v", exports["unicode/utf8"], info, err)
	}
	if e.standardUnavailable {
		t.Error("standardUnavailable after a listing that worked")
	}
}
