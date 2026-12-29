package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"

	"github.com/cybermonklabs/legion/packages/daemon/internal/daemon"
)

func realGHCandidates() (candidates []string, named bool) {
	if path := os.Getenv("LEGION_GH_PATH"); path != "" {
		return []string{path}, true
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if !filepath.IsAbs(dir) {
			continue
		}
		path, err := exec.LookPath(filepath.Join(dir, "gh"))
		if err != nil || slices.Contains(candidates, path) || daemon.RefuseScriptGH(path) != nil {
			continue
		}
		candidates = append(candidates, path)
	}
	return candidates, false
}
