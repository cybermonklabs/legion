package main

import (
	"encoding/csv"
	"errors"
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

type claim struct {
	File             string
	Line             int
	Kind, Test, Text string
}

var hunk = regexp.MustCompile(`^@@ -\d+(?:,\d+)? \+(\d+)(?:,\d+)? @@`)

func addedLines(diff string) (map[int]bool, error) {
	lines := map[int]bool{}
	n := 0
	for _, s := range strings.Split(diff, "\n") {
		if strings.HasPrefix(s, "@@") {
			m := hunk.FindStringSubmatch(s)
			if m == nil {
				return nil, fmt.Errorf("invalid hunk %q", s)
			}
			n, _ = strconv.Atoi(m[1])
			continue
		}
		if n == 0 || s == "" || strings.HasPrefix(s, "\\") {
			continue
		}
		switch s[0] {
		case '+':
			lines[n] = true
			n++
		case ' ':
			n++
		case '-':
		default:
		}
	}
	return lines, nil
}
func intersects(fs *token.FileSet, n ast.Node, changed map[int]bool) bool {
	for l := fs.Position(n.Pos()).Line; l <= fs.Position(n.End()).Line; l++ {
		if changed[l] {
			return true
		}
	}
	return false
}
func claims(path string, src []byte, changed map[int]bool) ([]claim, error) {
	fs := token.NewFileSet()
	f, err := parser.ParseFile(fs, path, src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	var out []claim
	owner := func(pos token.Pos) string {
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			start := fn.Pos()
			if fn.Doc != nil {
				start = fn.Doc.Pos()
			}
			if start <= pos && pos <= fn.End() {
				return fn.Name.Name
			}
		}
		return "TBD"
	}
	for _, g := range f.Comments {
		if !intersects(fs, g, changed) {
			continue
		}
		text := strings.TrimSpace(g.Text())
		if text == "" || strings.HasPrefix(text, "go:") {
			continue
		}
		// Listing all changed comments avoids treating English heuristics as proof of coverage.
		out = append(out, claim{path, fs.Position(g.Pos()).Line, "comment", owner(g.Pos()), text})
	}
	ast.Inspect(f, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok || !intersects(fs, c, changed) {
			return true
		}
		s, ok := c.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		switch s.Sel.Name {
		case "Error", "Errorf", "Fatal", "Fatalf", "FailNow":
		default:
			return true
		}
		for _, arg := range c.Args {
			lit, ok := arg.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				continue
			}
			text, e := strconv.Unquote(lit.Value)
			if e != nil {
				return true
			}
			out = append(out, claim{path, fs.Position(c.Pos()).Line, "failure", owner(c.Pos()), text})
			break
		}
		return true
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Line < out[j].Line })
	return out, nil
}
func caughtPlants(path, head string) (map[string][]string, error) {
	out := map[string][]string{}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r := csv.NewReader(f)
	r.Comma = '\t'
	rows, err := r.ReadAll()
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("empty mutation list")
	}
	cols := map[string]int{}
	for i, s := range rows[0] {
		cols[s] = i
	}
	for _, s := range []string{"id", "head", "test", "outcome"} {
		if _, ok := cols[s]; !ok {
			return nil, fmt.Errorf("mutation list lacks %s", s)
		}
	}
	for _, row := range rows[1:] {
		if row[cols["head"]] == head && strings.HasPrefix(row[cols["outcome"]], "caught") {
			out[row[cols["test"]]] = append(out[row[cols["test"]]], row[cols["id"]])
		}
	}
	return out, nil
}
func run(w io.Writer, repoDir, head, base, mutations string) error {
	r, err := gitobj.Open(repoDir)
	if err != nil {
		return err
	}
	defer r.Close()
	full, err := r.Git("rev-parse", head+"^{commit}")
	if err != nil {
		return err
	}
	head = strings.TrimSpace(full)
	names, err := r.Git("diff", "--name-only", "--diff-filter=ACMR", base, head, "--", "*_test.go")
	if err != nil {
		return err
	}
	plants, err := caughtPlants(mutations, head)
	if err != nil {
		return err
	}
	cw := csv.NewWriter(w)
	cw.Comma = '\t'
	cw.Write([]string{"head", "file", "line", "kind", "test", "claim", "caught_plants"})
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
		found, err := claims(path, src, changed)
		if err != nil {
			return err
		}
		for _, c := range found {
			ids := strings.Join(plants[c.Test], ",")
			if ids == "" {
				ids = "none"
			}
			cw.Write([]string{head, c.File, strconv.Itoa(c.Line), c.Kind, c.Test, strings.Join(strings.Fields(c.Text), " "), ids})
		}
	}
	cw.Flush()
	return cw.Error()
}
func main() {
	repo := flag.String("repo", "", "git repository")
	head := flag.String("head", "", "commit to inspect")
	base := flag.String("base", "", "merge base")
	mut := flag.String("mutations", "../data/mutations.tsv", "mutation result table")
	flag.Parse()
	if *repo == "" || *head == "" || *base == "" {
		fmt.Fprintln(os.Stderr, "-repo, -head and -base are required")
		os.Exit(2)
	}
	if err := run(os.Stdout, *repo, *head, *base, *mut); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
