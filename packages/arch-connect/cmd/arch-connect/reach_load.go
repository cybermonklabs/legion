package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"slices"
)

func reachReplacedPackages(repo, module string, env []string) ([]string, error) {
	list := exec.Command("go", "list", "-e", "-deps", "-json=ImportPath,Module", "./...")
	list.Dir = module
	list.Env = env
	var stderr bytes.Buffer
	list.Stderr = &stderr
	out, err := list.Output()
	if err != nil {
		return nil, fmt.Errorf("go list -deps in %s: %w: %s", module, err, stderr.String())
	}
	var found []string
	for decoder := json.NewDecoder(bytes.NewReader(out)); ; {
		var pkg struct {
			ImportPath string
			Module     *struct {
				Dir     string
				Main    bool
				Replace *struct{ Dir string }
			}
		}
		if err := decoder.Decode(&pkg); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("go list -deps in %s: %w", module, err)
		}
		m := pkg.Module
		if m == nil || m.Main || m.Replace == nil || m.Dir == "" {
			continue
		}
		rel, err := filepath.Rel(repo, m.Dir)
		if err != nil || !filepath.IsLocal(rel) || slices.Contains(modulePaths, filepath.ToSlash(rel)) {
			continue
		}
		found = append(found, pkg.ImportPath)
	}
	return found, nil
}
