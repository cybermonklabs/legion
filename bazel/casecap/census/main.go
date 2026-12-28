// census lists the cases in the sources supplied to the pinned rules_go test main.
package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/build"
	"go/doc"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type request struct {
	Label    string
	Files    []string
	Tags     []string
	Arch     string
	Run      string
	Skip     string
	ExactTag string
	Shard    int
	Shards   int
	Race     bool
}

// answer carries the request's label with its names, so a reader pairs the two by name rather
// than by the position of a line in a stream it did not write. Absent holds every other case of
// the request's files with the reason this target does not run it, so that a reader can hold the
// binary's own listing to this answer: a name in neither list is one this census never saw.
type answer struct {
	Label  string
	Names  []string
	Absent []absent
}

// absent is a case the target does not run. OtherShard says that its shard is the reason, which the
// binary's own listing as that shard confirms.
type absent struct {
	Name       string
	Reason     string
	OtherShard bool
}

type parsed struct {
	tests, fuzz, examples []string
	constraint            string
}

func source(file string) (parsed, error) {
	f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return parsed{}, err
	}
	var p parsed
	for _, group := range f.Comments {
		if group.Pos() >= f.Package {
			break
		}
		for _, comment := range group.List {
			if text, ok := strings.CutPrefix(comment.Text, "//go:build "); ok {
				p.constraint = strings.TrimSpace(text)
			}
		}
	}
	aliases := map[string]bool{}
	for _, imp := range f.Imports {
		if imp.Path.Value == `"testing"` {
			alias := "testing"
			if imp.Name != nil {
				alias = imp.Name.Name
			}
			aliases[alias] = true
		}
	}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Type.Results != nil || fn.Type.TypeParams != nil || len(fn.Type.Params.List) != 1 {
			continue
		}
		param := fn.Type.Params.List[0]
		if len(param.Names) > 1 {
			continue
		}
		ptr, ok := param.Type.(*ast.StarExpr)
		if !ok {
			continue
		}
		var typeName string
		switch typ := ptr.X.(type) {
		case *ast.SelectorExpr:
			if id, ok := typ.X.(*ast.Ident); ok && aliases[id.Name] {
				typeName = typ.Sel.Name
			}
		case *ast.Ident:
			if aliases["."] {
				typeName = typ.Name
			}
		}
		switch {
		case strings.HasPrefix(fn.Name.Name, "Test") && typeName == "T":
			p.tests = append(p.tests, fn.Name.Name)
		case strings.HasPrefix(fn.Name.Name, "Fuzz") && typeName == "F":
			p.fuzz = append(p.fuzz, fn.Name.Name)
		}
	}
	for _, ex := range doc.Examples(f) {
		if ex.Output != "" || ex.EmptyOutput {
			p.examples = append(p.examples, "Example"+ex.Name)
		}
	}
	return p, nil
}

// Go test -run and -skip split unescaped slashes and alternatives outside groups and
// character classes. A child match may run the parent; a child skip cannot skip it.
func topPatterns(pattern string, skip bool) ([]*regexp.Regexp, error) {
	if pattern == "" {
		return nil, nil
	}
	var out []*regexp.Regexp
	start, end, group, class := 0, -1, 0, 0
	for i := 0; i <= len(pattern); i++ {
		if i == len(pattern) || (pattern[i] == '|' && group == 0 && class == 0) {
			stop := end
			if stop < 0 {
				stop = i
			}
			if !skip || end < 0 {
				p, err := regexp.Compile(pattern[start:stop])
				if err != nil {
					return nil, err
				}
				out = append(out, p)
			}
			start, end = i+1, -1
			continue
		}
		switch pattern[i] {
		case '\\':
			i++
		case '[':
			class++
		case ']':
			if class > 0 {
				class--
			}
		case '(':
			if class == 0 {
				group++
			}
		case ')':
			if class == 0 && group > 0 {
				group--
			}
		case '/':
			if class == 0 && group == 0 && end < 0 {
				end = i
			}
		}
	}
	return out, nil
}

func matches(patterns []*regexp.Regexp, name string) bool {
	for _, p := range patterns {
		if p.MatchString(name) {
			return true
		}
	}
	return false
}

func collect(req request, cache map[string]parsed, matched map[string]bool) ([]string, []absent, error) {
	ctx := build.Default
	ctx.GOOS, ctx.GOARCH, ctx.CgoEnabled = "linux", req.Arch, true
	ctx.BuildTags = append(ctx.BuildTags, req.Tags...)
	if req.Race {
		ctx.BuildTags = append(ctx.BuildTags, "race")
	}
	run, err := topPatterns(req.Run, false)
	if err != nil {
		return nil, nil, err
	}
	skip, err := topPatterns(req.Skip, true)
	if err != nil {
		return nil, nil, err
	}
	found, left, seen := []string{}, []absent{}, map[string]bool{}
	index := 0
	config := req.Arch + "\x00" + strings.Join(ctx.BuildTags, "\x00") + "\x00"
	for _, file := range req.Files {
		matchKey := config + file
		match, known := matched[matchKey]
		if !known {
			match, err = ctx.MatchFile(filepath.Dir(file), filepath.Base(file))
			if err != nil {
				return nil, nil, err
			}
			matched[matchKey] = match
		}
		if !match {
			continue
		}
		p, inCache := cache[file]
		if !inCache {
			p, err = source(file)
			if err != nil {
				return nil, nil, err
			}
			cache[file] = p
		}
		// A --tagged wrapper runs the tests of the files whose build constraint is its tag, alone or
		// with testhooks, unless the target names the tests it runs itself.
		eligible := req.ExactTag == "" || req.ExactTag == p.constraint || p.constraint == req.ExactTag+" && testhooks" || req.Run != ""
		add := func(name string, inShard bool) error {
			if seen[name] {
				return fmt.Errorf("ambiguous Go case %s", name)
			}
			seen[name] = true
			reason := ""
			switch {
			case !inShard:
				reason = fmt.Sprintf("it is in another shard: this target runs shard %d of %d", req.Shard, req.Shards)
			case !eligible:
				reason = fmt.Sprintf("the build constraint of %s is %q and this target runs the tests of the files tagged %q", file, p.constraint, req.ExactTag)
			case len(run) > 0 && !matches(run, name):
				reason = fmt.Sprintf("-test.run %s does not match it", req.Run)
			case matches(skip, name):
				reason = fmt.Sprintf("-test.skip %s matches it", req.Skip)
			default:
				found = append(found, name)
				return nil
			}
			left = append(left, absent{Name: name, Reason: reason, OtherShard: !inShard})
			return nil
		}
		for _, name := range p.tests {
			inShard := req.Shards <= 1 || index%req.Shards == req.Shard
			index++
			if err := add(name, inShard); err != nil {
				return nil, nil, err
			}
		}
		// The rules_go generator partitions only testing.InternalTest, not examples or fuzz.
		for _, group := range [][]string{p.fuzz, p.examples} {
			for _, name := range group {
				if err := add(name, true); err != nil {
					return nil, nil, err
				}
			}
		}
	}
	return found, left, nil
}

func main() {
	d := json.NewDecoder(os.Stdin)
	e := json.NewEncoder(os.Stdout)
	cache := map[string]parsed{}
	matched := map[string]bool{}
	for {
		var req request
		err := d.Decode(&req)
		if err == io.EOF {
			return
		}
		names, left := []string{}, []absent{}
		if err == nil {
			names, left, err = collect(req, cache, matched)
		}
		if err == nil {
			err = e.Encode(answer{Label: req.Label, Names: names, Absent: left})
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", req.Label, err)
			os.Exit(1)
		}
	}
}
