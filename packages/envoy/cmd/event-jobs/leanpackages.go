package main

import (
	"crypto/sha256"
	"embed"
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
	toolchains       []string
	toolchainModules func() map[string]bool
	keyedBlobs       map[string]string
	packageDirs      map[string]string
	modules          func() map[string]leanScope
}

func linuxExperimentAudit() leanAudit {
	return leanAudit{
		toolchains: []string{
			"theorem-labs/lean4:v4.36-r24-2a14131aee",
			"theorem-labs/lean4:v4.36-r26-507b0038b9",
		},
		toolchainModules: auditedToolchainModules,
		keyedBlobs: map[string]string{
			"vendor/fetch-packages.sh": "1939990c453ea224c97ee59313f972f603110d54",
		},
		packageDirs: map[string]string{
			"iris":      "vendor/packages/iris-lean/Iris",
			"batteries": "vendor/packages/batteries",
			"Qq":        "vendor/packages/quote4",
		},
		modules: auditedModules,
	}
}

//go:embed leantoolchain.txt
var leanToolchainList string

var auditedToolchainModules = sync.OnceValue(func() map[string]bool {
	modules := map[string]bool{}
	for line := range strings.Lines(leanToolchainList) {
		if !strings.HasPrefix(line, "#") {
			modules[strings.TrimSpace(line)] = true
		}
	}
	return modules
})

var readByHand = map[string]bool{"Iris.Std.DelabRule": true}

//go:embed leanpackages.txt
var leanPackageAudit string

const rawGrammarMark = "raw"
const quotationParserMark = "parser:"

//go:embed lean*.go leanparsers.txt leantoolchain.txt
var leanScanSources embed.FS

const leanAuditMark = "# audit "

func leanAuditDigest(rows string) string {
	hash := sha256.New()
	files, _ := fs.Glob(leanScanSources, "*")
	for _, file := range files {
		text, _ := leanScanSources.ReadFile(file)
		hash.Write(fmt.Appendf(nil, "%s %d\n%s", file, len(text), text))
	}
	hash.Write([]byte(rows))
	return fmt.Sprintf("%x", hash.Sum(nil))
}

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
				scope.unknown = "module " + fields[0] + " reads raw text or can rewrite the placeholder, by the audit of its package"
				continue
			}
			if name, ok := strings.CutPrefix(found, quotationParserMark); ok {
				scope.namedParsers |= leanQuotationParserNames[name]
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
	audit := linuxExperimentAudit()
	m := &leanModules{files: map[string]string{}, toolchain: audit.toolchainModules(), auditPackages: true, sources: map[string]*leanModule{}, scopes: map[string]*leanScope{}}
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
	for _, dir := range slices.Sorted(maps.Values(audit.packageDirs)) {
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
	var rows strings.Builder
	for _, module := range slices.Sorted(maps.Keys(modules)) {
		scope := m.scope(module)
		line := append([]string{module}, slices.Sorted(maps.Keys(scope.interpolators))...)
		for _, name := range slices.Sorted(maps.Keys(leanQuotationParserNames)) {
			if scope.namedParsers&leanQuotationParserNames[name] != 0 {
				line = append(line, quotationParserMark+name)
			}
		}
		if scope.unknown != "" {
			line = append(line, rawGrammarMark)
		}
		fmt.Fprintln(&rows, strings.Join(line, " "))
	}
	_, err := fmt.Fprintf(out, "%s%s\n%s", leanAuditMark, leanAuditDigest(rows.String()), rows.String())
	return err
}
