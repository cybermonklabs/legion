//go:build ignore

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// The import forms of a TypeScript module, read over its text once its comments are blanked:
// import and export ... from, a bare import, and a dynamic import and a require, each of the two
// with a quoted specifier or a template literal, such as Bun's cache-busting `./envoy.ts?${query}`.
var tsImportForms = []*regexp.Regexp{
	regexp.MustCompile("(?s)\\b(?:import|export)\\b[^'\"`;]*?\\bfrom\\s*(['\"])([^'\"\\n]+)['\"]"),
	regexp.MustCompile("\\bimport\\s*(['\"])([^'\"\\n]+)['\"]"),
	regexp.MustCompile("\\bimport\\s*\\(\\s*(['\"])([^'\"\\n]+)['\"]\\s*\\)"),
	regexp.MustCompile("\\bimport\\s*\\(\\s*(`)([^`\\n]+)`"),
	regexp.MustCompile("\\brequire\\s*\\(\\s*(['\"])([^'\"\\n]+)['\"]\\s*\\)"),
	regexp.MustCompile("\\brequire\\s*\\(\\s*(`)([^`\\n]+)`"),
}

// tsText is a TypeScript file with its comments blanked (each byte of a comment but a line break
// becomes a space, so offsets and lines hold) and the string literals it holds.
type tsText struct {
	blanked []byte
	strings []tsString
}

type tsString struct {
	value string
	line  int
}

// lexTypeScript blanks the comments of src and collects its string literals: quoted strings, and
// template literals with no substitution. It follows template substitutions so that a brace or a
// quote inside one ends nothing. It does not tell a regular expression literal from a division.
func lexTypeScript(src []byte) tsText {
	out := slices.Clone(src)
	var found []tsString
	line := 1
	// braces counts the open braces of code; templates holds, for each open template
	// substitution, the count at which its closing brace returns to the template's text.
	braces := 0
	var templates []int
	blank := func(from, to int) {
		for i := from; i < to; i++ {
			if out[i] == '\n' {
				line++
			} else {
				out[i] = ' '
			}
		}
	}
	// quoted reads a '…' or "…" literal whose quote is at i: the index after it, its value, and
	// whether a quote closed it before the line ended.
	quoted := func(i int) (int, string, bool) {
		quote := src[i]
		var b strings.Builder
		for j := i + 1; j < len(src); j++ {
			switch c := src[j]; {
			case c == '\\' && j+1 < len(src):
				if src[j+1] == '\n' {
					line++
				}
				b.WriteByte(src[j+1])
				j++
			case c == quote:
				return j + 1, b.String(), true
			case c == '\n':
				return j, b.String(), false
			default:
				b.WriteByte(c)
			}
		}
		return len(src), b.String(), false
	}
	// template reads template text from i up to its closing backquote or its next ${: the index
	// after either, the text, and which of the two ended it.
	template := func(i int) (next int, value string, closed, substitution bool) {
		var b strings.Builder
		for j := i; j < len(src); j++ {
			switch c := src[j]; {
			case c == '\\' && j+1 < len(src):
				if src[j+1] == '\n' {
					line++
				}
				b.WriteByte(src[j+1])
				j++
			case c == '`':
				return j + 1, b.String(), true, false
			case c == '$' && j+1 < len(src) && src[j+1] == '{':
				return j + 2, b.String(), false, true
			default:
				if c == '\n' {
					line++
				}
				b.WriteByte(c)
			}
		}
		return len(src), b.String(), false, false
	}
	for i := 0; i < len(src); {
		c := src[i]
		switch {
		case c == '\n':
			line++
			i++
		case c == '/' && i+1 < len(src) && src[i+1] == '/':
			end := i
			for end < len(src) && src[end] != '\n' {
				end++
			}
			blank(i, end)
			i = end
		case c == '/' && i+1 < len(src) && src[i+1] == '*':
			end := i + 2
			for end+1 < len(src) && (src[end] != '*' || src[end+1] != '/') {
				end++
			}
			end = min(end+2, len(src))
			blank(i, end)
			i = end
		case c == '\'' || c == '"':
			start := line
			next, value, closed := quoted(i)
			if closed {
				found = append(found, tsString{value: value, line: start})
			}
			i = next
		case c == '`':
			start := line
			next, value, closed, substitution := template(i + 1)
			if closed {
				found = append(found, tsString{value: value, line: start})
			}
			if substitution {
				templates = append(templates, braces)
				braces++
			}
			i = next
		case c == '{':
			braces++
			i++
		case c == '}':
			braces--
			i++
			if n := len(templates); n > 0 && templates[n-1] == braces {
				templates = templates[:n-1]
				next, _, _, substitution := template(i)
				if substitution {
					templates = append(templates, braces)
					braces++
				}
				i = next
			}
		default:
			i++
		}
	}
	return tsText{blanked: out, strings: found}
}

type tsSpec struct {
	spec string
	line int
}

// tsImports reads the import specifiers of a blanked TypeScript text, each once with its line.
func tsImports(text tsText) []tsSpec {
	seen := map[int]bool{}
	var specs []tsSpec
	for _, form := range tsImportForms {
		for _, at := range form.FindAllSubmatchIndex(text.blanked, -1) {
			start := at[4]
			if seen[start] {
				continue
			}
			seen[start] = true
			specs = append(specs, tsSpec{spec: string(text.blanked[at[4]:at[5]]), line: 1 + strings.Count(string(text.blanked[:start]), "\n")})
		}
	}
	sort.Slice(specs, func(a, b int) bool {
		if specs[a].line != specs[b].line {
			return specs[a].line < specs[b].line
		}
		return specs[a].spec < specs[b].spec
	})
	return specs
}

func isTypeScript(file string) bool {
	switch path.Ext(file) {
	case ".ts", ".tsx", ".mts", ".cts":
		return true
	}
	return false
}

// tsEdges reads the imports of every changed TypeScript file the head holds and resolves each:
// a relative specifier to the file it names, a workspace package (@legion/..., @sjawhar/...) to
// the directory whose package.json carries its name, and the file its exports name for a
// subpath where one does. An import is changed when the base's version of the file, at its old
// path for a rename, imported no module of the same name; every import of an added file is.
func (r *runner) tsEdges(present []string) []edge {
	packages, problems := r.workspacePackages()
	var edges []edge
	for _, file := range present {
		if !isTypeScript(file) {
			continue
		}
		src, err := os.ReadFile(filepath.Join(r.headTree, filepath.FromSlash(file)))
		if err != nil {
			edges = append(edges, unresolvedEdge("ts", file, "", 0, fmt.Sprintf("cannot read the file: %v", err)))
			continue
		}
		before := map[string]bool{}
		if old, oldPath, ok := r.baseSource(file); ok {
			for _, spec := range tsImports(lexTypeScript(old)) {
				before[tsModule(oldPath, spec.spec)] = true
			}
		}
		for _, spec := range tsImports(lexTypeScript(src)) {
			e := edge{Kind: "ts", From: end{Path: file}, Spec: spec.spec, Line: spec.line, Changed: !before[tsModule(file, spec.spec)]}
			r.resolveTS(&e, packages, problems)
			edges = append(edges, e)
		}
	}
	return edges
}

// tsSpecifier is the module part of a specifier: a ?query and a #fragment are taken off, as
// Bun's cache-busting imports (./envoy.ts?case) carry one. A specifier that starts with # is a
// package's subpath import and keeps it.
func tsSpecifier(spec string) string {
	spec, _, _ = strings.Cut(spec, "?")
	if at := strings.Index(spec, "#"); at > 0 {
		spec = spec[:at]
	}
	return spec
}

// tsModule names the module a file's specifier imports, to compare a file's imports with its
// base version's: a relative specifier as the path it names from the file's directory, any other
// as written.
func tsModule(file, spec string) string {
	spec = tsSpecifier(spec)
	if isRelative(spec) {
		return path.Join(path.Dir(file), spec)
	}
	return spec
}

func isRelative(spec string) bool {
	return strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../") || spec == "." || spec == ".."
}

type workspacePackage struct {
	dir     string
	exports json.RawMessage
}

// workspacePackages maps each package name to the directory of the one package.json, outside
// node_modules and testdata, that carries it. A name two directories carry maps to neither, and
// its problem is kept for an edge that imports it.
func (r *runner) workspacePackages() (map[string]workspacePackage, map[string]string) {
	packages := map[string]workspacePackage{}
	dirs := map[string][]string{}
	problems := map[string]string{}
	for _, file := range r.tree.packageJSONs {
		data, err := os.ReadFile(filepath.Join(r.headTree, filepath.FromSlash(file)))
		if err != nil {
			continue
		}
		var manifest struct {
			Name    string          `json:"name"`
			Exports json.RawMessage `json:"exports"`
		}
		if json.Unmarshal(data, &manifest) != nil || manifest.Name == "" {
			continue
		}
		dirs[manifest.Name] = append(dirs[manifest.Name], path.Dir(file))
		packages[manifest.Name] = workspacePackage{dir: path.Dir(file), exports: manifest.Exports}
	}
	for name, each := range dirs {
		if len(each) > 1 {
			delete(packages, name)
			problems[name] = fmt.Sprintf("package.json files of %s all carry the name %s", strings.Join(each, ", "), name)
		}
	}
	return packages, problems
}

// tsCandidates are the files a TypeScript specifier without an extension, or with a .js one that
// names its .ts source, may name.
func tsCandidates(p string) []string {
	candidates := []string{p}
	for _, ext := range []string{".ts", ".tsx", ".d.ts", ".mts", ".cts", ".js", ".mjs", ".cjs", ".json"} {
		candidates = append(candidates, p+ext)
	}
	for js, ts := range map[string]string{".js": ".ts", ".mjs": ".mts", ".cjs": ".cts", ".jsx": ".tsx"} {
		if strings.HasSuffix(p, js) {
			candidates = append(candidates, strings.TrimSuffix(p, js)+ts, strings.TrimSuffix(p, js)+".tsx")
		}
	}
	for _, index := range []string{"index.ts", "index.tsx", "index.js"} {
		candidates = append(candidates, p+"/"+index)
	}
	return candidates
}

func (r *runner) firstFile(candidates []string) (string, bool) {
	for _, candidate := range candidates {
		if r.exists(candidate) {
			return candidate, true
		}
	}
	return "", false
}

func (r *runner) resolveTS(e *edge, packages map[string]workspacePackage, problems map[string]string) {
	spec := tsSpecifier(e.Spec)
	if strings.Contains(spec, "${") {
		e.To, e.Scope, e.Problem = end{Path: spec}, scopeUnknown, "a template literal whose module part is not static text"
		return
	}
	switch {
	case isRelative(spec):
		target := path.Join(path.Dir(e.From.Path), spec)
		if strings.HasPrefix(target, "../") || target == ".." {
			e.To, e.Scope, e.Problem = end{Path: spec}, scopeUnknown, "the specifier leaves the repository"
			return
		}
		if file, ok := r.firstFile(tsCandidates(target)); ok {
			e.To, e.Scope = end{Path: file}, scopeRepo
			return
		}
		e.To, e.Scope, e.Problem = end{Path: target}, scopeUnknown, "no file of the head tree is the module it names"
		return
	case strings.HasPrefix(spec, "node:") || strings.HasPrefix(spec, "bun:") || spec == "bun":
		e.To, e.Scope = end{Path: spec}, scopeBuiltin
		return
	case strings.HasPrefix(spec, "/"):
		e.To, e.Scope, e.Problem = end{Path: spec}, scopeUnknown, "an absolute specifier names no file of the repository"
		return
	}
	name, subpath := spec, ""
	parts := strings.SplitN(spec, "/", 3)
	if strings.HasPrefix(spec, "@") && len(parts) >= 2 {
		name = parts[0] + "/" + parts[1]
		if len(parts) == 3 {
			subpath = parts[2]
		}
	} else if first, rest, ok := strings.Cut(spec, "/"); ok {
		name, subpath = first, rest
	}
	pkg, ok := packages[name]
	switch {
	case !ok && problems[name] != "":
		e.To, e.Scope, e.Problem = end{Path: spec}, scopeUnknown, problems[name]
	case !ok && (strings.HasPrefix(name, "@legion/") || strings.HasPrefix(name, "@sjawhar/")):
		e.To, e.Scope, e.Problem = end{Path: spec}, scopeUnknown, "no package.json of the head tree carries the name "+name
	case !ok:
		e.To, e.Scope = end{Path: name}, scopePackage
	case subpath == "":
		e.To, e.Scope = end{Path: pkg.dir}, scopeRepo
	default:
		if target, ok := exportTarget(pkg.exports, "./"+subpath); ok {
			if file, ok := r.firstFile(tsCandidates(path.Join(pkg.dir, target))); ok {
				e.To, e.Scope = end{Path: file}, scopeRepo
				return
			}
		}
		if file, ok := r.firstFile(tsCandidates(path.Join(pkg.dir, subpath))); ok {
			e.To, e.Scope = end{Path: file}, scopeRepo
			return
		}
		e.To, e.Scope, e.Problem = end{Path: path.Join(pkg.dir, subpath)}, scopeUnknown, "no file of the head tree is the subpath of "+name+" it names"
	}
}

// exportTarget reads the file a package.json exports map gives a subpath: a string, or the first
// string of its conditions, a key with one * taking the subpath's matching part.
func exportTarget(raw json.RawMessage, subpath string) (string, bool) {
	var exports map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &exports) != nil {
		return "", false
	}
	if value, ok := exports[subpath]; ok {
		return conditionTarget(value)
	}
	keys := make([]string, 0, len(exports))
	for key := range exports {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		prefix, suffix, ok := strings.Cut(key, "*")
		if !ok || !strings.HasPrefix(subpath, prefix) || !strings.HasSuffix(subpath, suffix) || len(subpath) < len(prefix)+len(suffix) {
			continue
		}
		star := subpath[len(prefix) : len(subpath)-len(suffix)]
		if target, ok := conditionTarget(exports[key]); ok {
			return strings.ReplaceAll(target, "*", star), true
		}
	}
	return "", false
}

func conditionTarget(raw json.RawMessage) (string, bool) {
	var target string
	if json.Unmarshal(raw, &target) == nil {
		return target, true
	}
	var conditions map[string]json.RawMessage
	if json.Unmarshal(raw, &conditions) != nil {
		return "", false
	}
	for _, condition := range []string{"bun", "import", "types", "default", "require", "node"} {
		if value, ok := conditions[condition]; ok {
			if target, ok := conditionTarget(value); ok {
				return target, true
			}
		}
	}
	return "", false
}
