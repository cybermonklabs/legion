package main

import (
	"flag"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path"
	"regexp"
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
		fmt.Fprintln(os.Stderr, "usage: w7joins -repo <dir> -head <sha> -base <merge base>")
		os.Exit(2)
	}
	if err := run(*repoDir, *head, *base); err != nil {
		fmt.Fprintln(os.Stderr, "w7joins:", err)
		os.Exit(1)
	}
}

var hunkHeader = regexp.MustCompile(`^@@ -[0-9]+(?:,[0-9]+)? \+([0-9]+)(?:,([0-9]+))? @@`)

func changedSpans(diff string) (map[string][]span, error) {
	changed := map[string][]span{}
	file := ""
	for _, line := range strings.Split(diff, "\n") {
		if strings.HasPrefix(line, "+++ ") {
			file = strings.TrimPrefix(line, "+++ ")
			if strings.HasPrefix(file, "\"") {
				decoded, err := strconv.Unquote(file)
				if err != nil {
					return nil, err
				}
				file = decoded
			}
			file = strings.TrimPrefix(file, "b/")
			continue
		}
		match := hunkHeader.FindStringSubmatch(line)
		if match == nil || !strings.HasSuffix(file, "_test.go") {
			continue
		}
		first, err := strconv.Atoi(match[1])
		if err != nil {
			return nil, err
		}
		count := 1
		if match[2] != "" {
			count, err = strconv.Atoi(match[2])
			if err != nil {
				return nil, err
			}
		}
		last := first + count - 1
		if count == 0 {
			// Both neighbours must lie inside a cleanup for a deletion to change that cleanup.
			first, last = first+1, first
		}
		changed[file] = append(changed[file], span{first, last})
	}
	return changed, nil
}

func run(repoDir, head, base string) error {
	r, err := gitobj.Open(repoDir)
	if err != nil {
		return err
	}
	defer r.Close()
	diff, err := r.Git("diff", "--no-ext-diff", "--no-textconv", "--no-color", "--src-prefix=a/", "--dst-prefix=b/", "--unified=0", base, head, "--", "*_test.go")
	if err != nil {
		return err
	}
	changed, err := changedSpans(diff)
	if err != nil {
		return err
	}
	dirs := map[string]bool{}
	for file := range changed {
		dirs[path.Dir(file)] = true
	}
	listing, err := r.Git("ls-tree", "-r", "-z", "--name-only", head)
	if err != nil {
		return err
	}
	packages := map[string]map[string][]byte{}
	for _, file := range strings.Split(listing, "\x00") {
		if !dirs[path.Dir(file)] || !strings.HasSuffix(file, ".go") {
			continue
		}
		body, err := r.File(head, file)
		if err != nil {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, body, parser.PackageClauseOnly)
		if err != nil {
			return err
		}
		key := path.Dir(file) + "/" + f.Name.Name
		if packages[key] == nil {
			packages[key] = map[string][]byte{}
		}
		packages[key][file] = body
	}
	keys := make([]string, 0, len(packages))
	for key := range packages {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var rows []cleanupRow
	for _, key := range keys {
		p, err := parsePackage(packages[key])
		if err != nil {
			return err
		}
		rows = append(rows, p.cleanups(changed)...)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].file != rows[j].file {
			return rows[i].file < rows[j].file
		}
		return rows[i].register < rows[j].register
	})
	fmt.Printf("# w7joins\thead=%s\tbase=%s\tcleanup ranges include their registration; waits give exact head lines\n", head, base)
	fmt.Println("file\tcleanup_lines\tregister_line\tw7_form\twaits\treason")
	conforming := 0
	for _, row := range rows {
		form := "no"
		if row.form {
			form = "yes"
			conforming++
		}
		fmt.Printf("%s\t%d-%d\t%d\t%s\t%s\t%s\n", row.file, row.first, row.last, row.register, form, row.waits, row.reason)
	}
	fmt.Printf("# %d changed cleanup joins; %d in W7 form, %d not\n", len(rows), conforming, len(rows)-conforming)
	return nil
}
