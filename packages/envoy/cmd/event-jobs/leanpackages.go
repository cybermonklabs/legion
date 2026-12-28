package main

import (
	_ "embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

type leanAudit struct {
	toolchains  []string
	keyedBlobs  map[string]string
	packageDirs map[string]string
	modules     func() map[string]leanScope
}

func linuxExperimentAudit() leanAudit {
	return leanAudit{
		toolchains: []string{"theorem-labs/lean4:v4.36-r24-2a14131aee"},
		keyedBlobs: map[string]string{
			"vendor/fetch-packages.sh": "1939990c453ea224c97ee59313f972f603110d54",
			"lake-manifest.json":       "b7a17f86f482d205bc0cfb342bdc8e00640f4182",
		},
		packageDirs: map[string]string{
			"iris":      "vendor/packages/iris-lean/Iris",
			"batteries": "vendor/packages/batteries",
			"Qq":        "vendor/packages/quote4",
		},
		modules: auditedModules,
	}
}

var readByHand = map[string]bool{"Iris.Std.DelabRule": true}

//go:embed leanpackages.txt
var leanPackageAudit string

const rawGrammarMark = "raw"

var auditedModules = sync.OnceValue(func() map[string]leanScope {
	modules := map[string]leanScope{}
	for line := range strings.Lines(leanPackageAudit) {
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(line, "#") {
			continue
		}
		scope := leanScope{}
		for _, found := range fields[1:] {
			if found == rawGrammarMark {
				scope.unknown = "module " + fields[0] + " reads raw text, by the audit of its package"
				continue
			}
			if scope.interpolators == nil {
				scope.interpolators = map[string]bool{}
			}
			scope.interpolators[found] = true
		}
		modules[fields[0]] = scope
	}
	return modules
})

func (a leanAudit) covers(files map[string]string, name, dir string) bool {
	for file, blob := range a.keyedBlobs {
		if files[file] != blob {
			return false
		}
	}
	return dir == a.packageDirs[name]
}

func auditLeanPackages(out io.Writer, checkout string) error {
	m := &leanModules{files: map[string]string{}, sources: map[string]*leanModule{}, scopes: map[string]*leanScope{}}
	m.read = func(names, _ []string) ([][]byte, error) {
		texts := make([][]byte, len(names))
		for i, name := range names {
			var err error
			if texts[i], err = os.ReadFile(filepath.Join(checkout, filepath.FromSlash(name))); err != nil {
				return nil, err
			}
		}
		return texts, nil
	}
	for _, dir := range slices.Sorted(maps.Values(linuxExperimentAudit().packageDirs)) {
		file := path.Join(dir, "lakefile.toml")
		config, err := m.read([]string{file}, nil)
		if err != nil {
			return err
		}
		libraries, known := lakeLibraries(dir, file, config[0])
		if !known {
			return errors.New(file + " cannot be parsed")
		}
		m.libraries = append(m.libraries, libraries...)
	}
	modules := map[string]bool{}
	for _, library := range m.libraries {
		err := filepath.WalkDir(filepath.Join(checkout, filepath.FromSlash(library.dir)), func(file string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || filepath.Ext(file) != ".lean" {
				return err
			}
			name, err := filepath.Rel(checkout, file)
			if err != nil {
				return err
			}
			name = filepath.ToSlash(name)
			m.files[name] = name
			module := strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(name, library.dir+"/"), ".lean"), "/", ".")
			if module == library.module || strings.HasPrefix(module, library.module+".") {
				modules[module] = true
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	if err := m.load(); err != nil {
		return err
	}
	for module := range readByHand {
		file, _ := m.find(module)
		if source := m.sources[m.files[file]]; source != nil {
			source.raw = false
		}
	}
	for _, module := range slices.Sorted(maps.Keys(modules)) {
		scope := m.scope(module)
		line := append([]string{module}, slices.Sorted(maps.Keys(scope.interpolators))...)
		if scope.unknown != "" {
			line = append(line, rawGrammarMark)
		}
		if _, err := fmt.Fprintln(out, strings.Join(line, " ")); err != nil {
			return err
		}
	}
	return nil
}
