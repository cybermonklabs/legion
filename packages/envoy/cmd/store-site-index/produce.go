package main

import (
	"fmt"
	"go/build"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/checker"
	"golang.org/x/tools/go/packages"

	lintsites "github.com/sjawhar/envoy/internal/lint/storesites"
	register "github.com/sjawhar/envoy/internal/storesites"
)

func produce(root string, list register.List, roots []string, selection register.Selection) (*register.Index, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if selection.CGO {
		return nil, fmt.Errorf("semantic index requires the audit's pure build selection")
	}
	if selection != register.AuditSelection() {
		return nil, fmt.Errorf("semantic index build selection differs from the producer")
	}
	build.Default.CgoEnabled = false
	build.Default.BuildTags = nil
	env := append(os.Environ(), "CGO_ENABLED=0", "GOOS="+selection.GOOS, "GOARCH="+selection.GOARCH, "GOPACKAGESDRIVER=off")
	loaded, err := packages.Load(&packages.Config{Dir: root, Mode: packages.LoadAllSyntax, Env: env, Tests: false, BuildFlags: []string{"-tags="}}, roots...)
	if err != nil {
		return nil, fmt.Errorf("semantic index loading: %w", err)
	}
	if len(loaded) != len(roots) {
		return nil, fmt.Errorf("semantic index loaded %d roots, need %d", len(loaded), len(roots))
	}
	var problems []string
	packages.Visit(loaded, nil, func(pkg *packages.Package) {
		for _, problem := range pkg.Errors {
			problems = append(problems, problem.Error())
		}
	})
	if len(problems) != 0 {
		return nil, fmt.Errorf("semantic index loading: %s", strings.Join(problems, "\n"))
	}
	analyzer := lintsites.IndexAnalyzer(list, roots)
	graph, err := checker.Analyze([]*analysis.Analyzer{analyzer}, loaded, &checker.Options{Sequential: true})
	if err != nil {
		return nil, fmt.Errorf("semantic index analysis: %w", err)
	}
	for action := range graph.All() {
		if action.Err != nil {
			problems = append(problems, action.Err.Error())
		}
		for _, diagnostic := range action.Diagnostics {
			problems = append(problems, diagnostic.Message)
		}
	}
	if len(problems) != 0 {
		return nil, fmt.Errorf("semantic index analysis: %s", strings.Join(problems, "\n"))
	}
	index := &register.Index{Version: register.IndexVersion, Selection: selection}
	seen := map[string]bool{}
	for _, action := range graph.Roots {
		part, ok := action.Result.(*register.Index)
		if !ok || part == nil {
			return nil, fmt.Errorf("semantic index root %s returned no index", action.Package.PkgPath)
		}
		for _, pkg := range part.Packages {
			if seen[pkg] {
				continue
			}
			seen[pkg] = true
			index.Packages = append(index.Packages, pkg)
			for _, site := range part.Sites {
				if site.Package == pkg {
					index.Sites = append(index.Sites, site)
				}
			}
		}
	}
	slices.Sort(index.Packages)
	dirs := map[string]bool{}
	for _, pkg := range index.Packages {
		rel, ok := strings.CutPrefix(pkg, "github.com/sjawhar/envoy/")
		if !ok {
			return nil, fmt.Errorf("semantic index package outside the module: %s", pkg)
		}
		dirs[rel] = true
	}
	for _, dir := range []string{"internal/lint/storesites", "internal/lint/internal/report", "internal/storesites", "cmd/store-site-index"} {
		dirs[dir] = true
	}
	paths := []string{"go.mod", "go.sum", "internal/storesites/sites.json"}
	for dir := range dirs {
		entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(dir)))
		if err != nil {
			return nil, fmt.Errorf("semantic index source directory %s: %w", dir, err)
		}
		for _, entry := range entries {
			name := entry.Name()
			if !entry.IsDir() && strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") && !strings.HasPrefix(name, ".") && !strings.HasPrefix(name, "_") {
				paths = append(paths, dir+"/"+name)
			}
		}
	}
	if err := index.Bind(root, list, paths); err != nil {
		return nil, err
	}
	workspace := filepath.Clean(filepath.Join(root, "..", ".."))
	work, err := os.ReadFile(filepath.Join(workspace, "go.work"))
	if err != nil {
		return nil, err
	}
	config, err := modfile.ParseWork("go.work", work, nil)
	if err != nil {
		return nil, err
	}
	inputs := []string{"go.work", "go.work.sum"}
	for _, use := range config.Use {
		if !filepath.IsLocal(use.Path) {
			return nil, fmt.Errorf("semantic index workspace module is not local: %s", use.Path)
		}
		inputs = append(inputs, filepath.ToSlash(filepath.Join(use.Path, "go.mod")))
		sum := filepath.Join(use.Path, "go.sum")
		if _, err := os.Stat(filepath.Join(workspace, sum)); err == nil {
			inputs = append(inputs, filepath.ToSlash(sum))
		} else if !os.IsNotExist(err) {
			return nil, err
		}
	}
	if err := index.BindWorkspace(workspace, inputs); err != nil {
		return nil, err
	}
	return index, nil
}
