package main

import (
	"crypto/sha256"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"i8446controls/tools/internal/gitobj"
)

var columns = []string{"id", "kind", "head", "file", "line", "file_sha256", "mutant_sha256", "test", "failure_text", "test_file", "test_file_sha256", "outcome", "change"}

type row [13]string

func hash(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }
func readRows(path string) ([]row, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r := csv.NewReader(f)
	r.Comma = '\t'
	records, err := r.ReadAll()
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, fmt.Errorf("empty mutation table")
	}
	if strings.Join(records[0], "\t") != strings.Join(columns, "\t") {
		return nil, fmt.Errorf("unexpected mutation table header")
	}
	var rows []row
	for _, record := range records[1:] {
		if len(record) != len(columns) {
			return nil, fmt.Errorf("invalid mutation row")
		}
		var x row
		copy(x[:], record)
		rows = append(rows, x)
	}
	return rows, nil
}
func writeRows(path string, rows []row) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	w := csv.NewWriter(f)
	w.Comma = '\t'
	w.Write(columns)
	for _, r := range rows {
		w.Write(r[:])
	}
	w.Flush()
	err = w.Error()
	if e := f.Close(); err == nil {
		err = e
	}
	return err
}
func writeOverlay(path, tree, file, replacement string) error {
	b, err := json.MarshalIndent(struct{ Replace map[string]string }{map[string]string{filepath.Join(tree, filepath.FromSlash(file)): replacement}}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0644)
}
func load(r *gitobj.Repo, head string) (*program, error) {
	names, err := r.Git("ls-tree", "-r", "--name-only", head, "--", "packages/envoy/internal/bus")
	if err != nil {
		return nil, err
	}
	src := map[string][]byte{}
	for _, path := range strings.Fields(names) {
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			continue
		}
		body, err := r.File(head, path)
		if err != nil {
			return nil, err
		}
		src[path] = body
	}
	return parseSources(src)
}
func generateRows(r *gitobj.Repo, p *program, head, out, tree string) ([]row, []mutation, error) {
	ms, err := generate(p)
	if err != nil {
		return nil, nil, err
	}
	old, err := readRows(filepath.Join(out, "data", "mutations.tsv"))
	if err != nil {
		return nil, nil, err
	}
	byID := map[string]row{}
	for _, x := range old {
		byID[x[0]] = x
	}
	var rows []row
	for _, m := range ms {
		original, err := r.File(head, m.File)
		if err != nil {
			return nil, nil, err
		}
		x := row{m.ID, m.Kind, head, m.File, strconv.Itoa(m.Line), hash(original), hash(m.Body), "TBD", "TBD", "TBD", "TBD", "notrun", m.Change}
		if prev, ok := byID[m.ID]; ok {
			for _, i := range []int{7, 8, 9} {
				x[i] = prev[i]
			}
		}
		if x[9] != "TBD" {
			b, err := r.File(head, x[9])
			if err != nil {
				return nil, nil, err
			}
			x[10] = hash(b)
		}
		if prev, ok := byID[m.ID]; ok && prev[2] == head && prev[6] == x[6] && prev[10] == x[10] {
			x[11] = prev[11]
		}
		if m.Kind == "blocked" {
			x[6] = "-"
			x[11] = "blocked"
			rows = append(rows, x)
			continue
		}
		dir := filepath.Join(out, "mutations", m.ID)
		if err := os.MkdirAll(dir, 0755); err != nil {
			return nil, nil, err
		}
		replacement := filepath.Join(dir, filepath.Base(m.File))
		if err := os.WriteFile(replacement, m.Body, 0644); err != nil {
			return nil, nil, err
		}
		if err := writeOverlay(filepath.Join(dir, "overlay.json"), tree, m.File, replacement); err != nil {
			return nil, nil, err
		}
		recipe, err := json.MarshalIndent(m.Patches, "", "  ")
		if err != nil {
			return nil, nil, err
		}
		if err := os.WriteFile(filepath.Join(dir, "edits.json"), append(recipe, '\n'), 0644); err != nil {
			return nil, nil, err
		}
		rows = append(rows, x)
	}
	if err := writeRows(filepath.Join(out, "data", "mutations.tsv"), rows); err != nil {
		return nil, nil, err
	}
	return rows, ms, nil
}
func command() error {
	repo := flag.String("repo", "", "git object repository")
	head := flag.String("head", "", "tested commit")
	out := flag.String("out", "", "controls tree")
	tree := flag.String("tree", "", "read-only checkout at head; defaults to repo")
	id := flag.String("run", "", "mutation id to compile and run")
	tests := flag.String("tests", "named", "named, window-request, or an exact test name")
	lock := flag.String("lock", "", "shared compile and test lock")
	flag.Parse()
	if *repo == "" || *head == "" || *out == "" {
		return fmt.Errorf("-repo, -head and -out are required")
	}
	if *tree == "" {
		*tree = *repo
	}
	var err error
	*out, err = filepath.Abs(*out)
	if err != nil {
		return err
	}
	*tree, err = filepath.Abs(*tree)
	if err != nil {
		return err
	}
	r, err := gitobj.Open(*repo)
	if err != nil {
		return err
	}
	defer r.Close()
	full, err := r.Git("rev-parse", *head+"^{commit}")
	if err != nil {
		return err
	}
	*head = strings.TrimSpace(full)
	p, err := load(r, *head)
	if err != nil {
		return err
	}
	if *id != "" {
		if *lock == "" {
			return fmt.Errorf("-run requires -lock")
		}
		return runMutation(r, p, *head, *out, *tree, *id, *tests, *lock)
	}
	rows, _, err := generateRows(r, p, *head, *out, *tree)
	if err != nil {
		return err
	}
	kinds := map[string]int{}
	for _, x := range rows {
		kinds[x[1]]++
	}
	for _, kind := range []string{"move-before", "move-after", "drop-header", "swap-deadline", "blocked"} {
		fmt.Printf("%s\t%d\n", kind, kinds[kind])
	}
	fmt.Printf("total\t%d\n", len(rows))
	return nil
}
func main() {
	if err := command(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
