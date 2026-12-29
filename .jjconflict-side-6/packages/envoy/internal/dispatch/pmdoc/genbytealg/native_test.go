package genbytealg

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func nativeFixture(t *testing.T, source, assembly string) listedPackage {
	t.Helper()
	dir := t.TempDir()
	for name, data := range map[string]string{"selected.go": source, "selected.s": assembly} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return listedPackage{ImportPath: "crypto/md5", Name: "md5", Dir: dir,
		GoFiles: []string{"selected.go"}, SFiles: []string{"selected.s"}}
}

func TestNativeGuardUsesSelectedEntryDeclarations(t *testing.T) {
	t.Parallel()
	p := nativeFixture(t, "package md5\nfunc selected(p []byte)\nfunc call(p []byte) { f := selected; f(p) }\n", "TEXT ·selected(SB),NOSPLIT,$0\nRET\n")
	if err := os.WriteFile(filepath.Join(p.Dir, "ignored.go"), []byte("package md5\nfunc absent()\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, entries, err := nativeGuardOverlay([]listedPackage{p})
	if err != nil || !slices.Equal(entries[p.ImportPath], []string{"crypto/md5.selected"}) {
		t.Fatalf("selected native entries = %v, %v; want only crypto/md5.selected", entries, err)
	}
	p.GoFiles, p.SFiles = []string{"generic.go"}, nil
	if err := os.WriteFile(filepath.Join(p.Dir, "generic.go"), []byte("package md5\nfunc selected(p []byte) {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, entries, err = nativeGuardOverlay([]listedPackage{p})
	if _, checked := entries[p.ImportPath]; err != nil || !checked || len(entries[p.ImportPath]) != 0 {
		t.Fatalf("generic selected build acquired another architecture's entry: %v, %v", entries, err)
	}
}

func TestNativeGuardRefusesUnrewrittenEntryPaths(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, source, assembly, site string
	}{
		{"missing native definition", "package md5\nfunc selected(p []byte)\n", "TEXT ·other(SB),NOSPLIT,$0\nRET\n", "selected"},
		{"native caller", "package md5\nfunc selected(p []byte)\n", "TEXT ·selected(SB),NOSPLIT,$0\nCALL ·selected(SB)\nRET\n", "selected.s:2"},
		{"linkname alias", "package md5\nimport _ \"unsafe\"\n//go:linkname selected external.native\nfunc selected(p []byte)\n", "TEXT ·selected(SB),NOSPLIT,$0\nRET\n", "selected.go:3"},
		{"unreadable selected source", "package md5\nfunc selected(p []byte)\n", "TEXT ·selected(SB),NOSPLIT,$0\nRET\n", "missing.go"},
		{"offset native caller", "package md5\nfunc selected(p []byte)\n", "TEXT ·selected(SB),NOSPLIT,$0\nMOVQ $·selected+8(SB), AX\nRET\n", "selected.s:2"},
		{"undeclared native entry", "package md5\nfunc selected(p []byte)\n", "TEXT ·selected(SB),NOSPLIT,$0\nRET\nTEXT ·unlisted(SB),NOSPLIT,$0\nRET\n", "selected.s:3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := nativeFixture(t, tc.source, tc.assembly)
			if tc.name == "unreadable selected source" {
				p.GoFiles = append(p.GoFiles, "missing.go")
			}
			if _, _, err := nativeGuardOverlay([]listedPackage{p}); err == nil || !strings.Contains(err.Error(), tc.site) {
				t.Fatalf("unrewritten entry path did not identify %s: %v", tc.site, err)
			}
		})
	}
}

func TestNativeGuardRefusesExternalLinknamePull(t *testing.T) {
	t.Parallel()
	p := nativeFixture(t, "package md5\nfunc selected(p []byte)\n", "TEXT ·selected(SB),NOSPLIT,$0\nRET\n")
	other := nativeFixture(t, "package other\nimport _ \"unsafe\"\n//go:linkname bypass crypto/md5.selected\nfunc bypass(p []byte)\n", "")
	other.ImportPath, other.Name, other.SFiles = "example/other", "other", nil
	if _, _, err := nativeGuardOverlay([]listedPackage{p, other}); err == nil || !strings.Contains(err.Error(), "example/other/selected.go:3") {
		t.Fatalf("external native alias was not refused at its source: %v", err)
	}
}

func TestNativeGuardForwardsIndirectReferences(t *testing.T) {
	t.Parallel()
	assembly := map[string]string{
		"amd64": "TEXT ·selected(SB),NOSPLIT,$0-16\nMOVQ n+0(FP), AX\nINCQ AX\nMOVQ AX, ret+8(FP)\nRET\n",
		"arm64": "TEXT ·selected(SB),NOSPLIT,$0-16\nMOVD n+0(FP), R0\nADD $1, R0\nMOVD R0, ret+8(FP)\nRET\n",
	}[runtime.GOARCH]
	if assembly == "" {
		t.Skip("native counted builds support amd64 and arm64")
	}
	p := nativeFixture(t, `package main
import "example/nativefixture/reader"
func selected(n uint64) uint64
func shadow() uint64 { selected := func(uint64) uint64 { return 99 }; return selected(1) }
func main() {
	reader.Verify(0)
	f := selected
	if selected(4) != 5 || f(6) != 7 || shadow() != 99 { panic("native forwarding changed results") }
	reader.Verify(1)
}
`, "#include \"textflag.h\"\n"+assembly)
	p.Name = "main"
	files, _, err := nativeGuardOverlay([]listedPackage{p})
	if err != nil {
		t.Fatal(err)
	}
	guard := string(files["internal/coverage/cfile/pmdoc_native_guard.go"])
	guard = strings.Replace(guard, "package cfile", "package reader", 1)
	guard = strings.Replace(guard, `"internal/runtime/atomic"`, `"sync/atomic"`, 1)
	for _, suffix := range []string{"Register", "Prepare", "Call", "Return", "Read", "Name"} {
		symbol := "pmdocNativeGuard" + suffix
		guard = strings.Replace(guard, "//go:linkname "+symbol+"\n", "//go:linkname "+symbol+" internal/coverage/cfile."+symbol+"\n", 1)
	}
	guard += `
func Verify(phase int) {
	expected := []string{"crypto/md5.selected"}
	if phase == 0 {
		pmdocNativeGuardRegistered[0] = false
		if pmdocNativeGuardPrepare(expected) == nil || pmdocNativeGuardRead(true) != ^uint64(0) { panic("missing hook accepted") }
		pmdocNativeGuardRegistered[0] = true
		if pmdocNativeGuardPrepare([]string{"unknown"}) == nil { panic("unknown entry accepted") }
		if pmdocNativeGuardPrepare(expected) != nil || pmdocNativeGuardRead(true) != 0 || pmdocNativeGuardRead(false) != 0 { panic("quiet window refused") }
		return
	}
	if pmdocNativeGuardCounts[0].Load() != 2 || pmdocNativeGuardRead(false) != 1 || pmdocNativeGuardName(1) != "crypto/md5.selected" { panic("native invocation lost") }
	if pmdocNativeGuardRead(true) != 0 || pmdocNativeGuardRead(false) != 0 { panic("completed invocation leaked active work") }
	pmdocNativeGuardCall(0)
	if pmdocNativeGuardRead(true) != 1 { panic("preexisting native invocation lost") }
	pmdocNativeGuardReturn(0)
}
`
	if err := os.Mkdir(filepath.Join(p.Dir, "reader"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.Dir, "reader", "reader.go"), []byte(guard), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"selected.go", "pmdoc_native_guard.go"} {
		if err := os.WriteFile(filepath.Join(p.Dir, name), files[filepath.Join(p.ImportPath, name)], 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(p.Dir, "go.mod"), []byte("module example/nativefixture\n\ngo 1.25\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	command := exec.Command("go", "build", "-o", filepath.Join(p.Dir, "fixture"), ".")
	command.Dir = p.Dir
	command.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=", "GOTOOLCHAIN=local")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build native forwarding fixture: %v\n%s", err, output)
	}
	command = exec.Command(filepath.Join(p.Dir, "fixture"))
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("native forwarding fixture: %v\n%s", err, output)
	}
}

func TestNativeGuardUsesEachSelectedSDKArchitecture(t *testing.T) {
	t.Parallel()
	root := goroot(t)
	common := map[string][]string{
		"crypto/md5":                     {"crypto/md5.block"},
		"crypto/internal/fips140/subtle": {"crypto/internal/fips140/subtle.xorBytes"},
		"crypto/internal/fips140/aes/gcm": {
			"crypto/internal/fips140/aes/gcm.gcmAesData", "crypto/internal/fips140/aes/gcm.gcmAesDec",
			"crypto/internal/fips140/aes/gcm.gcmAesEnc", "crypto/internal/fips140/aes/gcm.gcmAesFinish",
			"crypto/internal/fips140/aes/gcm.gcmAesInit",
		},
		"math/big": {"math/big.addMulVVWW", "math/big.addVV", "math/big.lshVU", "math/big.mulAddVWW", "math/big.rshVU", "math/big.subVV"},
	}
	for _, arch := range []string{"amd64", "arm64"} {
		t.Run(arch, func(t *testing.T) {
			args := []string{"list", "-race=false", "-json=ImportPath,Name,Dir,GoFiles,CgoFiles,SFiles,HFiles"}
			for name := range nativeGuardFamilies {
				args = append(args, name)
			}
			command := exec.Command(filepath.Join(root, "bin", "go"), args...)
			command.Env = append(os.Environ(), "GOARCH="+arch, "GOROOT="+root, "GOTOOLCHAIN=local")
			output, err := command.Output()
			if err != nil {
				t.Fatal(err)
			}
			var packages []listedPackage
			for decoder := json.NewDecoder(bytes.NewReader(output)); decoder.More(); {
				var p listedPackage
				if err := decoder.Decode(&p); err != nil {
					t.Fatal(err)
				}
				packages = append(packages, p)
			}
			_, families, err := nativeGuardOverlay(packages)
			if err != nil {
				t.Fatal(err)
			}
			for pkg, want := range common {
				if !slices.Equal(families[pkg], want) {
					t.Fatalf("%s selected entries = %v, want %v", pkg, families[pkg], want)
				}
			}
			want := map[string][]string{
				"crypto/sha1":                    {"crypto/sha1.blockAVX2", "crypto/sha1.blockSHANI"},
				"crypto/internal/fips140/sha512": {"crypto/internal/fips140/sha512.blockAVX2"},
				"hash/crc32":                     {"hash/crc32.castagnoliSSE42", "hash/crc32.castagnoliSSE42Triple", "hash/crc32.ieeeCLMUL"},
				"vendor/golang.org/x/crypto/internal/poly1305": {"vendor/golang.org/x/crypto/internal/poly1305.update"},
				"vendor/golang.org/x/crypto/chacha20poly1305":  {"vendor/golang.org/x/crypto/chacha20poly1305.chacha20Poly1305Open", "vendor/golang.org/x/crypto/chacha20poly1305.chacha20Poly1305Seal"},
			}
			if arch == "arm64" {
				want["crypto/sha1"] = []string{"crypto/sha1.sha1block"}
				want["crypto/internal/fips140/sha512"] = []string{"crypto/internal/fips140/sha512.blockSHA512"}
				want["hash/crc32"] = []string{"hash/crc32.castagnoliUpdate", "hash/crc32.ieeeUpdate"}
				want["vendor/golang.org/x/crypto/internal/poly1305"] = nil
				want["vendor/golang.org/x/crypto/chacha20poly1305"] = nil
			}
			for pkg, entries := range want {
				if got, selected := families[pkg]; !selected || !slices.Equal(got, entries) {
					t.Fatalf("%s selected entries = %v (present %t), want %v", pkg, got, selected, entries)
				}
			}
		})
	}
}
