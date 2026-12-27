package main

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

func crossingRepo(imports map[string]string, lists map[string]string) map[string]string {
	repo := moduleRepo(map[string]*moduleSpec{
		"lib":  {nil, []string{dispatchDir + "/text", tables.EnvoyTree + "/cmd/dispatch"}},
		"asks": {[]string{"dispatch-lib"}, []string{dispatchDir + "/asks", tables.EnvoyTree + "/internal/weborigin/dispatch_*_test.go"}},
	}, map[string]string{
		fixtureKits:                        "internal/clock\n",
		tables.EnvoyTree + "/infra/go.mod": "module " + fixtureMod + "/infra\n\ngo 1.26\n",
	})
	for file, pkg := range map[string]string{
		tables.EnvoyTree + "/cmd/dispatch/main.go":                    "main",
		tables.EnvoyTree + "/cmd/code-rules/main.go":                  "main",
		tables.EnvoyTree + "/internal/lint/zz/zz.go":                  "zz",
		dispatchDir + "/text/text.go":                                 "text",
		dispatchDir + "/asks/asks.go":                                 "asks",
		dispatchDir + "/asks/asks_test.go":                            "asks",
		tables.EnvoyTree + "/internal/weborigin/weborigin.go":         "weborigin",
		tables.EnvoyTree + "/internal/weborigin/dispatch_one_test.go": "weborigin",
		tables.EnvoyTree + "/cmd/spec-check/main.go":                  "main",
		tables.EnvoyTree + "/internal/bus/bus.go":                     "bus",
		tables.EnvoyTree + "/internal/clock/clock.go":                 "clock",
		tables.EnvoyTree + "/internal/cipher/oauthwire/oauthwire.go":  "oauthwire",
		tables.EnvoyTree + "/cmd/listener/main.go":                    "main",
		tables.EnvoyTree + "/cmd/listener/main_test.go":               "main",
		tables.EnvoyTree + "/infra/core/core.go":                      "core",
	} {
		text := "package " + pkg + "\n"
		if imp, ok := imports[file]; ok {
			text += "\nimport _ \"" + fixtureMod + "/" + imp + "\"\n"
		}
		repo[file] = text
	}
	repo[dispatchDir+"/asks/clock.go"] = "package asks\n\nimport _ \"" + fixtureMod + "/internal/clock\"\n"
	repo[tables.EnvoyTree+"/cmd/listener/clock.go"] = "package main\n\nimport _ \"" + fixtureMod + "/internal/clock\"\n"
	maps.Copy(repo, lists)
	return repo
}

func renameMap(t *testing.T, root, from, to string) {
	t.Helper()
	source, dest := tables.EnvoyTree+"/"+from, tables.EnvoyTree+"/"+to
	var names []string
	if err := filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == ".git" {
				return fs.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, file)
		names = append(names, filepath.ToSlash(rel))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	moved := false
	for _, name := range names {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		if strings.HasSuffix(name, ".go") || strings.HasPrefix(name, tables.ArchitectureDir+"/") || slices.Contains([]string{fixtureBase, fixtureCrossingList, fixtureKits}, name) {
			text = substitutePath(text, from, to)
		}
		target := name
		if rest, ok := strings.CutPrefix(name, source+"/"); ok {
			target, moved = dest+"/"+rest, true
			removeFiles(t, root, name)
		}
		if target != name || text != string(data) {
			putFiles(t, root, map[string]string{target: text})
		}
	}
	if !moved {
		t.Fatalf("the rename of %s moves no file", source)
	}
}

func substitutePath(text, from, to string) string {
	element := func(c byte) bool {
		return c == '_' || c == '-' || c == '.' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
	}
	var b strings.Builder
	for {
		i := strings.Index(text, from)
		if i < 0 {
			b.WriteString(text)
			return b.String()
		}
		end := i + len(from)
		if (i == 0 || !element(text[i-1])) && (end == len(text) || !element(text[end])) {
			b.WriteString(text[:i] + to)
		} else {
			b.WriteString(text[:end])
		}
		text = text[end:]
	}
}
