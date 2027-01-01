package main

import (
	"os"
	"path/filepath"
	"testing"
)

// A nested module that a loaded module joins with a replace to a directory is read with the
// module: its functions have bodies and its files are repository files. A replace target that the
// generator loads as a module of its own is not read again.
func TestReachLoadReplacedModules(t *testing.T) {
	root := t.TempDir()
	for name, text := range map[string]string{
		"packages/daemon/go.mod": `module example.com/daemon

go 1.27.3

require (
	example.com/daemon/stockgit v0.0.0
	example.com/envoy v0.0.0
)

replace example.com/daemon/stockgit => ./stockgit

replace example.com/envoy => ../envoy
`,
		"packages/daemon/cmd/legion/main.go": `package main

import (
	"example.com/daemon/stockgit"
	"example.com/envoy/api"
)

func main() {
	stockgit.Fetch()
	api.Call()
}
`,
		"packages/daemon/stockgit/go.mod":      "module example.com/daemon/stockgit\n\ngo 1.27.3\n",
		"packages/daemon/stockgit/stockgit.go": "package stockgit\n\nfunc Fetch() { check() }\n\nfunc check() {}\n",
		"packages/envoy/go.mod":                "module example.com/envoy\n\ngo 1.27.3\n",
		"packages/envoy/api/api.go":            "package api\n\nfunc Call() {}\n",
	} {
		file := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	w, err := load(root, filepath.Join(root, "packages", "daemon"))
	if err != nil {
		t.Fatal(err)
	}
	bodies := map[string]int{}
	for obj, fn := range w.functions {
		bodies[obj.FullName()] = len(fn.Blocks)
	}
	if bodies["example.com/daemon/stockgit.Fetch"] == 0 || bodies["example.com/daemon/stockgit.check"] == 0 {
		t.Errorf("stockgit functions have no bodies: Fetch %d blocks, check %d blocks", bodies["example.com/daemon/stockgit.Fetch"], bodies["example.com/daemon/stockgit.check"])
	}
	files := map[string]bool{}
	for _, f := range w.files {
		files[f.name] = true
	}
	if !files["packages/daemon/stockgit/stockgit.go"] {
		t.Errorf("repository files = %v, want packages/daemon/stockgit/stockgit.go", files)
	}
	if bodies["example.com/envoy/api.Call"] != 0 || files["packages/envoy/api/api.go"] {
		t.Errorf("packages/envoy, a module loaded on its own, is read again in packages/daemon (api.Call has %d blocks)", bodies["example.com/envoy/api.Call"])
	}
}
