package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

type module struct{ dir, name string }
type reference struct {
	file         string
	line         int
	kind, target string
}

func importTarget(name string, modules []module) string {
	for _, m := range modules {
		if name == m.name {
			return m.dir
		}
		if strings.HasPrefix(name, m.name+"/") {
			return path.Join(m.dir, strings.TrimPrefix(name, m.name+"/"))
		}
	}
	return ""
}

func moduleDir(file string, modules []module) string {
	best := ""
	for _, m := range modules {
		if strings.HasPrefix(file, m.dir+"/") && len(m.dir) > len(best) {
			best = m.dir
		}
	}
	return best
}

var pathToken = regexp.MustCompile(`[A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.*?-]+)+`)

// pathMatch is one path token of a comment or string, at its offset, and the file or directory it
// names.
type pathMatch struct {
	at           int
	text, target string
}

// pathMatches resolves each path token of text in file: a module's import path, a file or directory
// of the tree, or one relative to file's module.
func pathMatches(file, text string, modules []module, files map[string]bool) []pathMatch {
	var matches []pathMatch
	for _, at := range pathToken.FindAllStringIndex(text, -1) {
		s := strings.TrimRight(text[at[0]:at[1]], ".")
		target := importTarget(s, modules)
		if target == "" && files[s] {
			target = s
		}
		if target == "" {
			candidate := path.Join(moduleDir(file, modules), s)
			if files[candidate] {
				target = candidate
			}
		}
		if target != "" {
			matches = append(matches, pathMatch{at[0], s, target})
		}
	}
	return matches
}

func pathReferences(file, text, kind string, line int, modules []module, files map[string]bool) []reference {
	var refs []reference
	for _, m := range pathMatches(file, text, modules, files) {
		refs = append(refs, reference{file, line + strings.Count(text[:m.at], "\n"), kind, m.target})
	}
	return refs
}

// goText is one comment or non-import string literal of a Go file, a string unquoted. lines says
// whether a newline in text is one of the file's, as in a comment or a raw string, and not an escape.
type goText struct {
	kind  string
	line  int
	text  string
	lines bool
}

// lineAt is the file's line of offset at in t's text.
func (t goText) lineAt(at int) int {
	if !t.lines {
		return t.line
	}
	return t.line + strings.Count(t.text[:at], "\n")
}

// scanGo calls fn with each token of body, comments included, and returns fn's error or the first
// scan error.
func scanGo(file string, body []byte, fn func(token.Position, token.Token, string) error) error {
	var scan scanner.Scanner
	tf := token.NewFileSet().AddFile(file, -1, len(body))
	var scanErr error
	scan.Init(tf, body, func(p token.Position, msg string) {
		if scanErr == nil {
			scanErr = fmt.Errorf("%s: %s", p, msg)
		}
	}, scanner.ScanComments)
	for {
		pos, tok, lit := scan.Scan()
		if tok == token.EOF {
			return scanErr
		}
		if err := fn(tf.Position(pos), tok, lit); err != nil {
			return err
		}
	}
}

// goTexts parses file's imports and lists its comments and the string literals that are no import
// path.
func goTexts(file string, body []byte) (*token.FileSet, *ast.File, []goText, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, body, parser.ImportsOnly)
	if err != nil {
		return nil, nil, nil, err
	}
	imports := map[int]bool{}
	for _, im := range f.Imports {
		imports[fset.Position(im.Path.Pos()).Offset] = true
	}
	var texts []goText
	err = scanGo(file, body, func(p token.Position, tok token.Token, lit string) error {
		switch {
		case tok == token.COMMENT:
			texts = append(texts, goText{"comment", p.Line, lit, true})
		case tok == token.STRING && !imports[p.Offset]:
			text, err := strconv.Unquote(lit)
			if err != nil {
				return err
			}
			texts = append(texts, goText{"string", p.Line, text, lit[0] == '`'})
		}
		return nil
	})
	return fset, f, texts, err
}

func goReferences(file string, body []byte, modules []module, files map[string]bool) ([]reference, error) {
	fset, f, texts, err := goTexts(file, body)
	if err != nil {
		return nil, err
	}
	var refs []reference
	for _, im := range f.Imports {
		name, err := strconv.Unquote(im.Path.Value)
		if err != nil {
			return nil, err
		}
		if target := importTarget(name, modules); target != "" {
			refs = append(refs, reference{file, fset.Position(im.Path.Pos()).Line, "go-import", target})
		}
	}
	for _, t := range texts {
		refs = append(refs, pathReferences(file, t.text, t.kind, t.line, modules, files)...)
	}
	return refs, nil
}

type buildToken struct {
	text   string
	line   int
	quoted bool
}

func lexBuild(body []byte) ([]buildToken, error) {
	var result []buildToken
	line := 1
	for i := 0; i < len(body); {
		c := body[i]
		if c == '\n' {
			line++
			i++
			continue
		}
		if c == ' ' || c == '\r' || c == '\t' {
			i++
			continue
		}
		if c == '#' {
			for i < len(body) && body[i] != '\n' {
				i++
			}
			continue
		}
		start := i
		at := line
		if c == '\'' || c == '"' {
			q := c
			width := 1
			if i+2 < len(body) && body[i+1] == q && body[i+2] == q {
				width = 3
			}
			i += width
			content := i
			for i < len(body) {
				if body[i] == '\\' && i+1 < len(body) {
					i += 2
					continue
				}
				if body[i] == q && (width == 1 || i+2 < len(body) && body[i+1] == q && body[i+2] == q) {
					break
				}
				if body[i] == '\n' {
					line++
				}
				i++
			}
			if i == len(body) {
				return nil, fmt.Errorf("line %d: unclosed string", at)
			}
			text := string(body[content:i])
			i += width
			result = append(result, buildToken{text, at, true})
			continue
		}
		if c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' {
			i++
			for i < len(body) && (body[i] == '_' || body[i] >= 'a' && body[i] <= 'z' || body[i] >= 'A' && body[i] <= 'Z' || body[i] >= '0' && body[i] <= '9') {
				i++
			}
		} else {
			i++
		}
		result = append(result, buildToken{string(body[start:i]), at, false})
	}
	return result, nil
}

func labelTarget(file, label string, load bool) string {
	if strings.HasPrefix(label, "@") {
		return ""
	}
	dir := path.Dir(file)
	if strings.HasPrefix(label, "//") {
		label = strings.TrimPrefix(label, "//")
		dir = ""
	} else if !strings.HasPrefix(label, ":") {
		return ""
	}
	pkg, target, colon := strings.Cut(label, ":")
	if !colon {
		pkg = label
		target = path.Base(pkg)
	}
	pkg = path.Join(dir, pkg)
	if load {
		return path.Join(pkg, target)
	}
	return pkg
}

func buildReferences(file string, body []byte) ([]reference, error) {
	tokens, err := lexBuild(body)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	var refs []reference
	for i, t := range tokens {
		if t.quoted {
			continue
		}
		if t.text == "load" && i+2 < len(tokens) && tokens[i+1].text == "(" && tokens[i+2].quoted {
			x := tokens[i+2]
			if target := labelTarget(file, x.text, true); target != "" {
				refs = append(refs, reference{file, x.line, "build-load", target})
			}
		}
		if t.text != "deps" || i+1 >= len(tokens) || tokens[i+1].text != "=" {
			continue
		}
		depth := 0
		for j := i + 2; j < len(tokens); j++ {
			x := tokens[j]
			if !x.quoted {
				if depth == 0 && (x.text == "," || x.text == ")") {
					break
				}
				switch x.text {
				case "[", "(", "{":
					depth++
				case "]", ")", "}":
					depth--
				}
				continue
			}
			if j+1 < len(tokens) && tokens[j+1].text == ":" {
				continue
			}
			if target := labelTarget(file, x.text, false); target != "" {
				refs = append(refs, reference{file, x.line, "build-deps", target})
			}
		}
	}
	return refs, nil
}

func dockerReferences(file string, body []byte) ([]reference, error) {
	var refs []reference
	lines := strings.Split(string(body), "\n")
	for i := 0; i < len(lines); i++ {
		start := i + 1
		s := strings.TrimSpace(lines[i])
		for strings.HasSuffix(s, "\\") && i+1 < len(lines) {
			i++
			s = strings.TrimSuffix(s, "\\") + " " + strings.TrimSpace(lines[i])
		}
		verb, rest, ok := strings.Cut(s, " ")
		if !ok || !strings.EqualFold(verb, "COPY") {
			continue
		}
		rest = strings.TrimSpace(rest)
		stage := false
		for strings.HasPrefix(rest, "--") {
			option, after, ok := strings.Cut(rest, " ")
			if !ok {
				return nil, fmt.Errorf("%s:%d: COPY has no sources", file, start)
			}
			if strings.HasPrefix(option, "--from=") {
				stage = true
			}
			rest = strings.TrimSpace(after)
		}
		if stage {
			continue
		}
		var args []string
		if strings.HasPrefix(rest, "[") {
			if err := json.Unmarshal([]byte(rest), &args); err != nil {
				return nil, fmt.Errorf("%s:%d: %w", file, start, err)
			}
		} else {
			args = strings.Fields(rest)
		}
		if len(args) < 2 {
			return nil, fmt.Errorf("%s:%d: COPY needs a source and destination", file, start)
		}
		for _, source := range args[:len(args)-1] {
			source = strings.Trim(source, "\"'")
			source = strings.TrimPrefix(source, "./")
			if wildcard := strings.IndexAny(source, "*?["); wildcard >= 0 {
				source = path.Dir(source[:wildcard] + "wildcard")
			}
			refs = append(refs, reference{file, start, "docker-copy", path.Clean(source)})
		}
	}
	return refs, nil
}

func references(file string, body []byte, modules []module, files map[string]bool) ([]reference, error) {
	base := path.Base(file)
	switch {
	case strings.HasSuffix(file, ".go"):
		return goReferences(file, body, modules, files)
	case base == "BUILD" || base == "BUILD.bazel" || strings.HasSuffix(base, ".bzl"):
		return buildReferences(file, body)
	case base == "Dockerfile" || strings.HasSuffix(base, ".Dockerfile") || strings.HasPrefix(base, "Dockerfile.") && !strings.HasSuffix(base, ".dockerignore"):
		return dockerReferences(file, body)
	}
	return nil, nil
}

func sortReferences(refs []reference) []reference {
	sort.Slice(refs, func(i, j int) bool {
		a, b := refs[i], refs[j]
		if a.file != b.file {
			return a.file < b.file
		}
		if a.line != b.line {
			return a.line < b.line
		}
		if a.kind != b.kind {
			return a.kind < b.kind
		}
		return a.target < b.target
	})
	result := refs[:0]
	for _, r := range refs {
		if len(result) == 0 || result[len(result)-1] != r {
			result = append(result, r)
		}
	}
	return result
}
