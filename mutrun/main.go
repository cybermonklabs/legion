// mutrun compares what the tests before a deletion catch with what today's tests catch.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type run struct {
	Pkg  string `json:"pkg"`
	Run  string `json:"run"`
	Skip string `json:"skip"`
	Args string `json:"args"`
}
type custom struct {
	Func string `json:"func"`
	Old  string `json:"old"`
	New  string `json:"new"`
}
type config struct {
	Name    string              `json:"name"`
	Files   []string            `json:"files"`
	Head    map[string][]string `json:"head"`
	Cover   []string            `json:"cover"`
	Old     []run               `json:"old"`
	New     []run               `json:"new"`
	Extra   []custom            `json:"extra"`
	Only    []string            `json:"only"`
	All     bool                `json:"all"`
	Self    bool                `json:"self"`
	OnBase  bool                `json:"on_base"`
	Quick   []run               `json:"quick"`
	Keys    []string            `json:"keys"`
	Shard   int                 `json:"shard"`
	Shards  int                 `json:"shards"`
	MaxKB   int                 `json:"max_kb"`
	Workers int                 `json:"workers"`
	Timeout string              `json:"timeout"`
}
type mut struct {
	Decl, Kind, Node, Stmt string
	Start, End             int
	Repl                   string
	Line                   int
	file                   string
	src                    []byte
}
type decl struct {
	text string
	muts []mut
	file string
	src  []byte
	at   int
	end  int
}

func render(fset *token.FileSet, n any) string {
	var b bytes.Buffer
	_ = printer.Fprint(&b, fset, n)
	return strings.Join(strings.Fields(b.String()), " ")
}

func load(root string, files []string) map[string]*decl {
	out := map[string]*decl{}
	for _, name := range files {
		path := filepath.Join(root, name)
		src, err := os.ReadFile(path)
		if err != nil {
			fmt.Println("no file", path)
			continue
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, src, 0)
		if err != nil {
			panic(err)
		}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Body == nil {
					continue
				}
				key := d.Name.Name
				if d.Recv != nil {
					key = render(fset, d.Recv.List[0].Type) + "." + key
				}
				out[key] = &decl{text: render(fset, d), muts: gen(fset, src, d.Body, key, path), file: path, src: src, at: fset.Position(d.Pos()).Offset, end: fset.Position(d.End()).Offset}
			case *ast.GenDecl:
				if d.Tok != token.VAR && d.Tok != token.CONST {
					continue
				}
				for _, s := range d.Specs {
					v := s.(*ast.ValueSpec)
					for _, value := range v.Values {
						key := v.Names[0].Name
						if key == "_" {
							continue
						}
						out[key] = &decl{text: render(fset, v), muts: gen(fset, src, value, key, path), file: path, src: src, at: fset.Position(v.Pos()).Offset, end: fset.Position(v.End()).Offset}
					}
				}
			}
		}
	}
	return out
}

func gen(fset *token.FileSet, src []byte, root ast.Node, key, path string) []mut {
	var ms []mut
	off := func(p token.Pos) int { return fset.Position(p).Offset }
	text := func(n ast.Node) string { return string(src[off(n.Pos()):off(n.End())]) }
	stmt := ""
	add := func(kind string, n ast.Node, start, end int, repl string) {
		ms = append(ms, mut{Decl: key, Kind: kind, Node: text(n), Stmt: stmt, Start: start, End: end, Repl: repl, Line: fset.Position(n.Pos()).Line, file: path, src: src})
	}
	whole := func(kind string, n ast.Node, repl string) { add(kind, n, off(n.Pos()), off(n.End()), repl) }
	ast.Inspect(root, func(n ast.Node) bool {
		switch n := n.(type) {
		case ast.Stmt:
			if _, block := n.(*ast.BlockStmt); !block {
				t := text(n)
				if len(t) > 400 {
					t = t[:400]
				}
				stmt = t
			}
		}
		switch n := n.(type) {
		case *ast.IfStmt:
			c := text(n.Cond)
			whole("if true", n.Cond, "true || ("+c+")")
			whole("if false", n.Cond, "false && ("+c+")")
		case *ast.BinaryExpr:
			x, y := text(n.X), text(n.Y)
			o := off(n.OpPos)
			swap := func(ops ...string) {
				for _, op := range ops {
					add(n.Op.String()+" to "+op, n, o, o+len(n.Op.String()), op)
				}
			}
			switch n.Op {
			case token.LAND:
				whole("left holds", n.X, "(true || ("+x+"))")
				whole("right holds", n.Y, "(true || ("+y+"))")
				swap("||")
			case token.LOR:
				whole("left dropped", n.X, "(false && ("+x+"))")
				whole("right dropped", n.Y, "(false && ("+y+"))")
				swap("&&")
			case token.EQL:
				swap("!=")
			case token.NEQ:
				swap("==")
			case token.LSS:
				swap("<=", ">=")
			case token.LEQ:
				swap("<", ">")
			case token.GTR:
				swap(">=", "<=")
			case token.GEQ:
				swap(">", "<")
			case token.ADD:
				swap("-")
			case token.SUB:
				swap("+")
			}
		case *ast.UnaryExpr:
			if n.Op == token.NOT {
				whole("not removed", n, "("+text(n.X)+")")
			}
		case *ast.BasicLit:
			switch n.Kind {
			case token.INT:
				if v, err := strconv.Atoi(n.Value); err == nil {
					whole("number up", n, strconv.Itoa(v+1))
					if v > 0 {
						whole("number down", n, strconv.Itoa(v-1))
					}
				}
			case token.STRING:
				whole("text changed", n, `"mutrun\x01"`)
			case token.CHAR:
				whole("char changed", n, `'\x01'`)
			}
		case *ast.Ident:
			if n.Name == "true" {
				whole("true to false", n, "false")
			} else if n.Name == "false" {
				whole("false to true", n, "true")
			}
		case *ast.ExprStmt, *ast.IncDecStmt, *ast.BranchStmt, *ast.DeferStmt:
			whole("statement dropped", n, "if false { "+text(n)+" }")
		case *ast.AssignStmt:
			if n.Tok != token.DEFINE {
				whole("statement dropped", n, "if false { "+text(n)+" }")
			}
		case *ast.ReturnStmt:
			if len(n.Results) == 1 {
				if t := text(n.Results[0]); t != "nil" && t != "true" && t != "false" && t != `""` {
					whole("returns nil", n, "return nil")
					whole("returns empty", n, `return ""`)
				}
			}
		case *ast.CallExpr:
			name := text(n.Fun)
			if name != "append" && name != "len" && name != "make" && name != "panic" {
				for i, a := range n.Args {
					if i < 2 {
						whole("call to its argument "+strconv.Itoa(i), n, "("+text(a)+")")
					}
				}
			}
		case *ast.SliceExpr:
			whole("slice to whole", n, text(n.X))
		case *ast.RangeStmt:
			b := off(n.Body.Lbrace) + 1
			x := text(n.X)
			whole("loop: last left out", n.X, "("+x+")[:max(len("+x+")-1, 0)]")
			whole("loop: first left out", n.X, "("+x+")[min(1, len("+x+")):]")
			whole("loop: first alone", n.X, "("+x+")[:min(1, len("+x+"))]")
			add("loop: no turn", n, b, b, " if true { break }; ")
		case *ast.ForStmt:
			b := off(n.Body.Lbrace) + 1
			add("loop: no turn", n, b, b, " if true { break }; ")
		}
		return true
	})
	return ms
}

type block struct{ l1, c1, l2, c2 int }

var profileLine = regexp.MustCompile(`^(\S+):(\d+)\.(\d+),(\d+)\.(\d+) \d+ (\d+)$`)

func coverage(path, module string) map[string][]block {
	out := map[string][]block{}
	data, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(data), "\n") {
		m := profileLine.FindStringSubmatch(line)
		if m == nil || m[6] == "0" {
			continue
		}
		n := func(i int) int { v, _ := strconv.Atoi(m[i]); return v }
		file := strings.TrimPrefix(m[1], module+"/")
		out[file] = append(out[file], block{n(2), n(3), n(4), n(5)})
	}
	return out
}

func covered(bs []block, src []byte, offset int) bool {
	line := bytes.Count(src[:offset], []byte("\n")) + 1
	col := offset - bytes.LastIndexByte(src[:offset], '\n')
	for _, b := range bs {
		if (line > b.l1 || line == b.l1 && col >= b.c1) && (line < b.l2 || line == b.l2 && col <= b.c2) {
			return true
		}
	}
	return false
}

var timeout = "120s"

// limited is the program that runs each test under a cap on its memory, or none.
var limited string

func test(root string, r run, overlay string, extra ...string) (string, string) {
	args := []string{"test", "-vet=off", "-count=1", "-timeout", timeout}
	if overlay != "" {
		args = append(args, "-overlay", overlay)
	}
	if limited != "" {
		args = append(args, "-exec", limited)
	}
	args = append(args, extra...)
	if r.Run != "" {
		args = append(args, "-run", r.Run)
	}
	if r.Skip != "" {
		args = append(args, "-skip", r.Skip)
	}
	args = append(args, strings.Fields(r.Args)...)
	args = append(args, r.Pkg)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	c := exec.CommandContext(ctx, "go", args...)
	c.Dir = filepath.Join(root, "packages/envoy")
	out, err := c.CombinedOutput()
	s := string(out)
	switch {
	case err == nil:
		return "passes", s
	case strings.Contains(s, "[build failed]") || strings.Contains(s, "[setup failed]"):
		return "no build", s
	default:
		return "fails", s
	}
}

func apply(m mut, dir string) string {
	next := string(m.src[:m.Start]) + m.Repl + string(m.src[m.End:])
	f := filepath.Join(dir, "x.go")
	if err := os.WriteFile(f, []byte(next), 0o600); err != nil {
		panic(err)
	}
	b, _ := json.Marshal(map[string]map[string]string{"Replace": {m.file: f}})
	o := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(o, b, 0o600); err != nil {
		panic(err)
	}
	return o
}

func counterpart(b *decl, i int, h *decl) (mut, bool) {
	if h.text == b.text && len(h.muts) == len(b.muts) {
		return h.muts[i], true
	}
	m := b.muts[i]
	same := func(a mut) bool { return a.Kind == m.Kind && a.Node == m.Node && a.Repl == m.Repl && a.Stmt == m.Stmt }
	nth := 0
	for _, a := range b.muts[:i] {
		if same(a) {
			nth++
		}
	}
	for _, a := range h.muts {
		if same(a) {
			if nth == 0 {
				return a, true
			}
			nth--
		}
	}
	return mut{}, false
}

type result struct {
	Mut           mut
	Old, New      string
	Head          string
	FailedOldTest []string
	FailedNewTest []string
}

var failLine = regexp.MustCompile(`(?m)^\s*--- FAIL: (\S+)`)

func main() {
	base, head, cfgPath, outPath := os.Args[1], os.Args[2], os.Args[3], os.Args[4]
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		panic(err)
	}
	var cfgs []config
	if err := json.Unmarshal(data, &cfgs); err != nil {
		panic(err)
	}
	all := map[string][]result{}
	for _, cfg := range cfgs {
		all[cfg.Name] = one(base, head, cfg)
		b, _ := json.MarshalIndent(all, "", " ")
		_ = os.WriteFile(outPath, b, 0o644)
	}
}

func one(base, head string, cfg config) []result {
	fmt.Printf("\n===== %s\n", cfg.Name)
	if cfg.Timeout != "" {
		timeout = cfg.Timeout
	}
	switch {
	case cfg.OnBase:
		head = base
	case cfg.Self:
		base = head
	}
	limited = ""
	if cfg.MaxKB > 0 {
		limited = filepath.Join(os.TempDir(), "limited-"+cfg.Name)
		if err := os.WriteFile(limited, []byte(fmt.Sprintf("#!/bin/sh\nulimit -v %d || exit 97\nexec \"$@\"\n", cfg.MaxKB)), 0o755); err != nil {
			panic(err)
		}
	}
	envoy := func(root string, fs []string) (out []string) {
		for _, f := range fs {
			out = append(out, filepath.Join("packages/envoy", f))
		}
		return out
	}
	cov := map[string][]block{}
	for i, r := range cfg.Old {
		p := filepath.Join(os.TempDir(), cfg.Name+strconv.Itoa(i)+".cov")
		var cover []string
		if len(cfg.Cover) > 0 {
			cover = []string{"-coverprofile=" + p, "-coverpkg=" + strings.Join(cfg.Cover, ",")}
		}
		v, s := test(base, r, "", cover...)
		fmt.Printf("old tests, unbroken: %s %s %s\n", v, r.Pkg, r.Run)
		if v != "passes" {
			fmt.Println(tail(s, 1500))
		}
		for f, bs := range coverage(p, "github.com/sjawhar/envoy") {
			cov[f] = append(cov[f], bs...)
		}
	}
	for _, r := range cfg.New {
		v, s := test(head, r, "")
		fmt.Printf("today's tests, unbroken: %s %s %s\n", v, r.Pkg, r.Run)
		if v != "passes" {
			fmt.Println(tail(s, 1500))
		}
	}
	headFiles := []string{}
	for _, f := range cfg.Files {
		if hs, ok := cfg.Head[f]; ok {
			headFiles = append(headFiles, hs...)
		} else {
			headFiles = append(headFiles, f)
		}
	}
	bd, hd := load(base, envoy(base, cfg.Files)), load(head, envoy(head, headFiles))
	var names []string
	for k := range bd {
		names = append(names, k)
	}
	sort.Strings(names)
	type job struct {
		b, h mut
	}
	var jobs []job
	reached := map[string]int{}
	var gone, unmapped []string
	for _, k := range names {
		if len(cfg.Only) > 0 && !contains(cfg.Only, k) {
			continue
		}
		b := bd[k]
		rel, _ := filepath.Rel(filepath.Join(base, "packages/envoy"), b.file)
		h, ok := hd[k]
		isFunc := strings.HasPrefix(b.text, "func")
		n := 0
		for i, m := range b.muts {
			if isFunc && !cfg.All && !covered(cov[rel], m.src, m.Start) {
				continue
			}
			n++
			if !ok {
				continue
			}
			hm, found := counterpart(b, i, h)
			if !found {
				unmapped = append(unmapped, fmt.Sprintf("%s:%d %s: %s", k, m.Line, m.Kind, short(m.Node)))
				continue
			}
			if len(cfg.Keys) > 0 && !contains(cfg.Keys, fmt.Sprintf("%s|%d|%s|%s", m.Decl, m.Start, m.Kind, m.Repl)) {
				continue
			}
			jobs = append(jobs, job{m, hm})
		}
		if n > 0 && !ok {
			gone = append(gone, k)
		} else if n > 0 {
			reached[k] = n
		}
	}
	for _, x := range cfg.Extra {
		b, h := bd[x.Func], hd[x.Func]
		if b == nil || h == nil {
			fmt.Println("extra: no such function", x.Func)
			continue
		}
		mk := func(d *decl) (mut, bool) {
			i := strings.Index(string(d.src[d.at:d.end]), x.Old)
			if i < 0 {
				fmt.Println("extra: text not found", x.Func, x.Old)
				return mut{}, false
			}
			return mut{Decl: x.Func, Kind: "by hand", Node: x.Old, Start: d.at + i, End: d.at + i + len(x.Old), Repl: x.New, file: d.file, src: d.src}, true
		}
		bm, ok1 := mk(b)
		hm, ok2 := mk(h)
		if ok1 && ok2 {
			jobs = append(jobs, job{bm, hm})
		}
	}
	fmt.Printf("functions and values that stay and that the old tests ran: %d, breaks: %d\n", len(reached), len(jobs))
	fmt.Println("  ", reached)
	fmt.Println("ran, but no longer there:", strings.Join(gone, ", "))
	fmt.Println("in changed functions, with no counterpart today:", len(unmapped))
	for _, u := range unmapped {
		fmt.Println("   ", u)
	}
	if cfg.Shards > 1 {
		var mine []job
		for i, j := range jobs {
			if i%cfg.Shards == cfg.Shard {
				mine = append(mine, j)
			}
		}
		jobs = mine
		fmt.Printf("part %d of %d: %d breaks\n", cfg.Shard+1, cfg.Shards, len(jobs))
	}
	var done atomic.Int64
	results := make([]result, len(jobs))
	var wg sync.WaitGroup
	next := make(chan int)
	workers := cfg.Workers
	if workers == 0 {
		workers = 4
	}
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			dir, err := os.MkdirTemp("", "mut")
			if err != nil {
				panic(err)
			}
			for i := range next {
				j := jobs[i]
				res := result{Mut: j.b, Old: "passes", Head: fmt.Sprintf("%s:%d", j.h.file, j.h.Line)}
				if len(cfg.Quick) > 0 {
					o := apply(j.h, dir)
					for _, r := range cfg.Quick {
						if v, _ := test(head, r, o); v != "passes" {
							res.New = v
							break
						}
					}
					if res.New != "" {
						res.Old = "not run"
						results[i] = res
						progress(done.Add(1), len(jobs), res)
						continue
					}
				}
				o := apply(j.b, dir)
				for _, r := range cfg.Old {
					v, s := test(base, r, o)
					if v != "passes" {
						res.Old = v
						for _, f := range failLine.FindAllStringSubmatch(s, 6) {
							res.FailedOldTest = append(res.FailedOldTest, f[1])
						}
						break
					}
				}
				if res.Old == "fails" {
					o = apply(j.h, dir)
					res.New = "passes"
					for _, r := range cfg.New {
						if v, out := test(head, r, o); v != "passes" {
							res.New = v
							for _, f := range failLine.FindAllStringSubmatch(out, 6) {
								res.FailedNewTest = append(res.FailedNewTest, f[1])
							}
							if len(cfg.Keys) > 0 {
								fmt.Printf("HELD %s:%d [%s] by %s\n", res.Mut.Decl, res.Mut.Line, res.Mut.Kind, strings.Join(res.FailedNewTest, " "))
								if len(res.FailedNewTest) == 0 {
									fmt.Println(tail(out, 1500))
								}
							}
							break
						}
					}
				}
				results[i] = res
				progress(done.Add(1), len(jobs), res)
			}
		}()
	}
	for i := range jobs {
		next <- i
	}
	close(next)
	wg.Wait()
	count := map[string]int{}
	for _, r := range results {
		count["old "+r.Old+", new "+r.New]++
	}
	fmt.Println("counts:", count)
	for _, r := range results {
		if cfg.Self && r.Old == "passes" {
			fmt.Printf("MISSED %s:%d [%s] %s -> %s\n", r.Mut.Decl, r.Mut.Line, r.Mut.Kind, short(r.Mut.Node), short(r.Mut.Repl))
		}
		if cfg.Self && r.Old == "fails" {
			fmt.Printf("CAUGHT %s:%d [%s] %s -> %s   | by: %s\n", r.Mut.Decl, r.Mut.Line, r.Mut.Kind, short(r.Mut.Node), short(r.Mut.Repl), strings.Join(r.FailedOldTest, " "))
			continue
		}
		if r.Old == "fails" && r.New == "passes" {
			fmt.Printf("LOST %s:%d [%s] %s -> %s   | old tests: %s\n", r.Mut.Decl, r.Mut.Line, r.Mut.Kind, short(r.Mut.Node), short(r.Mut.Repl), strings.Join(r.FailedOldTest, " "))
		}
	}
	return results
}

func progress(n int64, all int, r result) {
	if r.Old == "fails" && r.New == "passes" {
		fmt.Printf("%s FOUND %s:%d [%s] %s -> %s   | old tests: %s\n", time.Now().UTC().Format("15:04:05"), r.Mut.Decl, r.Mut.Line, r.Mut.Kind, short(r.Mut.Node), short(r.Mut.Repl), strings.Join(r.FailedOldTest, " "))
	}
	if n%50 == 0 {
		fmt.Printf("%s done %d of %d\n", time.Now().UTC().Format("15:04:05"), n, all)
	}
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}
func short(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 110 {
		s = s[:110] + "..."
	}
	return s
}
func tail(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}
