package main

import (
	"encoding/csv"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"i8446controls/tools/internal/gitobj"
)

type wait struct {
	File       string
	Line       int
	Kind, Text string
}

var hunk = regexp.MustCompile(`^@@ -\d+(?:,\d+)? \+(\d+)(?:,\d+)? @@`)

func addedLines(diff string) (map[int]bool, error) {
	out := map[int]bool{}
	line := 0
	for _, s := range strings.Split(diff, "\n") {
		if strings.HasPrefix(s, "@@") {
			m := hunk.FindStringSubmatch(s)
			if m == nil {
				return nil, fmt.Errorf("invalid hunk %q", s)
			}
			line, _ = strconv.Atoi(m[1])
			continue
		}
		if line == 0 || s == "" || strings.HasPrefix(s, "\\") {
			continue
		}
		switch s[0] {
		case '+':
			out[line] = true
			line++
		case ' ':
			line++
		}
	}
	return out, nil
}
func clocks(path string, src []byte, changed map[int]bool) ([]wait, error) {
	fs := token.NewFileSet()
	f, err := parser.ParseFile(fs, path, src, 0)
	if err != nil {
		return nil, err
	}
	var out []wait
	seen := map[string]bool{}
	add := func(n ast.Node, kind string) {
		touched := false
		for i := fs.Position(n.Pos()).Line; i <= fs.Position(n.End()).Line; i++ {
			touched = touched || changed[i]
		}
		if !touched {
			return
		}
		line := fs.Position(n.Pos()).Line
		key := fmt.Sprintf("%d:%s", line, kind)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, wait{path, line, kind, strings.Join(strings.Fields(string(src[fs.Position(n.Pos()).Offset:fs.Position(n.End()).Offset])), " ")})
	}
	duration := func(n ast.Node) bool {
		found := false
		ast.Inspect(n, func(x ast.Node) bool {
			s, ok := x.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			id, ok := s.X.(*ast.Ident)
			if !ok || id.Name != "time" {
				return true
			}
			switch s.Sel.Name {
			case "Nanosecond", "Microsecond", "Millisecond", "Second", "Minute", "Hour":
				found = true
			}
			return true
		})
		return found
	}
	ast.Inspect(f, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		s, ok := c.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		id, _ := s.X.(*ast.Ident)
		if id != nil && id.Name == "time" {
			switch s.Sel.Name {
			case "Sleep", "After", "AfterFunc", "NewTimer", "NewTicker", "Tick":
				add(c, "time."+s.Sel.Name)
				return false
			}
		}
		if s.Sel.Name == "Flush" && len(c.Args) == 0 {
			add(c, "Flush")
			return true
		}
		if id != nil && id.Name == "testwait" {
			switch s.Sel.Name {
			case "Eventually", "Pause":
				add(c, "testwait."+s.Sel.Name)
				return false
			}
		}
		lower := strings.ToLower(s.Sel.Name)
		if strings.Contains(lower, "timeout") || strings.Contains(lower, "deadline") || strings.Contains(lower, "bound") || s.Sel.Name == "NextMsg" {
			for _, arg := range c.Args {
				if duration(arg) {
					add(arg, "fixed-timeout")
				}
			}
		}
		return true
	})
	ast.Inspect(f, func(n ast.Node) bool {
		kv, ok := n.(*ast.KeyValueExpr)
		if !ok {
			return true
		}
		id, ok := kv.Key.(*ast.Ident)
		if !ok {
			return true
		}
		name := strings.ToLower(id.Name)
		if (strings.Contains(name, "timeout") || strings.Contains(name, "bound") || strings.Contains(name, "deadline")) && duration(kv.Value) {
			add(kv.Value, "fixed-timeout")
		}
		return true
	})
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, s := range g.Specs {
			v, ok := s.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, id := range v.Names {
				if i >= len(v.Values) {
					continue
				}
				name := strings.ToLower(id.Name)
				if (strings.Contains(name, "timeout") || strings.Contains(name, "bound") || strings.Contains(name, "deadline")) && duration(v.Values[i]) {
					add(v.Values[i], "fixed-timeout")
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Line != out[j].Line {
			return out[i].Line < out[j].Line
		}
		return out[i].Kind < out[j].Kind
	})
	return out, nil
}
func run(w io.Writer, dir, head, base string) error {
	r, err := gitobj.Open(dir)
	if err != nil {
		return err
	}
	defer r.Close()
	full, err := r.Git("rev-parse", head+"^{commit}")
	if err != nil {
		return err
	}
	head = strings.TrimSpace(full)
	names, err := r.Git("diff", "--name-only", "--diff-filter=ACMR", base, head, "--", "*.go")
	if err != nil {
		return err
	}
	cw := csv.NewWriter(w)
	cw.Comma = '\t'
	cw.Write([]string{"head", "file", "line", "kind", "expression"})
	for _, path := range strings.Fields(names) {
		src, err := r.File(head, path)
		if err != nil {
			return err
		}
		diff, err := r.Git("diff", "--no-ext-diff", "--unified=0", base, head, "--", path)
		if err != nil {
			return err
		}
		changed, err := addedLines(diff)
		if err != nil {
			return err
		}
		found, err := clocks(path, src, changed)
		if err != nil {
			return err
		}
		for _, c := range found {
			cw.Write([]string{head, c.File, strconv.Itoa(c.Line), c.Kind, c.Text})
		}
	}
	cw.Flush()
	return cw.Error()
}
func main() {
	repo := flag.String("repo", "", "git repository")
	head := flag.String("head", "", "commit to inspect")
	base := flag.String("base", "", "merge base")
	flag.Parse()
	if *repo == "" || *head == "" || *base == "" {
		fmt.Fprintln(os.Stderr, "-repo, -head and -base are required")
		os.Exit(2)
	}
	if err := run(os.Stdout, *repo, *head, *base); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
