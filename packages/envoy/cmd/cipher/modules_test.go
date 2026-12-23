package main

import (
	"debug/buildinfo"
	"debug/elf"
	"debug/gosym"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

// Bazel supplies each binary as a declared input. Plain go test builds the same variants.
func moduleTestBinary(t *testing.T, goos, goarch, without string) string {
	t.Helper()
	command := cmdtest.Command{Name: "agent-secrets-" + goos + "-" + goarch}
	if without != "" {
		command.Flags = []string{"-tags", "cipher_no_" + without}
	}
	if _, declared := os.LookupEnv("ENVOY_TEST_BINARIES"); !declared {
		command.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+goos, "GOARCH="+goarch)
	}
	return cmdtest.BuildCommand(t, command)
}

// These platforms support piping in a value, but not an interactive value prompt.
func TestTheAgentSecretsBinaryBuildsWithoutThePrompt(t *testing.T) {
	t.Parallel()
	for _, target := range []struct{ os, arch string }{{"windows", "amd64"}, {"freebsd", "amd64"}, {"linux", "386"}} {
		t.Run(target.os+"/"+target.arch, func(t *testing.T) {
			t.Parallel()
			binary := moduleTestBinary(t, target.os, target.arch, "")
			if _, err := buildinfo.ReadFile(binary); err != nil {
				t.Fatalf("read Go build info from %s: %v", binary, err)
			}
		})
	}
}

func TestABuildWithoutAStoreLinksNoneOfItsSDK(t *testing.T) {
	t.Parallel()
	defaultFuncs := linkedFunctions(t, moduleTestBinary(t, "linux", "amd64", ""))
	stores := backends.All()
	if len(stores) == 0 {
		t.Fatal("the default build registered no stores")
	}
	for _, store := range stores {
		t.Run(store.ID(), func(t *testing.T) {
			paths := append([]string{reflect.TypeOf(store).PkgPath()}, store.ServiceSDKs()...)
			withoutFuncs := linkedFunctions(t, moduleTestBinary(t, "linux", "amd64", store.ID()))
			for _, path := range paths {
				if !linksPackage(defaultFuncs, path) {
					t.Errorf("control: the default binary links no functions from %s", path)
				}
				if linksPackage(withoutFuncs, path) {
					t.Errorf("the binary built with cipher_no_%s still links %s", store.ID(), path)
				}
			}
		})
	}
}

// Bazel's Go binaries need not carry a module inventory. Read the function table that
// the Go runtime uses for stack traces; it remains present even in a stripped binary.
func linkedFunctions(t *testing.T, binary string) []gosym.Func {
	t.Helper()
	file, err := elf.Open(binary)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	pcln, text := file.Section(".gopclntab"), file.Section(".text")
	if pcln == nil || text == nil {
		t.Fatalf("%s has no Go function table or text section", binary)
	}
	data, err := pcln.Data()
	if err != nil {
		t.Fatal(err)
	}
	table, err := gosym.NewTable(nil, gosym.NewLineTable(data, text.Addr))
	if err != nil {
		t.Fatalf("read Go function table from %s: %v", binary, err)
	}
	if !slices.ContainsFunc(table.Funcs, func(fn gosym.Func) bool { return fn.Name == "main.main" }) {
		t.Fatalf("%s has no main.main in its Go function table", binary)
	}
	return table.Funcs
}

func linksPackage(funcs []gosym.Func, path string) bool {
	return slices.ContainsFunc(funcs, func(fn gosym.Func) bool {
		pkg := fn.PackageName()
		return pkg == path || strings.HasPrefix(pkg, path+"/")
	})
}
