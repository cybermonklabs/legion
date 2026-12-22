package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"i8446controls/tools/internal/gitobj"
)

var testName = regexp.MustCompile(`Test[A-Z][A-Za-z0-9_]*`)

var funcTest = regexp.MustCompile(`(?m)^func (Test[A-Za-z0-9_]*)\(`)

type location struct {
	file   string
	line   int
	module string
}

func main() {
	repoDir := flag.String("repo", "", "the repository to read git objects from")
	head := flag.String("head", "", "the commit (or tree) whose test files are searched")
	specPath := flag.String("spec", "", "the spec file, read as given")
	flag.Parse()
	if *repoDir == "" || *head == "" || *specPath == "" || flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: w2tests -repo <dir> -head <commit> -spec <spec.md>")
		os.Exit(2)
	}
	if err := run(*repoDir, *head, *specPath); err != nil {
		fmt.Fprintln(os.Stderr, "w2tests:", err)
		os.Exit(1)
	}
}

func run(repoDir, head, specPath string) error {
	spec, err := os.ReadFile(specPath)
	if err != nil {
		return err
	}
	names, specLines := specNames(spec)

	repo, err := gitobj.Open(repoDir)
	if err != nil {
		return err
	}
	defer repo.Close()
	listing, err := repo.Git("ls-tree", "-r", "-z", "--name-only", head, "--", "packages/")
	if err != nil {
		return err
	}
	var files, modules []string
	for _, name := range strings.Split(listing, "\x00") {
		switch {
		case name == "":
		case path.Base(name) == "go.mod":
			modules = append(modules, path.Dir(name))
		case strings.HasSuffix(name, "_test.go"):
			files = append(files, name)
		}
	}
	sort.Slice(modules, func(i, j int) bool { return len(modules[i]) > len(modules[j]) })
	defined := map[string][]location{}
	for _, file := range files {
		body, err := repo.File(head, file)
		if err != nil {
			return err
		}
		for _, match := range funcTest.FindAllSubmatchIndex(body, -1) {
			name := string(body[match[2]:match[3]])
			line := 1 + bytes.Count(body[:match[0]], []byte("\n"))
			defined[name] = append(defined[name], location{file: file, line: line, module: moduleOf(file, modules)})
		}
	}

	fmt.Printf("# w2tests\thead=%s\tspec=%s\t%d test files under packages/\n", head, specPath, len(files))
	fmt.Println("name\tstatus\tat\tspec_lines")
	found := 0
	for _, name := range names {
		status, at := "absent", "-"
		if locations := defined[name]; len(locations) > 0 {
			found++
			status = "found"
			parts := make([]string, 0, len(locations))
			for _, l := range locations {
				parts = append(parts, fmt.Sprintf("%s:%d (module %s)", l.file, l.line, l.module))
			}
			at = strings.Join(parts, "; ")
		}
		lines := make([]string, 0, len(specLines[name]))
		for _, n := range specLines[name] {
			lines = append(lines, strconv.Itoa(n))
		}
		fmt.Printf("%s\t%s\t%s\t%s\n", name, status, at, strings.Join(lines, ","))
	}
	fmt.Printf("# %d names: %d found, %d absent\n", len(names), found, len(names)-found)
	return nil
}

func specNames(spec []byte) ([]string, map[string][]int) {
	var names []string
	lines := map[string][]int{}
	for i, line := range strings.Split(string(spec), "\n") {
		for _, at := range testName.FindAllStringIndex(line, -1) {
			name := line[at[0]:at[1]]
			if _, seen := lines[name]; !seen {
				names = append(names, name)
			}
			lines[name] = append(lines[name], i+1)
		}
	}
	return names, lines
}

func moduleOf(file string, modules []string) string {
	for _, dir := range modules {
		if strings.HasPrefix(file, dir+"/") {
			return dir
		}
	}
	return "-"
}
