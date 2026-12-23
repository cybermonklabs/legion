package main

import (
	"flag"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"

	"i8446controls/tools/internal/gitobj"
)

func main() {
	repoDir := flag.String("repo", "", "repository to read")
	head := flag.String("head", "", "head commit or tree")
	base := flag.String("base", "", "merge base")
	flag.Parse()
	if *repoDir == "" || *head == "" || *base == "" || flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: w5edges -repo <dir> -head <sha> -base <merge base>")
		os.Exit(2)
	}
	if err := run(*repoDir, *head, *base); err != nil {
		fmt.Fprintln(os.Stderr, "w5edges:", err)
		os.Exit(1)
	}
}

func tree(r *gitobj.Repo, rev string) ([]string, error) {
	s, err := r.Git("ls-tree", "-r", "-z", "--name-only", rev)
	if err != nil {
		return nil, err
	}
	return strings.Split(strings.TrimSuffix(s, "\x00"), "\x00"), nil
}

func production(file string) bool {
	for _, part := range strings.Split(file, "/") {
		if part == "testdata" || part == "docs" || part == ".changes" {
			return false
		}
	}
	base := path.Base(file)
	return !strings.HasSuffix(file, "_test.go") && !strings.HasSuffix(file, ".md") && !strings.HasSuffix(file, ".mdx") && !strings.HasPrefix(base, "README") && !strings.HasPrefix(base, "CHANGELOG")
}

// readModules lists the Go modules of the tree at rev, as resolvableModules chooses them.
func readModules(r *gitobj.Repo, rev string, files []string) ([]module, error) {
	var declared []module
	for _, file := range files {
		if path.Base(file) != "go.mod" || strings.Contains(file, "/testdata/") {
			continue
		}
		body, err := r.File(rev, file)
		if err != nil {
			return nil, err
		}
		for _, line := range strings.Split(string(body), "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 2 && fields[0] == "module" {
				declared = append(declared, module{path.Dir(file), strings.Trim(fields[1], "\"")})
				break
			}
		}
	}
	return resolvableModules(declared, files)
}

// resolvableModules keeps the declared modules an import resolves into, longest path first. A
// go.mod whose directory holds no Go file (a served module's recorded go.mod and go.sum, say) is
// left out; two kept modules that declare one path are refused, since an import of that path would
// resolve into whichever came first.
func resolvableModules(declared []module, files []string) ([]module, error) {
	var modules []module
	seen := map[string]string{}
	for _, m := range declared {
		if !holdsGo(m.dir, files) {
			continue
		}
		if other, ok := seen[m.name]; ok {
			return nil, fmt.Errorf("module %s is declared by both %s/go.mod and %s/go.mod", m.name, other, m.dir)
		}
		seen[m.name] = m.dir
		modules = append(modules, m)
	}
	sort.Slice(modules, func(i, j int) bool { return len(modules[i].name) > len(modules[j].name) })
	return modules, nil
}

// holdsGo reports whether a Go file lies under dir.
func holdsGo(dir string, files []string) bool {
	prefix := dir + "/"
	if dir == "." {
		prefix = ""
	}
	for _, f := range files {
		if strings.HasPrefix(f, prefix) && strings.HasSuffix(f, ".go") {
			return true
		}
	}
	return false
}

func run(repoDir, head, base string) error {
	r, err := gitobj.Open(repoDir)
	if err != nil {
		return err
	}
	defer r.Close()
	hfiles, err := tree(r, head)
	if err != nil {
		return err
	}
	bfiles, err := tree(r, base)
	if err != nil {
		return err
	}
	hnotes, err := readNotes(r, head, hfiles)
	if err != nil {
		return err
	}
	bnotes, err := readNotes(r, base, bfiles)
	if err != nil {
		return err
	}
	modules, err := readModules(r, head, hfiles)
	if err != nil {
		return err
	}
	affected := map[string]map[string]bool{}
	mark := func(id, why string) {
		if id == "" {
			return
		}
		if affected[id] == nil {
			affected[id] = map[string]bool{}
		}
		affected[id][why] = true
	}
	diff, err := r.Git("diff", "--name-status", "-M", "-z", base, head)
	if err != nil {
		return err
	}
	parts := strings.Split(strings.TrimSuffix(diff, "\x00"), "\x00")
	for i := 0; i < len(parts) && parts[i] != ""; {
		status := parts[i]
		i++
		if i >= len(parts) {
			return fmt.Errorf("incomplete name-status diff")
		}
		old := parts[i]
		new := old
		i++
		if strings.HasPrefix(status, "R") || strings.HasPrefix(status, "C") {
			if i >= len(parts) {
				return fmt.Errorf("incomplete rename")
			}
			new = parts[i]
			i++
		}
		for _, file := range []string{old, new} {
			if path.Dir(file) == ".dispatch/architecture" && strings.HasSuffix(file, ".md") {
				mark(strings.TrimSuffix(path.Base(file), ".md"), "note changed")
			}
		}
		if status != "A" && production(old) {
			mark(owner(old, bnotes), "changed production at base: "+old)
		}
		if status != "D" && production(new) {
			mark(owner(new, hnotes), "changed production at head: "+new)
		}
	}
	all := map[string]bool{}
	for _, file := range append(append([]string{}, bfiles...), hfiles...) {
		all[file] = true
	}
	changedOwners := map[string]bool{}
	changedPackages := map[string]bool{}
	for file := range all {
		if !production(file) {
			continue
		}
		before, after := owner(file, bnotes), owner(file, hnotes)
		if before != after {
			changedOwners[before] = true
			changedOwners[after] = true
			if strings.HasSuffix(file, ".go") {
				changedPackages[path.Dir(file)] = true
			}
		}
	}
	for id := range bnotes {
		if _, ok := hnotes[id]; !ok {
			changedOwners[id] = true
		}
	}
	for id, n := range hnotes {
		for _, dep := range append(append([]string{}, n.depends...), n.parent) {
			if dep != "" && changedOwners[dep] {
				mark(id, "parent/depends_on names changed owner or deleted note: "+dep)
			}
		}
	}
	if len(changedPackages) > 0 {
		for _, file := range hfiles {
			if !production(file) || !strings.HasSuffix(file, ".go") {
				continue
			}
			body, err := r.File(head, file)
			if err != nil {
				return err
			}
			f, err := parser.ParseFile(token.NewFileSet(), file, body, parser.ImportsOnly)
			if err != nil {
				return err
			}
			for _, im := range f.Imports {
				value, err := strconv.Unquote(im.Path.Value)
				if err != nil {
					return err
				}
				if changedPackages[importTarget(value, modules)] {
					mark(owner(file, hnotes), "imports changed-owner package: "+file+" -> "+value)
				}
			}
		}
	}
	known := map[string]bool{}
	for _, file := range hfiles {
		known[file] = true
		for dir := path.Dir(file); dir != "."; dir = path.Dir(dir) {
			known[dir] = true
		}
	}
	byComponent := map[string][]reference{}
	for _, file := range hfiles {
		component := owner(file, hnotes)
		if affected[component] == nil {
			continue
		}
		if strings.Contains(file, "/testdata/") || !production(file) && !strings.HasSuffix(file, "_test.go") {
			continue
		}
		b := path.Base(file)
		if !strings.HasSuffix(file, ".go") && b != "BUILD" && b != "BUILD.bazel" && !strings.HasSuffix(file, ".bzl") && b != "Dockerfile" && !strings.HasSuffix(b, ".Dockerfile") && !(strings.HasPrefix(b, "Dockerfile.") && !strings.HasSuffix(b, ".dockerignore")) {
			continue
		}
		body, err := r.File(head, file)
		if err != nil {
			return err
		}
		refs, err := references(file, body, modules, known)
		if err != nil {
			return err
		}
		for _, ref := range refs {
			if owner(ref.target, hnotes) != component {
				byComponent[component] = append(byComponent[component], ref)
			}
		}
	}
	rule4, err := rule4Candidates(r, head, hfiles, hnotes, affected, modules, known)
	if err != nil {
		return err
	}
	fmt.Printf("# w5edges\thead=%s\tbase=%s\tproduction ownership defines affected components; references include their tests\n", head, base)
	fmt.Println("record\tcomponent\towner\tfile\tline\tkind\ttarget_or_reason")
	ids := make([]string, 0, len(affected))
	for id := range affected {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	missing := map[string]bool{}
	for _, id := range ids {
		reasons := make([]string, 0, len(affected[id]))
		for why := range affected[id] {
			reasons = append(reasons, why)
		}
		sort.Strings(reasons)
		fmt.Printf("affected\t%s\t-\t.dispatch/architecture/%s.md\t-\tdefinition\t%s\n", id, id, strings.Join(reasons, "; "))
		for _, ref := range sortReferences(byComponent[id]) {
			to := owner(ref.target, hnotes)
			status := "listed"
			if to == "" {
				status = "unowned"
				to = "-"
			} else if ancestor(hnotes, id, to) {
				// A containing ancestor's code is covered by the parent chain, so no edge names it
				// (dispatch://INFRA-8442/comment/9026f311-2d4a-439c-932d-97103907663c).
				status = "parent"
			} else if !has(hnotes[id].depends, to) {
				status = "missing"
				missing[id+" -> "+to] = true
			}
			fmt.Printf("%s\t%s\t%s\t%s\t%d\t%s\t%s\n", status, id, to, ref.file, ref.line, ref.kind, ref.target)
		}
	}
	pairs := make([]string, 0, len(missing))
	for pair := range missing {
		pairs = append(pairs, pair)
	}
	sort.Strings(pairs)
	fmt.Printf("# %d affected components; %d missing-owner candidates\n", len(ids), len(pairs))
	for _, pair := range pairs {
		fmt.Printf("# missing %s\n", pair)
	}
	printRule4(rule4, hnotes)
	return nil
}

// ancestor reports whether note to is on note id's parent chain.
func ancestor(notes map[string]note, id, to string) bool {
	seen := map[string]bool{}
	for p := notes[id].parent; p != "" && !seen[p]; p = notes[p].parent {
		if p == to {
			return true
		}
		seen[p] = true
	}
	return false
}
