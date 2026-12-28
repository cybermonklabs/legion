package packagetags

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestEveryPackageIsBuiltWithTheTagsThatCanChangeIt(t *testing.T) {
	runfiles := os.Getenv("TEST_SRCDIR")
	data, err := os.ReadFile(filepath.Join(runfiles, os.Getenv("PACKAGE_TAGS")))
	if err != nil {
		t.Fatal(err)
	}
	var lists Lists
	if err := json.Unmarshal(data, &lists); err != nil {
		t.Fatal(err)
	}
	if len(lists.Own) == 0 || len(lists.Library) < 100 || len(lists.Test) < 100 {
		t.Fatalf("the lists hold %d tags, %d libraries and %d tests", len(lists.Own), len(lists.Library), len(lists.Test))
	}
	missing, err := Missing(filepath.Join(runfiles, os.Getenv("TEST_WORKSPACE")), []string{"packages/daemon", "packages/envoy", "packages/envoy/infra"}, lists)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range missing {
		t.Error(line)
	}
	if len(missing) > 0 {
		t.Log("Declare a tag in the package's BUILD.bazel as `# gazelle:build_tags <tag>`, or as " +
			"`# reads_build_tags <tag>` where its files name the tag only after a `!`. For an import, see " +
			"bazel/go/package_tags.py: it reads the imports off `deps` and `embed`.")
	}
}

func TestMissing(t *testing.T) {
	files := map[string]string{
		"m/go.mod":        "module example.com/m\n",
		"m/low/low.go":    "package low\n",
		"m/low/on.go":     "//go:build feature\n\npackage low\n",
		"m/mid/mid.go":    "package mid\n\nimport _ \"example.com/m/low\"\n",
		"m/top/top.go":    "package top\n\nimport _ \"example.com/m/n/inner\"\n",
		"m/top/a_test.go": "// +build !slow\n\npackage top\n\nimport _ \"example.com/m/mid\"\n",
		"m/n/go.mod":      "module example.com/m/n\n",
		"m/n/inner/in.go": "/* licence */\n\n//go:build linux && !(other || feature)\n\npackage inner\n\n//go:build unread\n",
	}
	root := t.TempDir()
	for name, text := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	own := []string{"feature", "other", "slow", "unread"}
	full := func() Lists {
		return Lists{
			Own: own,
			Library: map[string][]string{
				"m/low": {"feature"}, "m/mid": {"feature"}, "m/n/inner": {"feature", "other"}, "m/top": {"feature", "other"},
			},
			Test: map[string][]string{"m/top": {"feature", "other", "slow"}},
		}
	}
	for _, c := range []struct {
		name   string
		change func(*Lists)
		want   []string
	}{
		{"whole lists", func(*Lists) {}, nil},
		{"a file's own tag", func(l *Lists) { l.Library["m/low"] = nil }, []string{"m/low: the library list lacks feature, which m/low/on.go names"}},
		{"an import's tag", func(l *Lists) { l.Library["m/mid"] = nil }, []string{"m/mid: the library list lacks feature, which its import m/low has"}},
		{"a tag after a !, in a module within a module", func(l *Lists) { l.Library["m/n/inner"] = []string{"feature"} }, []string{"m/n/inner: the library list lacks other, which m/n/inner/in.go names"}},
		{"a test file's tag", func(l *Lists) { l.Test["m/top"] = []string{"feature", "other"} }, []string{"m/top: the test list lacks slow, which m/top/a_test.go names"}},
		{"an import with no list", func(l *Lists) { delete(l.Library, "m/low") }, []string{"m/mid: it has a library list, and its import m/low has none"}},
		{"no list", func(l *Lists) { l.Library, l.Test = nil, nil }, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			lists := full()
			c.change(&lists)
			got, err := Missing(root, []string{"m", "m/n"}, lists)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(c.want, "\n"))
			}
		})
	}
}
