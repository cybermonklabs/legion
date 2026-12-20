package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// testingSource stands in for the standard library's testing package: reach reads a test by its
// signature, a function of one *testing.T, and a closure handed to T.Run is walked as the test's.
const testingSource = `package testing
type T struct{}
func (t *T) Run(name string, f func(*T)) bool { f(t); return true }
type M struct{}
`

// testnatsSource is internal/testnats as reach reads it, its client named name: a container's start
// and stop call the image helper's client first, and starting the helper itself, or taking a pool
// server, does not.
func testnatsSource(name string) string {
	return `package testnats
import "testing"
type ContainerServer struct{}
func ` + name + `() error { return nil }
func startImageHelper() error { return nil }
func startContainer() error { return ` + name + `() }
func StartContainer(t *testing.T) *ContainerServer {
	if err := startContainer(); err != nil {
		panic(err)
	}
	return &ContainerServer{}
}
func (s *ContainerServer) stop() error { return ` + name + `() }
func URL(t *testing.T) string { return "" }
`
}

// The daemon test package: each test that needs the helper reaches it a way of its own.
const daemonSource = `package daemon
import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testnats"
)
type rig struct{}
func (rig) start(t *testing.T) { testnats.StartContainer(t) }
var starter = startServer
func startServer(t *testing.T) { testnats.StartContainer(t) }
func run(t *testing.T, f func(*testing.T)) { f(t) }
func TestThroughAClosure(t *testing.T) { t.Run("sub", func(t *testing.T) { startServer(t) }) }
func TestThroughAMethod(t *testing.T) { rig{}.start(t) }
func TestThroughAVariable(t *testing.T) { starter(t) }
func TestThroughAValue(t *testing.T) { run(t, startServer) }
func TestOnThePool(t *testing.T) { _ = testnats.URL(t) }
func Testlowercase(t *testing.T) { startServer(t) }
func TestWithAResult(t *testing.T) bool { startServer(t); return true }
func TestOfAnotherSignature(t *testing.M) { startServer(nil) }
`

// An external test package of daemon: its tests are daemon's.
const daemonExternalSource = `package daemon_test
import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testnats"
)
func TestFromOutside(t *testing.T) { testnats.StartContainer(t) }
func TestFromOutsideOnThePool(t *testing.T) { _ = testnats.URL(t) }
`

// testnats's own tests: a start through the helper needs it, and the refusal of a target that
// names no helper starts the helper alone and needs none.
const testnatsTestSource = `package testnats
import "testing"
func TestEachReleaseRunsAsItself(t *testing.T) { StartContainer(t) }
func TestATargetThatDeclaresNoImageHelperIsRefused(t *testing.T) { _ = startImageHelper() }
`

const daemonPath = "github.com/sjawhar/legion/daemon/internal/daemon"

// program type-checks the synthetic module: its packages as go/packages loads them with their
// tests, testnats's client named client.
func program(t *testing.T, client string) []*packages.Package {
	t.Helper()
	fset := token.NewFileSet()
	imported := map[string]*types.Package{}
	check := func(path string, files map[string]string) *packages.Package {
		var syntax []*ast.File
		for _, name := range slices.Sorted(maps.Keys(files)) {
			file, err := parser.ParseFile(fset, name, files[name], 0)
			if err != nil {
				t.Fatalf("parse %s: %v", name, err)
			}
			syntax = append(syntax, file)
		}
		info := &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}
		config := types.Config{Importer: importer(imported)}
		pkg, err := config.Check(path, fset, syntax, info)
		if err != nil {
			t.Fatalf("type-check %s: %v", path, err)
		}
		return &packages.Package{PkgPath: path, Fset: fset, Syntax: syntax, Types: pkg, TypesInfo: info}
	}
	imported["testing"] = check("testing", map[string]string{"testing.go": testingSource}).Types
	testnats := check(testnatsPath, map[string]string{"container.go": testnatsSource(client)})
	imported[testnatsPath] = testnats.Types
	return []*packages.Package{
		testnats,
		check(testnatsPath, map[string]string{
			"container.go":      testnatsSource(client),
			"container_test.go": testnatsTestSource,
		}),
		check(daemonPath, map[string]string{"grant.go": "package daemon\n", "grant_test.go": daemonSource}),
		check(daemonPath+"_test", map[string]string{"outside_test.go": daemonExternalSource}),
	}
}

type importer map[string]*types.Package

func (m importer) Import(path string) (*types.Package, error) {
	if pkg, ok := m[path]; ok {
		return pkg, nil
	}
	return nil, fmt.Errorf("no package %s", path)
}

// A test that reaches the client through a closure, a method, a package variable, a function value
// or another package needs the helper; one that takes a pool server, or starts only the helper's
// refusal, does not; and a function go test does not run as a test is never one.
func TestTheTestsThatReachTheImageHelpersClient(t *testing.T) {
	pkgs := program(t, "imageHelperClient")
	for _, tc := range []struct {
		requested []string
		want      []Test
	}{
		{[]string{daemonPath}, []Test{
			{"TestFromOutside", daemonPath},
			{"TestThroughAClosure", daemonPath},
			{"TestThroughAMethod", daemonPath},
			{"TestThroughAValue", daemonPath},
			{"TestThroughAVariable", daemonPath},
		}},
		{[]string{testnatsPath}, []Test{{"TestEachReleaseRunsAsItself", testnatsPath}}},
		{[]string{"github.com/sjawhar/legion/daemon/internal/other"}, nil},
	} {
		requested := map[string]bool{}
		for _, path := range tc.requested {
			requested[path] = true
		}
		got, err := reach(pkgs, requested)
		if err != nil {
			t.Fatalf("reach of %v: %v", tc.requested, err)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("reach of %v = %v, want %v", tc.requested, got, tc.want)
		}
	}
}

// A testnats whose client has another name leaves the reach unread: reach refuses rather than
// answer that no test needs the helper.
func TestARenamedClientIsRefused(t *testing.T) {
	pkgs := program(t, "helperClient")
	got, err := reach(pkgs, map[string]bool{daemonPath: true})
	if err == nil || !strings.Contains(err.Error(), client) {
		t.Fatalf("reach with the client renamed = %v, %v; want a refusal naming %s", got, err, client)
	}
}
