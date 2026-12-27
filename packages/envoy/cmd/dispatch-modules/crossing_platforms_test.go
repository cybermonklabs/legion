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
 for goos in ("linux","darwin"):
  for tags,files in m.tag_set_files(module,goos,"arm64",CGO_ENABLED="1"):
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
	walked, err := crossingFiles(c.fsys)
	if err != nil {
		return err
	}
	// The rule reads a file's content alone, and TestCrossingCheckout has already held each walked
	// file to it, so a row checks only the files the walk passed over, each once.
	read := make(map[string]bool, len(walked))
	for _, file := range walked {
		read[file] = true
	}
	for _, row := range rows {
		var unread []string
		for _, file := range row.Files {
			if !read[file] {
				read[file] = true
				unread = append(unread, file)
			}
		}
		c.checkCrossingFiles(pol, lines, kits, unread, false)
		t.Logf("crossing inputs: %s %s -tags=%s: %d files compiled, %d past the walk", row.Module, row.Platform, strings.Join(row.Tags, ","), len(row.Files), len(unread))
	}
	if len(c.failures) > 0 {
		return fmt.Errorf("crossing platform/tag reads refused imports:\n%s", strings.Join(c.failures, "\n"))
	}
	return nil
}
