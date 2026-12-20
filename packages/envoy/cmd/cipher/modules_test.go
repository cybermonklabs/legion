// packages/envoy/cmd/cipher/modules_test.go
//
// What the agent-secrets binary links: none of the Postgres drivers the broker links, and none of
// a store's SDK in a build that leaves that store out.
package main

import (
	"debug/buildinfo"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/testcheckout"
)

// TestTheAgentSecretsBinaryBuildsWithoutThePrompt builds agent-secrets for targets the release does
// not ship and the README says build without the value prompt, a value piped in standing for it:
// Windows, FreeBSD, and a 32-bit Linux architecture. Each target is a build of its own:
// CGO_ENABLED=0, its GOOS and its GOARCH are an environment the package's shared build
// (buildAgentSecrets) is not made in, and no target reuses another's compile, so they build at
// once.
func TestTheAgentSecretsBinaryBuildsWithoutThePrompt(t *testing.T) {
	t.Parallel()
	for _, target := range []struct{ goos, goarch string }{{"windows", "amd64"}, {"freebsd", "amd64"}, {"linux", "386"}} {
		t.Run(target.goos+"/"+target.goarch, func(t *testing.T) {
			t.Parallel()
			cmdtest.BuildCommand(t, cmdtest.Command{Name: "agent-secrets", Env: append(os.Environ(), "CGO_ENABLED=0", "GOOS="+target.goos, "GOARCH="+target.goarch)})
		})
	}
}

// databaseDrivers are the Postgres drivers the broker links and agent-secrets must not: the CLI
// opens no database, and a store keeps what every replica shares through secretstore.Database,
// an interface of plain Go values that names no driver's type, so that the driver stays out of
// the CLI whatever a store needs of the broker's Postgres.
var databaseDrivers = []string{"github.com/jackc/pgx/v5", "github.com/jackc/pgpassfile", "github.com/jackc/pgservicefile", "github.com/jackc/puddle/v2"}

// TestTheAgentSecretsBinaryLinksNoDatabaseDriver: agent-secrets links none of databaseDrivers, for
// each GOOS the release builds it for. The control is the broker, ../cipherd, which links pgx:
// without it a run that linked nothing at all, or a list of drivers no build could ever hold,
// would pass.
//
// The named revert: have a store import a driver (internal/cipher/store, say) and this fails,
// naming the driver and the store that pulled it in.
func TestTheAgentSecretsBinaryLinksNoDatabaseDriver(t *testing.T) {
	t.Parallel()
	for _, goos := range []string{"linux", "darwin"} {
		t.Run(goos, func(t *testing.T) {
			t.Parallel()
			if linked := linkedUnder(t, ".", databaseDrivers, "CGO_ENABLED=0", "GOOS="+goos); len(linked) > 0 {
				t.Errorf("agent-secrets for %s links %q; the CLI opens no database, so no store may pull a driver into it", goos, linked)
			}
		})
	}
	control := linkedUnder(t, filepath.Join("..", "cipherd"), databaseDrivers, "CGO_ENABLED=0", "GOOS=linux")
	if len(control) == 0 {
		t.Error("control: the broker links none of the Postgres drivers either, so this test would pass whatever agent-secrets links")
	}
}

// linkedUnder is each module the command in dir links, built with env, that is or lies under one
// of paths. It reads the modules with go list -deps, as listModules does, compiling nothing.
func linkedUnder(t *testing.T, dir string, paths []string, env ...string) []string {
	t.Helper()
	list := exec.Command("go", "list", "-deps", "-f", "{{.Name}} {{with .Module}}{{.Path}}{{else}}std{{end}}", ".")
	list.Dir = testcheckout.In(t, dir)
	list.Env = append(os.Environ(), env...)
	out, err := list.Output()
	if err != nil {
		t.Fatalf("go list -deps in %s with %q: %v", dir, env, err)
	}
	linked, err := linkedModules(string(out))
	if err != nil {
		t.Fatalf("go list -deps in %s: %v", dir, err)
	}
	var found []string
	for _, module := range linked {
		for _, path := range paths {
			if module == path || strings.HasPrefix(module, path+"/") {
				found = append(found, module)
			}
		}
	}
	return found
}

// TestABuildWithoutAStoreLinksNoneOfItsSDK builds agent-secrets for linux once per registered
// store with that store's tag (cipher_no_<id>), which leaves its registry file out, and holds that
// no module the binary links is or lies under one of the store's ServiceSDKs: a deployment that
// leaves a store out ships none of its SDK. Control: the default build links each store's SDK,
// read with go list -deps under the same environment (listModules), as every other row here reads
// a build's modules.
func TestABuildWithoutAStoreLinksNoneOfItsSDK(t *testing.T) {
	t.Parallel()
	env := []string{"CGO_ENABLED=0", "GOOS=linux"}
	defaultModules := listModules(t, "agent-secrets for linux", ".", env...)

	// The rows run one after another, so that a build cache that lacks the packages they compile
	// under CGO_ENABLED=0 GOOS=linux, such as a dev box's first run, compiles those packages once:
	// the first tagged build compiles them, and the later builds reuse them. At once, each build
	// would compile them again, with three times the CPU beside the package's other parallel tests.
	for _, b := range backends.All() {
		t.Run(b.ID(), func(t *testing.T) {
			sdks := b.ServiceSDKs()
			if len(sdks) > 0 && !slices.ContainsFunc(defaultModules, func(path string) bool { return isSDKModule(path, sdks) }) {
				t.Fatalf("control: the default build links none of %s's SDK %v, so a build without it proves nothing", b.ID(), sdks)
			}
			binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "agent-secrets", Flags: []string{"-tags=cipher_no_" + b.ID()}, Env: append(os.Environ(), env...)})
			if linked := sdkModules(t, binary, sdks); len(linked) > 0 {
				t.Fatalf("agent-secrets built with cipher_no_%s links %q, the %s store's SDK", b.ID(), linked, b.ID())
			}
		})
	}
}

// sdkModules reads the binary's build info and returns each linked module that is or lies under
// one of sdks.
func sdkModules(t *testing.T, binary string, sdks []string) []string {
	t.Helper()
	info, err := buildinfo.ReadFile(binary)
	if err != nil {
		t.Fatalf("read the build info of %s: %v", binary, err)
	}
	var linked []string
	for _, dep := range info.Deps {
		if isSDKModule(dep.Path, sdks) {
			linked = append(linked, dep.Path)
		}
	}
	return linked
}

// isSDKModule reports whether path is or lies under one of sdks.
func isSDKModule(path string, sdks []string) bool {
	return slices.ContainsFunc(sdks, func(sdk string) bool {
		return path == sdk || strings.HasPrefix(path, sdk+"/")
	})
}

// listModules is the modules the command in dir links when built with env, read with go list
// -deps under env rather than from a built binary: a binary's debug/buildinfo records the module
// of every non-standard package its build compiles, and go list -deps lists those packages for the
// same GOOS, GOARCH and CGO_ENABLED without compiling one. When ENVOY_TEST_GO_OVERLAY is set,
// go list uses it so the listing and cmdtest.BuildCommand read the same sources.
func listModules(t *testing.T, what, dir string, env ...string) []string {
	t.Helper()
	args := []string{"list", "-deps", "-f", "{{.Name}} {{with .Module}}{{.Path}}{{else}}std{{end}}"}
	if overlay := os.Getenv("ENVOY_TEST_GO_OVERLAY"); overlay != "" {
		args = append(args, "-overlay", overlay)
	}
	list := exec.Command("go", append(args, ".")...)
	list.Dir = testcheckout.In(t, dir)
	list.Env = append(os.Environ(), env...)
	out, err := list.Output()
	if err != nil {
		stderr := ""
		if exit, ok := err.(*exec.ExitError); ok {
			stderr = string(exit.Stderr)
		}
		t.Fatalf("go list -deps of %s in %s with %q: %v\n%s", what, dir, env, err, stderr)
	}
	linked, err := linkedModules(string(out))
	if err != nil {
		t.Fatalf("go list -deps of %s in %s: %v", what, dir, err)
	}
	return linked
}

// linkedModules reads a `go list -deps -f '{{.Name}} {{with .Module}}{{.Path}}{{else}}std{{end}}'`
// listing of one command: the sorted paths of every module its packages come from but the
// command's own, which is the module of its one main package (a main package is imported by
// nothing, so the listing's only one is the command). Every other module counts, a module of the
// go.work beside it included: go list marks each workspace module Main, and the binary's
// debug/buildinfo records one the command imports as a (devel) dependency. A listing with no main
// package, or more than one, read no build of one command, so it is an error rather than a
// command that links nothing.
func linkedModules(listing string) ([]string, error) {
	own, commands := "", 0
	var modules []string
	for line := range strings.Lines(listing) {
		name, module, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok || name == "" || module == "" {
			return nil, fmt.Errorf("the listing printed %q, not a package name and its module", line)
		}
		if name == "main" {
			own, commands = module, commands+1
		}
		if module != "std" && !slices.Contains(modules, module) {
			modules = append(modules, module)
		}
	}
	if commands != 1 {
		return nil, fmt.Errorf("the listing holds %d main packages, not the one command, so it read no build of one: %q", commands, listing)
	}
	modules = slices.DeleteFunc(modules, func(m string) bool { return m == own })
	slices.Sort(modules)
	return modules, nil
}

// TestTheModuleListingCountsEveryModuleButTheCommandsOwn: linkedModules drops the standard
// library and the command's own module and counts every other one, a module of the go.work beside
// it included, which go list marks Main as it marks the command's. Control: drop the modules that
// go list marks Main instead of the command's own, as the reading did at 2a49e0e3, and the
// workspace row fails.
func TestTheModuleListingCountsEveryModuleButTheCommandsOwn(t *testing.T) {
	t.Parallel()
	const envoy, daemon = "github.com/sjawhar/envoy", "github.com/sjawhar/legion/daemon"
	for _, c := range []struct {
		name, listing string
		want          []string
		wantErr       bool
	}{
		{"a third-party module counts", "fmt std\nuuid github.com/google/uuid\nmain " + envoy + "\n", []string{"github.com/google/uuid"}, false},
		{"a module of the go.work counts", "fmt std\nplanted " + daemon + "\nsecrets " + envoy + "\nmain " + envoy + "\n", []string{daemon}, false},
		{"the command's own module and the standard library do not", "fmt std\nsecrets " + envoy + "\nmain " + envoy + "\n", nil, false},
		{"a listing with no command is an error", "fmt std\nuuid github.com/google/uuid\n", nil, true},
		{"a listing of two commands is an error", "main " + envoy + "\nmain " + daemon + "\n", nil, true},
		{"an empty listing is an error", "", nil, true},
		{"a line with no module is an error", "fmt\nmain " + envoy + "\n", nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, err := linkedModules(c.listing)
			if (err != nil) != c.wantErr {
				t.Fatalf("linkedModules(%q) = %q, %v; want an error: %t", c.listing, got, err, c.wantErr)
			}
			if !slices.Equal(got, c.want) {
				t.Fatalf("linkedModules(%q) = %q; want %q", c.listing, got, c.want)
			}
		})
	}
}
