package main

import (
	"context"
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/gitblob"
)

var leanToolchainRoots = []string{"Init", "Lean", "Std", "Lake"}

type leanModule struct {
	imports         []string
	raw             bool
	rewrites        bool
	derivingHandler bool
	interpolators   []string
	commands        []leanCommandGrammar
}

type leanScope struct {
	unknown         string
	reasonCode      string
	interpolators   map[string]bool
	commands        []leanCommandGrammar
	derivingHandler bool
}

type leanModules struct {
	unknown    string
	reasonCode string
	files      map[string]string
	libraries  []lakeLibrary
	toolchain  map[string]bool
	audited    map[string]leanScope
	sources    map[string]*leanModule
	read       func(names, blobs []string) ([][]byte, error)

	scopes map[string]*leanScope
}

func (m *leanModules) scopeOf(imports []string) leanScope {
	scope := leanScope{unknown: m.unknown, reasonCode: m.reasonCode}
	if scope.unknown == "" {
		for _, module := range imports {
			scope.add(m.scope(module))
		}
	}
	return scope
}

func (s *leanScope) add(other *leanScope) {
	if s.unknown == "" {
		s.unknown = other.unknown
		s.reasonCode = other.reasonCode
	}
	s.derivingHandler = s.derivingHandler || other.derivingHandler
	for _, command := range other.commands {
		if !slices.Contains(s.commands, command) {
			s.commands = append(s.commands, command)
		}
	}
	if len(s.interpolators) == 0 {
		s.interpolators = other.interpolators
		return
	}
	for word := range other.interpolators {
		if !s.interpolators[word] {
			s.interpolators = maps.Clone(s.interpolators)
			maps.Copy(s.interpolators, other.interpolators)
			return
		}
	}
}

func (m *leanModules) scope(module string) *leanScope {
	if scope, ok := m.scopes[module]; ok {
		if scope == nil {
			return &leanScope{unknown: "the imports of module " + module + " form a cycle"}
		}
		return scope
	}
	m.scopes[module] = nil
	scope := &leanScope{}
	file, unknown := m.find(module)
	audited, isAudited := m.audited[module]
	switch source := m.sources[m.files[file]]; {
	case unknown != "":
		scope.unknown = unknown
	case isAudited:
		*scope = audited
	case file == "":
	case source == nil:
		scope.unknown = "module " + module + " is not in the tree, or git cannot read it"
	default:
		scope.derivingHandler = source.derivingHandler
		if source.rewrites {
			scope.unknown = "module " + module + " can rewrite the placeholder"
			scope.reasonCode = proofImportRewrite
		} else if source.raw {
			scope.unknown = "module " + module + " may declare a grammar that reads raw text"
			scope.reasonCode = proofImportRaw
		}
		for _, command := range source.commands {
			command.module = module
			if !slices.Contains(scope.commands, command) {
				scope.commands = append(scope.commands, command)
			}
		}
		if len(source.interpolators) > 0 {
			scope.interpolators = make(map[string]bool, len(source.interpolators))
			for _, word := range source.interpolators {
				scope.interpolators[word] = true
			}
		}
		for _, imported := range source.imports {
			scope.add(m.scope(imported))
		}
	}
	m.scopes[module] = scope
	return scope
}

func (m *leanModules) find(module string) (file, unknown string) {
	parts := leanNameParts(module)
	var dirs []string
	for _, library := range m.libraries {
		root := leanNameParts(library.module)
		if len(root) <= len(parts) && slices.Equal(root, parts[:len(root)]) && !slices.Contains(dirs, library.dir) {
			dirs = append(dirs, library.dir)
		}
	}
	_, elsewhere := m.audited[module]
	elsewhere = elsewhere || m.toolchain[module]
	switch {
	case elsewhere && len(dirs) == 0:
		return "", ""
	case elsewhere:
		return "", "module " + module + " is the toolchain's or an audited package's, and a library claims it too"
	case len(dirs) != 1:
		return "", fmt.Sprintf("module %s is not the toolchain's, and belongs to %d source directories", module, len(dirs))
	}
	file = strings.Join(parts, "/") + ".lean"
	if dirs[0] != "." {
		file = dirs[0] + "/" + file
	}
	return file, ""
}

func leanNameParts(name string) []string {
	var parts []string
	for name != "" {
		part, rest, _ := strings.Cut(name, ".")
		if escaped, ok := strings.CutPrefix(name, "«"); ok {
			part, rest, _ = strings.Cut(escaped, "»")
			rest = strings.TrimPrefix(rest, ".")
		}
		parts, name = append(parts, part), rest
	}
	return parts
}

const leanFilesAtOnce = 1000

func (m *leanModules) load() error {
	var names, blobs []string
	for name, blob := range m.files {
		if _, known := m.sources[blob]; !known && strings.HasSuffix(name, ".lean") {
			blob = strings.Clone(blob)
			m.sources[blob] = nil
			names, blobs = append(names, name), append(blobs, blob)
		}
	}
	for from := 0; from < len(names); from += leanFilesAtOnce {
		to := min(from+leanFilesAtOnce, len(names))
		texts, err := m.read(names[from:to], blobs[from:to])
		if err != nil {
			return err
		}
		for i, text := range texts {
			source := scanLean(text, nil, nil)
			m.sources[blobs[from+i]] = &leanModule{
				imports: source.imports, raw: source.raw, rewrites: source.rewrites, interpolators: source.interpolators,
				commands: source.commandGrammars, derivingHandler: source.derivingHandler,
			}
		}
	}
	return nil
}

const leanTreesKept = 2

func (j *gitFactsJob) leanModulesAt(ctx context.Context, read *repoRead, commit string) (*leanModules, error) {
	if modules, ok := read.leanCommits[commit]; ok {
		return modules, nil
	}
	if read.leanSources == nil {
		read.leanSources = map[string]*leanModule{}
	}
	if len(read.leanCommits) >= leanTreesKept || read.leanCommits == nil {
		read.leanCommits = make(map[string]*leanModules, leanTreesKept)
	}
	modules := &leanModules{files: map[string]string{}, sources: read.leanSources, scopes: map[string]*leanScope{}}
	modules.read = func(names, blobs []string) ([][]byte, error) {
		answered := false
		texts, err := gitblob.Read(func(stdin io.Reader, args ...string) ([]byte, error) {
			cmd := j.gitCommand(ctx, read.dir, args...)
			cmd.Stdin = stdin
			out, err := commandOutput(cmd, args[0])
			answered = err == nil
			return out, err
		}, names, blobs)
		if answered || gitCannotRead(err) {
			return texts, nil
		}
		return texts, err
	}
	out, err := j.gitOutput(ctx, read.dir, "ls-tree", "-r", "-z", commit)
	switch {
	case gitCannotRead(err):
		modules.unknown = "git cannot read the commit's tree"
	case err != nil:
		return nil, err
	default:
		if modules.unknown, err = modules.resolve(string(out), j.leanAudit); err == nil && modules.unknown == "" {
			err = modules.load()
		}
		if err != nil {
			return nil, err
		}
	}
	read.leanCommits[commit] = modules
	return modules, nil
}

func (m *leanModules) resolve(tree string, audit leanAudit) (unknown string, err error) {
	var links []string
	for entry := range strings.SplitSeq(strings.TrimSuffix(tree, "\x00"), "\x00") {
		info, name, named := strings.Cut(entry, "\t")
		mode, object, _ := strings.Cut(info, " ")
		_, blob, typed := strings.Cut(object, " ")
		if !named || !typed {
			return "", fmt.Errorf("git ls-tree wrote %q, not a mode, a type, an object and a path", entry)
		}
		if strings.HasPrefix(mode, "100") {
			m.files[name] = blob
		} else {
			links = append(links, name)
		}
	}
	texts, unknown, err := m.lakeFiles("lean-toolchain", "lake-manifest.json")
	if unknown != "" || err != nil {
		return unknown, err
	}
	toolchain := strings.TrimSpace(string(texts[0]))
	if !slices.Contains(audit.toolchains, toolchain) {
		m.reasonCode = proofToolchainUnaudited
		return fmt.Sprintf("the Lean toolchain %q is not audited", toolchain), nil
	}
	m.toolchain = audit.toolchainModules()
	dependencies, known := lakeDependencies(texts[1])
	if !known {
		return "lake-manifest.json cannot be parsed", nil
	}
	config := "lakefile.toml"
	if _, ok := m.files["lakefile.lean"]; ok {
		if _, both := m.files[config]; both {
			return "the repository has two lakefiles", nil
		}
		config = "lakefile.lean"
	}
	configs := []string{config}
	for _, dependency := range dependencies {
		dir := path.Clean(dependency.Dir)
		if dependency.Type != "path" {
			return "the package " + dependency.Name + " is not one of the repository", nil
		}
		at := path.Join(dir, dependency.ConfigFile)
		if _, ok := m.files[at]; ok && dependency.ConfigFile != "" {
			configs = append(configs, at)
			continue
		}
		if !audit.covers(m.files, dependency.Name, dir) {
			return "the package " + dependency.Name + " is neither in the repository nor audited", nil
		}
		m.audited = audit.modules()
	}
	texts, unknown, err = m.lakeFiles(configs...)
	if unknown != "" || err != nil {
		return unknown, err
	}
	for i, file := range configs {
		libraries, known := lakeLibraries(path.Dir(file), file, texts[i])
		if !known {
			return file + " cannot be parsed", nil
		}
		m.libraries = append(m.libraries, libraries...)
	}
	return m.shadows(links), nil
}

func (m *leanModules) lakeFiles(names ...string) (texts [][]byte, unknown string, err error) {
	blobs := make([]string, len(names))
	for i, name := range names {
		if blobs[i] = m.files[name]; blobs[i] == "" {
			return nil, "the tree has no " + name, nil
		}
	}
	if texts, err = m.read(names, blobs); err == nil && texts == nil {
		unknown = "git cannot read one of " + strings.Join(names, ", ")
	}
	return texts, unknown, err
}

func (m *leanModules) shadows(links []string) string {
	var audited []string
	for module := range m.audited {
		if m.toolchain[module] {
			return "an audited package provides " + module + ", a module of the toolchain's"
		}
		if root := leanNameParts(module)[0]; !slices.Contains(audited, root) {
			audited = append(audited, root)
		}
	}
	dirs := map[string]bool{}
	for _, library := range m.libraries {
		if root := leanNameParts(library.module)[0]; slices.Contains(audited, root) {
			return "a library provides modules under " + root
		}
		dirs[library.dir] = true
	}
	for name := range m.files {
		module, isLean := strings.CutSuffix(name, ".lean")
		for at := module; isLean && at != "."; at = path.Dir(at) {
			dir, root := path.Dir(at), path.Base(at)
			if slices.Contains(leanToolchainRoots, root) && dirs[dir] && m.toolchain[strings.ReplaceAll(module[len(at)-len(root):], "/", ".")] {
				return "the repository provides " + name + ", a module of the toolchain's"
			}
		}
	}
	for _, name := range links {
		for at := name; at != "."; at = path.Dir(at) {
			if slices.Contains(leanToolchainRoots, strings.TrimSuffix(path.Base(at), ".lean")) && dirs[path.Dir(at)] {
				return "the repository links " + name + ", under a name of the toolchain's"
			}
		}
	}
	return ""
}
