package main

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"i8446controls/tools/internal/gitobj"
)

type result struct {
	test, outcome, detail string
	seconds               float64
}

func locked(lock, dir string, args ...string) ([]byte, time.Duration, error) {
	cmd := exec.Command("flock", append([]string{lock, "env", "GOGC=20", "GOMAXPROCS=2"}, args...)...)
	cmd.Dir = dir
	start := time.Now()
	out, err := cmd.CombinedOutput()
	return out, time.Since(start), err
}

// windowRequestTests are the Test functions that reach a window's three-argument Request, directly
// or through a helper of the test files; rooms.Request takes five arguments and is left out.
func windowRequestTests(r *gitobj.Repo, head string) (map[string]bool, error) {
	names, err := r.Git("ls-tree", "-r", "--name-only", head, "--", "packages/envoy/internal/bus")
	if err != nil {
		return nil, err
	}
	fs := token.NewFileSet()
	calls := map[string]map[string]bool{}
	reaches := map[string]bool{}
	for _, path := range strings.Fields(names) {
		if !strings.HasSuffix(path, "_test.go") {
			continue
		}
		body, err := r.File(head, path)
		if err != nil {
			return nil, err
		}
		f, err := parser.ParseFile(fs, path, body, 0)
		if err != nil {
			return nil, err
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			name := fn.Name.Name
			if calls[name] == nil {
				calls[name] = map[string]bool{}
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				c, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				callee := callName(c)
				calls[name][callee] = true
				if (callee == "Request" || callee == "request") && len(c.Args) == 3 {
					if _, selector := c.Fun.(*ast.SelectorExpr); selector {
						reaches[name] = true
					}
				}
				return true
			})
		}
	}
	for changed := true; changed; {
		changed = false
		for name, callees := range calls {
			if reaches[name] {
				continue
			}
			for callee := range callees {
				if reaches[callee] {
					reaches[name] = true
					changed = true
					break
				}
			}
		}
	}
	out := map[string]bool{}
	for name := range reaches {
		if strings.HasPrefix(name, "Test") {
			out[name] = true
		}
	}
	return out, nil
}

func classify(name, failure string, out []byte) (string, string) {
	text := string(out)
	switch {
	case strings.Contains(text, "WARNING: DATA RACE"):
		return "invalid", "race report"
	case strings.Contains(text, "panic: "):
		return "invalid", "panic"
	case strings.Contains(text, "--- FAIL: "+name):
		if failure != "TBD" {
			if i := strings.Index(failure, "%"); i >= 0 {
				failure = failure[:i]
			}
			if failure != "" && strings.Contains(text, failure) {
				return "caught", ""
			}
		}
		return "failed", firstLine(text, "_test.go:")
	case strings.Contains(text, "--- SKIP: "+name):
		return "skipped", firstLine(text, "_test.go:")
	case strings.Contains(text, "--- PASS: "+name):
		return "passed", ""
	}
	return "error", firstLine(text, "")
}

func firstLine(text, marker string) string {
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, marker) && strings.TrimSpace(line) != "" {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

func runMutation(r *gitobj.Repo, p *program, head, out, tree, id, selection, lock string) error {
	table := filepath.Join(out, "data", "mutations.tsv")
	rows, err := readRows(table)
	if err != nil {
		return err
	}
	at := -1
	for i, x := range rows {
		if x[0] == id {
			at = i
		}
	}
	if at < 0 {
		return fmt.Errorf("no mutation %s in %s", id, table)
	}
	x := rows[at]
	if x[2] != head {
		return fmt.Errorf("%s was generated at %s, not %s: generate the list again", id, x[2], head)
	}
	if x[1] == "blocked" {
		return fmt.Errorf("%s is blocked and has no overlay", id)
	}
	ms, err := generate(p)
	if err != nil {
		return err
	}
	var m *mutation
	for i := range ms {
		if ms[i].ID == id {
			m = &ms[i]
		}
	}
	if m == nil {
		return fmt.Errorf("%s is not generated at %s", id, head)
	}
	original, err := r.File(head, m.File)
	if err != nil {
		return err
	}
	replacement := filepath.Join(out, "mutations", id, filepath.Base(m.File))
	overlay, err := os.ReadFile(replacement)
	if err != nil {
		return err
	}
	if err := verify(original, overlay, m.Patches); err != nil {
		return fmt.Errorf("%s: %w", id, err)
	}
	if !bytes.Equal(overlay, m.Body) || hash(overlay) != x[6] || hash(original) != x[5] {
		return fmt.Errorf("%s: overlay or row is stale against %s", id, head)
	}
	checkedOut, err := os.ReadFile(filepath.Join(tree, filepath.FromSlash(m.File)))
	if err != nil {
		return err
	}
	if !bytes.Equal(checkedOut, original) {
		return fmt.Errorf("%s in %s differs from %s", m.File, tree, head)
	}
	if x[9] != "TBD" {
		testBody, err := os.ReadFile(filepath.Join(tree, filepath.FromSlash(x[9])))
		if err != nil {
			return err
		}
		if hash(testBody) != x[10] {
			return fmt.Errorf("%s in %s differs from the row's hash", x[9], tree)
		}
	}
	overlayJSON := filepath.Join(out, "mutations", id, "overlay.json")
	if err := writeOverlay(overlayJSON, tree, m.File, replacement); err != nil {
		return err
	}
	moduleDir := filepath.Join(tree, "packages", "envoy")
	packageDir := filepath.Join(moduleDir, "internal", "bus")
	binary := filepath.Join(os.TempDir(), "w4mut-"+id+".test")
	compiled, took, err := locked(lock, moduleDir, "go", "test", "-race", "-c", "-p=1", "-overlay="+overlayJSON, "-o", binary, "./internal/bus/")
	fmt.Printf("compile\t%.1fs\n", took.Seconds())
	if err != nil {
		x[11] = "invalid: build: " + firstLine(string(compiled), "")
		rows[at] = x
		if werr := writeRows(table, rows); werr != nil {
			return werr
		}
		return fmt.Errorf("%s does not build: %w", id, err)
	}
	listed, _, err := locked(lock, packageDir, binary, "-test.list", "^Test")
	if err != nil {
		return fmt.Errorf("list tests: %w: %s", err, listed)
	}
	var names []string
	switch selection {
	case "named":
		if x[7] == "TBD" {
			return fmt.Errorf("%s names no test", id)
		}
		names = []string{x[7]}
	case "window-request":
		wanted, err := windowRequestTests(r, head)
		if err != nil {
			return err
		}
		for _, name := range strings.Fields(string(listed)) {
			if wanted[name] {
				names = append(names, name)
			}
		}
	default:
		names = []string{selection}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return fmt.Errorf("no listed test matches %s", selection)
	}
	var results []result
	counts := map[string]int{}
	var caught, invalid []string
	for _, name := range names {
		output, took, _ := locked(lock, packageDir, binary, "-test.run", "^"+name+"$", "-test.count=1", "-test.v", "-test.parallel=2", "-test.timeout=3m")
		failure := "TBD"
		if name == x[7] {
			failure = x[8]
		}
		outcome, detail := classify(name, failure, output)
		log := filepath.Join(os.TempDir(), "w4mut-"+id+"-"+name+".log")
		if err := os.WriteFile(log, output, 0644); err != nil {
			return err
		}
		results = append(results, result{name, outcome, detail, took.Seconds()})
		counts[outcome]++
		if outcome == "caught" {
			caught = append(caught, name)
		}
		if outcome == "invalid" {
			invalid = append(invalid, name+" "+detail)
		}
		fmt.Printf("%s\t%s\t%.1fs\t%s\n", name, outcome, took.Seconds(), detail)
	}
	switch {
	case len(invalid) > 0:
		x[11] = "invalid: " + strings.Join(invalid, ", ")
	case len(caught) > 0:
		x[11] = "caught: " + strings.Join(caught, ",")
	case counts["failed"] == 0 && counts["error"] == 0:
		x[11] = fmt.Sprintf("survived: %d passed, %d skipped of %d %s tests", counts["passed"], counts["skipped"], len(names), selection)
	default:
		x[11] = fmt.Sprintf("failed-other: %d failed, %d errors, %d passed, %d skipped of %d %s tests", counts["failed"], counts["error"], counts["passed"], counts["skipped"], len(names), selection)
	}
	rows[at] = x
	if err := writeRows(table, rows); err != nil {
		return err
	}
	f, err := os.Create(filepath.Join(out, "mutations", id, "runs-"+slug(selection)+".tsv"))
	if err != nil {
		return err
	}
	w := csv.NewWriter(f)
	w.Comma = '\t'
	w.Write([]string{"head", "test", "outcome", "seconds", "detail"})
	for _, res := range results {
		w.Write([]string{head, res.test, res.outcome, fmt.Sprintf("%.1f", res.seconds), res.detail})
	}
	w.Flush()
	err = w.Error()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}
