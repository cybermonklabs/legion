package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

func checkCrossingPlatforms(t *testing.T, root string) error {
	t.Helper()
	const program = `import importlib.util,json,pathlib,sys
spec=importlib.util.spec_from_file_location("go_build_tags",sys.argv[1])
m=importlib.util.module_from_spec(spec)
spec.loader.exec_module(m)
rows=[]
for name in ("packages/envoy","packages/envoy/infra"):
 module=pathlib.Path(sys.argv[2])/name
 dirs=sorted({p.parent for p in m.go_files(module)})
 for goos in ("linux","darwin"):
  for tags in m.tag_sets(module,goos,"arm64"):
   files=m.compiled(module,goos,"arm64",tags,dirs,CGO_ENABLED="1")
   rows.append(dict(module=name,platform=goos+"/arm64",tags=tags,files=sorted(str(pathlib.Path(p).relative_to(sys.argv[2])) for p in files)))
print(json.dumps(rows))`
	cmd := exec.CommandContext(t.Context(), "python3", "-c", program, filepath.Join(root, "bazel/go/go_build_tags.py"), root)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "PYTHONDONTWRITEBYTECODE=1")
	data, err := cmd.Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			return fmt.Errorf("derive crossing platform/tag inputs: %w: %s", err, exit.Stderr)
		}
		return fmt.Errorf("derive crossing platform/tag inputs: %w", err)
	}
	var rows []struct {
		Module   string
		Platform string
		Tags     []string
		Files    []string
	}
	if err := json.Unmarshal(data, &rows); err != nil {
		return fmt.Errorf("read derived crossing platform/tag inputs: %w", err)
	}
	if len(rows) < 4 {
		return fmt.Errorf("derived %d crossing platform/tag inputs, want both modules on linux/arm64 and darwin/arm64", len(rows))
	}
	repo, err := findRepository(filepath.Join(root, tables.EnvoyTree))
	if err != nil {
		return err
	}
	c := &checker{repo: repo, fsys: os.DirFS(root)}
	set, err := tables.ReadModules(c.fsys)
	if err != nil {
		return err
	}
	pol, err := newPolicy(set, c.fsys, repo.modulePath)
	if err != nil {
		return err
	}
	lines, err := readCrossing(c.fsys)
	if err != nil {
		return err
	}
	kits, err := readKits(c.fsys)
	if err != nil {
		return err
	}
	for _, row := range rows {
		c.checkCrossingFiles(pol, lines, kits, row.Files, false)
		t.Logf("crossing inputs: %s %s -tags=%s: %d files read", row.Module, row.Platform, strings.Join(row.Tags, ","), len(row.Files))
	}
	if len(c.failures) > 0 {
		return fmt.Errorf("crossing platform/tag reads refused imports:\n%s", strings.Join(c.failures, "\n"))
	}
	return nil
}
