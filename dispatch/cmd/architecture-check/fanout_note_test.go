package main

import (
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/architecture/notes"
)

const (
	checkout = "../../../.."
	module   = "github.com/sjawhar/envoy/"
	source   = "packages/envoy/"
)

func TestTheArchitectureNotesHoldFanout(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join(checkout, ".dispatch", "architecture", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	held := map[string][]byte{}
	for _, file := range files {
		if held[filepath.Base(file)], err = os.ReadFile(file); err != nil {
			t.Fatal(err)
		}
	}
	model, err := notes.Parse(held)
	if err != nil {
		t.Fatal(err)
	}
	claims := map[string]string{}
	var fanout notes.Component
	for _, component := range model.Components {
		for _, claimed := range component.Paths {
			claims[claimed] = component.ID
		}
		if component.ID == "envoy-fanout" {
			fanout = component
		}
	}
	if fanout.Parent != "envoy" {
		t.Errorf("the note envoy-fanout has the parent %q, want envoy", fanout.Parent)
	}
	for claimed, want := range map[string]string{
		"cmd/fanout":                 "envoy-fanout",
		"internal/fanout":            "envoy-fanout",
		"internal/visible":           "envoy-listener",
		"internal/copyrules":         "envoy-listener",
		"internal/catchup/listentry": "envoy-read-service",
	} {
		if got := claimant(claims, source+claimed); got != want {
			t.Errorf("the note %q claims %s, want %s", got, source+claimed, want)
		}
	}

	imported := map[string]notes.DependencyKind{}
	for _, root := range []string{"cmd/fanout", "internal/fanout"} {
		for _, name := range importsUnder(t, filepath.Join(checkout, source, root)) {
			if id := claimant(claims, source+name); id != "envoy-fanout" {
				imported[id] = notes.Build
			}
		}
	}
	if len(imported) == 0 {
		t.Fatal("fan-out's sources import no package of another note")
	}
	stated := map[string]notes.DependencyKind{}
	for _, edge := range fanout.DependsOn {
		stated[edge.ID] = edge.Kind
	}
	if !maps.Equal(stated, imported) {
		t.Errorf("the note envoy-fanout states the edges %v, and the sources import %v", stated, imported)
	}
}

func claimant(claims map[string]string, name string) string {
	for ; name != "."; name = path.Dir(name) {
		if id := claims[name]; id != "" {
			return id
		}
	}
	return ""
}

func importsUnder(t *testing.T, root string) []string {
	t.Helper()
	found := map[string]bool{}
	err := filepath.WalkDir(root, func(file string, _ fs.DirEntry, err error) error {
		if err != nil || filepath.Ext(file) != ".go" || strings.HasSuffix(file, "_test.go") {
			return err
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, spec := range parsed.Imports {
			if name, ours := strings.CutPrefix(strings.Trim(spec.Path.Value, `"`), module); ours {
				found[name] = true
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return slices.Sorted(maps.Keys(found))
}
