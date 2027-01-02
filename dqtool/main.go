// Command prune finishes a cut of Go code: it deletes what the cut left without a use, and lists each test that goes with it.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/format"
	"go/token"
	"go/types"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"time"

	"golang.org/x/tools/go/packages"
)

type config struct{ name, goos, tags, cgo string }

var configs = []config{
	{"default", "linux", "", "1"},
	{"hooks", "linux", "testhooks,multiprocess", "1"},
	{"e2e", "linux", "e2e", "1"},
	{"darwin", "darwin", "", "0"},
}

var (
	dir      = flag.String("dir", "", "the module")
	baseline = flag.String("baseline", "", "file of dead functions and unused objects of main, one key for each line")
	keepFile = flag.String("keep", "", "file of keys that stay")
	mode     = flag.String("mode", "check", "check, baseline, prune or tests")
	out      = flag.String("out", "", "file for the record")
	rounds   = flag.Int("rounds", 12, "most rounds")
	only     = flag.String("configs", "default,hooks,e2e,darwin", "configurations")
	deadcode = flag.String("deadcode", "deadcode", "the deadcode program")
)

type problem struct{ File, Pos, Pkg, Msg, Config string }

var record = struct {
	Problems []problem
	Deleted  []string
	Tests    []string
	Files    []string
	Restored []string
	Lines    map[string]int
}{Lines: map[string]int{}}

func die(err error) {
	if err != nil {
		fmt.Println("UNKNOWN", err)
		os.Exit(2)
	}
}

func say(format string, args ...any) {
	fmt.Printf(time.Now().UTC().Format("15:04:05")+" "+format+"\n", args...)
}

func (c config) env() []string {
	return append(os.Environ(), "GOOS="+c.goos, "CGO_ENABLED="+c.cgo, "GOWORK=off")
}

func used() []config {
	var list []config
	for _, c := range configs {
		if slices.Contains(strings.Split(*only, ","), c.name) {
			list = append(list, c)
		}
	}
	return list
}

func load(c config, tests bool) ([]*packages.Package, *token.FileSet) {
	fset := token.NewFileSet()
	loaded, err := packages.Load(&packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedImports |
			packages.NeedTypes | packages.NeedSyntax | packages.NeedTypesInfo | packages.NeedForTest | packages.NeedExportFile,
		Dir: *dir, Env: c.env(), BuildFlags: []string{"-tags=" + c.tags}, Tests: tests, Fset: fset,
	}, "./...")
	die(err)
	if len(loaded) < 20 {
		die(fmt.Errorf("only %d packages loaded for %s", len(loaded), c.name))
	}
	return loaded, fset
}

func rel(name string) string {
	base, _ := filepath.Abs(*dir)
	if r, err := filepath.Rel(base, name); err == nil {
		return r
	}
	return name
}

// problems lists the type errors of a load, each place once.
func problems(c config, pkgs []*packages.Package) []problem {
	seen := map[string]bool{}
	var list []problem
	for _, p := range pkgs {
		for _, e := range p.Errors {
			if e.Kind == packages.ListError && strings.Contains(e.Msg, "\n") {
				continue // the compiler's own output of a package that the type check reads anyway
			}
			file, rest, _ := strings.Cut(e.Pos, ":")
			key := e.Pos + e.Msg
			if seen[key] {
				continue
			}
			seen[key] = true
			list = append(list, problem{rel(file), rest, p.PkgPath, e.Msg, c.name})
		}
	}
	return list
}

type edit struct{ from, to int }

// cuts collects what goes from each file.
type cuts map[string][]edit

func (c cuts) apply() {
	for name, edits := range c {
		content, err := os.ReadFile(name)
		die(err)
		sort.Slice(edits, func(i, j int) bool { return edits[i].from < edits[j].from })
		var left bytes.Buffer
		at := 0
		for _, e := range edits {
			if e.to <= at {
				continue
			}
			from := max(e.from, at)
			left.Write(content[at:from])
			at = e.to
		}
		left.Write(content[at:])
		result := left.Bytes()
		if formatted, err := format.Source(result); err == nil {
			result = formatted
		} else {
			fmt.Println("UNFORMATTED", rel(name), err)
		}
		if bare(result) {
			record.Files = append(record.Files, rel(name))
			die(os.Remove(name))
			continue
		}
		die(os.WriteFile(name, result, 0o644))
	}
}

var declared = regexp.MustCompile(`(?m)^(func|type|var|const|import)\b`)

func bare(content []byte) bool {
	for _, m := range declared.FindAllSubmatch(content, -1) {
		if string(m[1]) != "import" {
			return false
		}
	}
	return !bytes.Contains(content, []byte("//go:embed"))
}

func whole(fset *token.FileSet, doc *ast.CommentGroup, node ast.Node) (string, edit) {
	from, to := node.Pos(), node.End()
	if doc != nil {
		from = doc.Pos()
	}
	file := fset.File(node.Pos())
	e := edit{file.Offset(from), file.Offset(to)}
	content, err := os.ReadFile(file.Name())
	die(err)
	for e.to < len(content) && content[e.to] != '\n' { // a comment behind the declaration
		e.to++
	}
	if e.to < len(content) {
		e.to++
	}
	for e.from > 0 && (content[e.from-1] == '\t' || content[e.from-1] == ' ') {
		e.from--
	}
	return file.Name(), e
}

func receiver(f *ast.FuncDecl) string {
	if f.Recv == nil || len(f.Recv.List) == 0 {
		return ""
	}
	t := f.Recv.List[0].Type
	for {
		switch v := t.(type) {
		case *ast.StarExpr:
			t = v.X
		case *ast.IndexExpr:
			t = v.X
		case *ast.IndexListExpr:
			t = v.X
		case *ast.ParenExpr:
			t = v.X
		case *ast.Ident:
			return v.Name
		default:
			return "?"
		}
	}
}

func funcKey(name string, f *ast.FuncDecl) string {
	if r := receiver(f); r != "" {
		return filepath.Dir(name) + "." + r + "." + f.Name.Name
	}
	return filepath.Dir(name) + "." + f.Name.Name
}

func objectKey(file string, name string) string { return filepath.Dir(file) + "." + name }

// imports removes each import that a file no longer uses.
func imports(list []problem, pkgs []*packages.Package, fset *token.FileSet, c cuts) int {
	lines := map[string]bool{}
	for _, p := range list {
		if strings.Contains(p.Msg, "imported and not used") || strings.Contains(p.Msg, "imported as") && strings.Contains(p.Msg, "not used") {
			line, _, _ := strings.Cut(p.Pos, ":")
			lines[p.File+":"+line] = true
		}
	}
	n := 0
	done := map[string]bool{}
	for _, p := range pkgs {
		for _, f := range p.Syntax {
			name := rel(fset.File(f.Pos()).Name())
			for _, spec := range f.Imports {
				key := fmt.Sprintf("%s:%d", name, fset.Position(spec.Pos()).Line)
				if lines[key] && !done[key] {
					done[key] = true
					file, e := whole(fset, spec.Doc, spec)
					c[file] = append(c[file], e)
					n++
				}
			}
		}
	}
	return n
}

var missing = regexp.MustCompile(`\(missing method (\w+)\)`)

func readKeys(name string) map[string]bool {
	keys := map[string]bool{}
	if name == "" {
		return keys
	}
	f, err := os.Open(name)
	die(err)
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		if line := strings.TrimSpace(scanner.Text()); line != "" {
			keys[line] = true
		}
	}
	return keys
}

// dead is each function that no program reaches, in every configuration that compiles its file.
func dead() map[string]bool {
	reached, unreached := map[string]bool{}, map[string]bool{}
	for _, c := range used() {
		list := exec.Command("go", "list", "-tags="+c.tags, "-f", `{{if eq .Name "main"}}{{.ImportPath}}{{end}}`, "./...")
		list.Dir, list.Env = *dir, c.env()
		mains, err := list.Output()
		die(err)
		args := append([]string{"-json", "-tags=" + c.tags}, strings.Fields(string(mains))...)
		run := exec.Command(*deadcode, args...)
		run.Dir, run.Env, run.Stderr = *dir, c.env(), os.Stderr
		text, err := run.Output()
		die(err)
		var found []struct {
			Path  string
			Funcs []struct {
				Name     string
				Position struct{ File string }
			}
		}
		die(json.Unmarshal(text, &found))
		here := map[string]bool{}
		for _, p := range found {
			for _, f := range p.Funcs {
				name := strings.NewReplacer("(", "", ")", "", "*", "").Replace(f.Name)
				here[objectKey(rel(absolute(f.Position.File)), name)] = true
			}
		}
		if len(here) == 0 {
			die(fmt.Errorf("deadcode found nothing for %s", c.name))
		}
		say("deadcode %s: %d unreached", c.name, len(here))
		pkgs, fset := load(c, false)
		for _, p := range pkgs {
			for _, f := range p.Syntax {
				name := rel(fset.File(f.Pos()).Name())
				for _, d := range f.Decls {
					if fn, ok := d.(*ast.FuncDecl); ok {
						key := funcKey(name, fn)
						if here[key] {
							unreached[key] = true
						} else {
							reached[key] = true
						}
					}
				}
			}
		}
		pkgs = nil
		debug.FreeOSMemory()
	}
	for key := range reached {
		delete(unreached, key)
	}
	return unreached
}

func absolute(name string) string {
	if filepath.IsAbs(name) {
		return name
	}
	base, _ := filepath.Abs(*dir)
	return filepath.Join(base, name)
}

// unused is each type, constant and variable of a package that nothing names, in every configuration.
func unused(tests bool) (map[string]bool, []string) {
	named, defined := map[string]bool{}, map[string]bool{}
	read, fields := map[string]bool{}, map[string]bool{}
	for _, c := range used() {
		pkgs, fset := load(c, tests)
		key := func(o types.Object) string {
			if o == nil || o.Pkg() == nil || !o.Pos().IsValid() || fset.File(o.Pos()) == nil {
				return ""
			}
			return fmt.Sprintf("%s:%d:%s", rel(fset.File(o.Pos()).Name()), fset.Position(o.Pos()).Line, o.Name())
		}
		for _, p := range pkgs {
			for _, f := range p.Syntax {
				for _, d := range f.Decls {
					g, ok := d.(*ast.GenDecl)
					if !ok || g.Tok == token.IMPORT {
						continue
					}
					for _, s := range g.Specs {
						switch s := s.(type) {
						case *ast.TypeSpec:
							defined[key(p.TypesInfo.Defs[s.Name])] = true
							if st, ok := s.Type.(*ast.StructType); ok {
								for _, fl := range st.Fields.List {
									for _, n := range fl.Names {
										fields[key(p.TypesInfo.Defs[n])] = true
									}
								}
							}
						case *ast.ValueSpec:
							for _, n := range s.Names {
								if n.Name != "_" {
									defined[key(p.TypesInfo.Defs[n])] = true
								}
							}
						}
					}
				}
				asserted := map[ast.Node]bool{}
				written := map[*ast.Ident]bool{}
				var inside []string
				ast.Inspect(f, func(n ast.Node) bool {
					switch n := n.(type) {
					case *ast.GenDecl:
						for _, s := range n.Specs {
							if v, ok := s.(*ast.ValueSpec); ok && len(v.Names) == 1 && v.Names[0].Name == "_" {
								asserted[s] = true
							}
						}
					case *ast.ValueSpec:
						if asserted[n] {
							return false
						}
					case *ast.KeyValueExpr:
						if id, ok := n.Key.(*ast.Ident); ok {
							written[id] = true
						}
					case *ast.AssignStmt:
						for _, l := range n.Lhs {
							if s, ok := l.(*ast.SelectorExpr); ok {
								written[s.Sel] = true
							}
						}
					case *ast.Ident:
						o := p.TypesInfo.Uses[n]
						k := key(o)
						if k == "" {
							return true
						}
						if v, ok := o.(*types.Var); ok && v.IsField() {
							if !written[n] {
								read[k] = true
							}
							return true
						}
						named[k] = true
					}
					return true
				})
				_ = inside
			}
		}
		pkgs = nil
		debug.FreeOSMemory()
	}
	result := map[string]bool{}
	for k := range defined {
		if k != "" && !named[k] {
			result[k] = true
		}
	}
	var unread []string
	for k := range fields {
		if k != "" && !read[k] {
			unread = append(unread, k)
		}
	}
	sort.Strings(unread)
	return result, unread
}

// stable names a place without its line, so that a list of main still fits after a cut.
func stable(k string) string {
	parts := strings.Split(k, ":")
	return objectKey(parts[0], parts[len(parts)-1])
}

func deleteFuncs(keys map[string]bool, tests bool) int {
	c, n, done := cuts{}, 0, map[string]bool{}
	for _, cfg := range used() {
		pkgs, fset := load(cfg, tests)
		for _, p := range pkgs {
			for _, f := range p.Syntax {
				name := rel(fset.File(f.Pos()).Name())
				if strings.HasPrefix(name, "..") {
					continue
				}
				for _, d := range f.Decls {
					fn, ok := d.(*ast.FuncDecl)
					if !ok || !keys[funcKey(name, fn)] {
						continue
					}
					place := fmt.Sprintf("%s:%d", name, fset.Position(fn.Pos()).Line)
					if done[place] {
						continue
					}
					done[place] = true
					file, e := whole(fset, fn.Doc, fn)
					c[file] = append(c[file], e)
					record.Deleted = append(record.Deleted, funcKey(name, fn))
					record.Lines[name] += fset.Position(fn.End()).Line - fset.Position(fn.Pos()).Line + 1
					n++
				}
			}
		}
	}
	c.apply()
	return n
}

// deleteObjects removes types, constants and variables. A constant of a group that counts stays, since its place gives the next ones their value.
func deleteObjects(keys map[string]bool, tests bool) int {
	c, n, done := cuts{}, 0, map[string]bool{}
	for _, cfg := range used() {
		pkgs, fset := load(cfg, tests)
		for _, p := range pkgs {
			for _, f := range p.Syntax {
				name := rel(fset.File(f.Pos()).Name())
				if strings.HasPrefix(name, "..") {
					continue
				}
				for _, d := range f.Decls {
					g, ok := d.(*ast.GenDecl)
					if !ok || g.Tok == token.IMPORT {
						continue
					}
					var go_ []ast.Spec
					counts := g.Tok == token.CONST && slices.ContainsFunc(g.Specs, func(s ast.Spec) bool { return len(s.(*ast.ValueSpec).Values) == 0 })
					for _, s := range g.Specs {
						var names []*ast.Ident
						switch s := s.(type) {
						case *ast.TypeSpec:
							names = []*ast.Ident{s.Name}
						case *ast.ValueSpec:
							names = s.Names
						}
						all := len(names) > 0
						for _, id := range names {
							all = all && keys[fmt.Sprintf("%s:%d:%s", name, fset.Position(id.Pos()).Line, id.Name)]
						}
						if all {
							go_ = append(go_, s)
						}
					}
					place := fmt.Sprintf("%s:%d", name, fset.Position(g.Pos()).Line)
					if len(go_) == 0 || counts && len(go_) != len(g.Specs) || done[place] {
						continue
					}
					done[place] = true
					if len(go_) == len(g.Specs) {
						file, e := whole(fset, g.Doc, g)
						c[file] = append(c[file], e)
					} else {
						for _, s := range go_ {
							var doc *ast.CommentGroup
							switch s := s.(type) {
							case *ast.TypeSpec:
								doc = s.Doc
							case *ast.ValueSpec:
								doc = s.Doc
							}
							file, e := whole(fset, doc, s)
							c[file] = append(c[file], e)
						}
					}
					for _, s := range go_ {
						record.Lines[name] += fset.Position(s.End()).Line - fset.Position(s.Pos()).Line + 1
						record.Deleted = append(record.Deleted, fmt.Sprintf("%s:%d", name, fset.Position(s.Pos()).Line))
						n++
					}
				}
			}
		}
	}
	c.apply()
	return n
}

// fix removes unused imports until none is left, and returns the other errors.
func fix(tests bool) []problem {
	for range 6 {
		c, n := cuts{}, 0
		var rest []problem
		for _, cfg := range used() {
			pkgs, fset := load(cfg, tests)
			list := problems(cfg, pkgs)
			n += imports(list, pkgs, fset, c)
			for _, p := range list {
				if !strings.Contains(p.Msg, "imported and not used") && !(strings.Contains(p.Msg, "imported as") && strings.Contains(p.Msg, "not used")) {
					rest = append(rest, p)
				}
			}
			pkgs = nil
			debug.FreeOSMemory()
		}
		if n == 0 {
			return rest
		}
		c.apply()
		say("removed %d imports", n)
	}
	return []problem{{Msg: "imports do not settle"}}
}

func write() {
	if *out == "" {
		return
	}
	text, err := json.MarshalIndent(record, "", " ")
	die(err)
	die(os.WriteFile(*out, text, 0o644))
}

func show(list []problem, most int) {
	for i, p := range list {
		if i == most {
			say("... %d more", len(list)-most)
			return
		}
		fmt.Printf("PROBLEM %s %s:%s %s\n", p.Config, p.File, p.Pos, strings.ReplaceAll(p.Msg, "\n", " | "))
	}
}

func git(args ...string) {
	run := exec.Command("git", args...)
	run.Dir, run.Stdout, run.Stderr = *dir, os.Stdout, os.Stderr
	die(run.Run())
}

// prune deletes dead functions and unused objects that main did not have, until nothing more goes.
func prune() {
	old, keep := readKeys(*baseline), readKeys(*keepFile)
	if len(old) == 0 {
		die(fmt.Errorf("the baseline of main is empty"))
	}
	if left := fix(false); len(left) > 0 {
		record.Problems = left
		show(left, 400)
		write()
		say("STOP %d errors in the code of the cut", len(left))
		os.Exit(1)
	}
	for round := 1; round <= *rounds; round++ {
		gone := map[string]bool{}
		for key := range dead() {
			if !old["func "+key] && !keep[key] {
				gone[key] = true
			}
		}
		git("add", "-A")
		n := deleteFuncs(gone, false)
		for range 6 { // a method that an interface asks for comes back
			again := false
			for _, p := range fix(false) {
				m := missing.FindStringSubmatch(p.Msg)
				if m == nil {
					continue
				}
				for key := range gone {
					if strings.HasSuffix(key, "."+m[1]) && !keep[key] && strings.Contains(p.Msg, typeOf(key)) {
						keep[key], again = true, true
						record.Restored = append(record.Restored, key)
						delete(gone, key)
					}
				}
			}
			if !again {
				break
			}
			git("checkout", "--", ".")
			n = deleteFuncs(gone, false)
		}
		if left := fix(false); len(left) > 0 {
			record.Problems = left
			show(left, 200)
			write()
			say("STOP %d errors after round %d", len(left), round)
			os.Exit(1)
		}
		objects, _ := unused(false)
		for k := range objects {
			if old["object "+stable(k)] || keep[stable(k)] {
				delete(objects, k)
			}
		}
		m := deleteObjects(objects, false)
		left := fix(false)
		show(left, 100)
		say("round %d: %d functions, %d objects, %d errors", round, n, m, len(left))
		if len(left) > 0 {
			record.Problems = left
			write()
			os.Exit(1)
		}
		if n+m == 0 {
			break
		}
	}
	write()
}

func typeOf(key string) string {
	parts := strings.Split(key, ".")
	return parts[len(parts)-2]
}

// tests deletes each declaration of a test file that no longer compiles, and then each helper without a use.
func tests() {
	old := readKeys(*baseline)
	for round := 1; round <= *rounds; round++ {
		c, n, outside := cuts{}, 0, []problem(nil)
		done := map[string]bool{}
		for _, cfg := range used() {
			pkgs, fset := load(cfg, true)
			list := problems(cfg, pkgs)
			n += imports(list, pkgs, fset, c)
			lines := map[string][]int{}
			for _, p := range list {
				if strings.Contains(p.Msg, "imported and not used") || strings.Contains(p.Msg, "imported as") {
					continue
				}
				if p.Pos == "" || !strings.HasSuffix(p.File, "_test.go") && !strings.HasSuffix(filepath.Dir(p.File), "test") {
					outside = append(outside, p)
					continue
				}
				var line int
				_, _ = fmt.Sscanf(p.Pos, "%d", &line)
				lines[p.File] = append(lines[p.File], line)
			}
			for _, p := range pkgs {
				for _, f := range p.Syntax {
					name := rel(fset.File(f.Pos()).Name())
					wrong := lines[name]
					if len(wrong) == 0 {
						continue
					}
					for _, d := range f.Decls {
						from, to := fset.Position(d.Pos()).Line, fset.Position(d.End()).Line
						if !slices.ContainsFunc(wrong, func(l int) bool { return l >= from && l <= to }) {
							continue
						}
						place := fmt.Sprintf("%s:%d", name, from)
						if g, ok := d.(*ast.GenDecl); ok {
							if g.Tok == token.IMPORT {
								for _, s := range g.Specs {
									line := fset.Position(s.Pos()).Line
									at := fmt.Sprintf("%s:%d", name, line)
									if slices.Contains(wrong, line) && !done[at] {
										done[at] = true
										file, e := whole(fset, nil, s)
										c[file] = append(c[file], e)
										n++
									}
								}
								continue
							}
							if g.Lparen.IsValid() {
								for _, s := range g.Specs {
									a, b := fset.Position(s.Pos()).Line, fset.Position(s.End()).Line
									at := fmt.Sprintf("%s:%d", name, a)
									if slices.ContainsFunc(wrong, func(l int) bool { return l >= a && l <= b }) && !done[at] {
										done[at] = true
										file, e := whole(fset, nil, s)
										c[file] = append(c[file], e)
										n++
									}
								}
								continue
							}
						}
						if done[place] {
							continue
						}
						done[place] = true
						doc := (*ast.CommentGroup)(nil)
						what := place
						switch d := d.(type) {
						case *ast.FuncDecl:
							doc, what = d.Doc, funcKey(name, d)+" "+filepath.Base(name)
							if strings.HasPrefix(d.Name.Name, "Test") && d.Recv == nil {
								record.Tests = append(record.Tests, what)
							}
						case *ast.GenDecl:
							doc = d.Doc
						}
						record.Deleted = append(record.Deleted, what)
						record.Lines[name] += to - from + 1
						file, e := whole(fset, doc, d)
						c[file] = append(c[file], e)
						n++
					}
				}
			}
			pkgs = nil
			debug.FreeOSMemory()
		}
		c.apply()
		say("tests round %d: %d cut, %d tests gone so far, %d errors outside of tests", round, n, len(record.Tests), len(outside))
		show(outside, 40)
		if n > 0 {
			write()
			continue
		}
		objects, _ := unused(true)
		for k := range objects {
			if old["testobject "+stable(k)] || !strings.Contains(k, "_test.go:") {
				delete(objects, k)
			}
		}
		helpers := unusedHelpers(old)
		m := deleteObjects(objects, true) + deleteFuncs(helpers, true)
		say("tests round %d: %d helpers without a use", round, m)
		write()
		if m == 0 {
			return
		}
	}
}

var isTest = regexp.MustCompile(`^(Test|Benchmark|Fuzz|Example)`)

// unusedHelpers is each plain function of a test file that nothing names.
func unusedHelpers(old map[string]bool) map[string]bool {
	named, defined := map[string]bool{}, map[string]string{}
	for _, c := range used() {
		pkgs, fset := load(c, true)
		for _, p := range pkgs {
			for _, o := range p.TypesInfo.Uses {
				if f, ok := o.(*types.Func); ok && fset.File(f.Pos()) != nil {
					named[fmt.Sprintf("%s:%d", rel(fset.File(f.Pos()).Name()), fset.Position(f.Pos()).Line)] = true
				}
			}
			for _, f := range p.Syntax {
				name := rel(fset.File(f.Pos()).Name())
				if !strings.HasSuffix(name, "_test.go") {
					continue
				}
				for _, d := range f.Decls {
					if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && !isTest.MatchString(fn.Name.Name) && fn.Name.Name != "init" {
						defined[fmt.Sprintf("%s:%d", name, fset.Position(fn.Name.Pos()).Line)] = funcKey(name, fn)
					}
				}
			}
		}
	}
	result := map[string]bool{}
	for place, key := range defined {
		if !named[place] && !old["helper "+key] {
			result[key] = true
		}
	}
	return result
}

func main() {
	flag.Parse()
	switch *mode {
	case "check":
		list := fixless()
		record.Problems = list
		show(list, 3000)
		write()
		say("CHECKED %d errors", len(list))
	case "baseline":
		var keys []string
		for k := range dead() {
			keys = append(keys, "func "+k)
		}
		objects, unread := unused(false)
		for k := range objects {
			keys = append(keys, "object "+stable(k))
		}
		for _, k := range unread {
			keys = append(keys, "unread "+stable(k))
		}
		objects, _ = unused(true)
		for k := range objects {
			keys = append(keys, "testobject "+stable(k))
		}
		for k := range unusedHelpers(nil) {
			keys = append(keys, "helper "+k)
		}
		sort.Strings(keys)
		die(os.WriteFile(*out, []byte(strings.Join(slices.Compact(keys), "\n")+"\n"), 0o644))
		say("BASELINE %d keys", len(keys))
	case "prune":
		prune()
		say("PRUNED %d deleted", len(record.Deleted))
	case "tests":
		tests()
		say("TESTS %d deleted, %d tests", len(record.Deleted), len(record.Tests))
	}
}

func fixless() []problem {
	var list []problem
	for _, c := range used() {
		pkgs, _ := load(c, false)
		list = append(list, problems(c, pkgs)...)
	}
	return list
}
