// Command requiredcases judges a Go test's test.xml against the cases a declaration requires of
// it, for bazel/go/required-cases-check.sh, which runs it as
//
//	requiredcases <name> <declaration> <label> <test.xml> <skipped tests, |-separated>
//
// It is a Bazel-built input of the check, so the check needs no interpreter on the machine that
// runs the test.
package main

import (
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
)

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

func run(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) != 5 {
		fmt.Fprintln(stderr, "usage: requiredcases <name> <declaration> <label> <test.xml> <skipped tests, |-separated>")
		return 2
	}
	name, declared, label, report := args[0], args[1], args[2], args[3]
	skipped := lineSet(strings.Split(args[4], "|"))
	refuse := func(message string, status int) int {
		fmt.Fprintf(stderr, "%s: %s: %s\n", name, label, message)
		return status
	}

	declarationLabel := label
	shardList, declaredList := getenv("GO_TEST_SHARD_TESTS"), getenv("GO_TEST_DECLARED_TESTS")
	var shardTests, binaryTests map[string]bool
	sharded := shardList != "" || declaredList != ""
	if sharded {
		index, indexErr := strconv.Atoi(strings.TrimSpace(getenv("TEST_SHARD_INDEX")))
		count, countErr := strconv.Atoi(strings.TrimSpace(getenv("TEST_TOTAL_SHARDS")))
		if indexErr != nil || countErr != nil {
			return refuse("missing or invalid shard index or count", 2)
		}
		if shardList == "" || declaredList == "" || count < 2 || index < 0 || index >= count {
			return refuse("invalid shard or missing test inventory", 2)
		}
		if index != 0 {
			declarationLabel = strings.TrimSuffix(label, fmt.Sprintf("_shard_%d", index+1))
			if declarationLabel == label {
				return refuse(fmt.Sprintf("target label does not name shard %d", index+1), 2)
			}
		}
		shard, err := os.ReadFile(shardList)
		if err == nil {
			var binary []byte
			binary, err = os.ReadFile(declaredList)
			binaryTests = lineSet(splitLines(string(binary)))
		}
		if err != nil {
			return refuse(fmt.Sprintf("cannot read the binary's test inventories: %v", err), 2)
		}
		shardTests = lineSet(splitLines(string(shard)))
		if len(shardTests) == 0 || !subset(shardTests, binaryTests) {
			return refuse("the shard's test list is empty or names tests absent from the binary", 2)
		}
	}

	required, err := requiredCases(declared, declarationLabel)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", name, err)
		return 2
	}
	if len(required) == 0 {
		fmt.Fprintf(stderr, "%s: %s names no required case of %s\n", name, declared, declarationLabel)
		return 2
	}
	if len(skipped) > 0 && !sharded {
		return refuse("-test.skip needs the binary's test inventory, which only a shard's run lists", 2)
	}
	if sharded {
		tops := map[string]bool{}
		for _, c := range required {
			tops[topLevel(c)] = true
		}
		if absent := sortedKeys(tops, func(t string) bool { return !binaryTests[t] }); len(absent) > 0 {
			return refuse("required tests missing from the binary: "+strings.Join(absent, ", "), 1)
		}
		if held := sortedKeys(skipped, func(t string) bool { return tops[t] }); len(held) > 0 {
			return refuse("-test.skip names required tests: "+strings.Join(held, ", "), 1)
		}
		if unknown := sortedKeys(skipped, func(t string) bool { return !binaryTests[t] }); len(unknown) > 0 {
			return refuse("-test.skip names tests missing from the binary: "+strings.Join(unknown, ", "), 1)
		}
		for t := range skipped {
			delete(shardTests, t)
		}
		required = slices.DeleteFunc(required, func(c string) bool { return !shardTests[topLevel(c)] })
	}

	cases, err := readReport(report)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", name, err)
		return 2
	}
	if sharded {
		observed := map[string]bool{}
		for c := range cases {
			if !strings.Contains(c, "/") {
				observed[c] = true
			}
		}
		missing := sortedKeys(shardTests, func(t string) bool { return !observed[t] })
		unexpected := sortedKeys(observed, func(t string) bool { return !shardTests[t] })
		if len(missing) > 0 || len(unexpected) > 0 {
			return refuse(fmt.Sprintf("test.xml does not match the shard's test list (missing: %s; unexpected: %s)", pyList(missing), pyList(unexpected)), 1)
		}
	}
	var failed, missing []string
	for _, c := range required {
		if passed, ok := cases[c]; !ok {
			missing = append(missing, c)
		} else if !passed {
			failed = append(failed, c)
		}
	}
	slices.Sort(failed)
	slices.Sort(missing)
	if len(failed) > 0 {
		fmt.Fprintf(stderr, "%s: %s: required assertions were skipped or failed: %s\n", name, label, strings.Join(failed, ", "))
	}
	if len(missing) > 0 {
		fmt.Fprintf(stderr, "%s: %s: missing passing assertions: %s\n", name, label, strings.Join(missing, ", "))
	}
	if len(failed) > 0 || len(missing) > 0 {
		return 1
	}
	fmt.Fprintf(stdout, "%s: %s: all %d required cases passed\n", name, label, len(required))
	return 0
}

func requiredCases(declared, label string) ([]string, error) {
	data, err := os.ReadFile(declared)
	if err != nil {
		return nil, fmt.Errorf("cannot read the declaration: %v", err)
	}
	var declaration map[string]json.RawMessage
	if err := json.Unmarshal(data, &declaration); err != nil {
		return nil, fmt.Errorf("%s is no JSON object of labels: %v", declared, err)
	}
	value, ok := declaration[label]
	if !ok || string(value) == "null" {
		return nil, nil
	}
	var cases []string
	if err := json.Unmarshal(value, &cases); err != nil {
		return nil, fmt.Errorf("%s: the cases of %s are no list of names: %v", declared, label, err)
	}
	return cases, nil
}

type openCase struct {
	name  string
	depth int
}

func readReport(report string) (map[string]bool, error) {
	f, err := os.Open(report)
	if err != nil {
		return nil, fmt.Errorf("cannot read rules_go's test.xml %s: %v", report, err)
	}
	defer f.Close()
	decoder := xml.NewDecoder(f)
	cases := map[string]bool{}
	var root *xml.Name
	var open []openCase
	var naming error
	depth := 0
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("cannot read rules_go's test.xml %s: %v", report, err)
		}
		switch t := token.(type) {
		case xml.StartElement:
			if depth == 0 && root != nil {
				return nil, fmt.Errorf("cannot read rules_go's test.xml %s: a second element %s after the document element", report, t.Name.Local)
			}
			depth++
			if root == nil {
				root = &t.Name
			}
			plain := t.Name.Space == ""
			if n := len(open); n > 0 && plain && open[n-1].depth == depth-1 && (t.Name.Local == "failure" || t.Name.Local == "error" || t.Name.Local == "skipped") {
				cases[open[n-1].name] = false
			}
			if !plain || t.Name.Local != "testcase" {
				continue
			}
			caseName, named := "", false
			for _, a := range t.Attr {
				if a.Name.Space == "" && a.Name.Local == "name" {
					caseName, named = a.Value, true
				}
			}
			if _, repeated := cases[caseName]; caseName == "" || repeated {
				if naming == nil {
					shown := "None"
					if named {
						shown = pyRepr(caseName)
					}
					naming = fmt.Errorf("%s has an unnamed or repeated testcase %s", report, shown)
				}
				continue
			}
			cases[caseName] = true
			open = append(open, openCase{name: caseName, depth: depth})
		case xml.EndElement:
			if n := len(open); n > 0 && open[n-1].depth == depth {
				open = open[:n-1]
			}
			depth--
		}
	}
	if root == nil {
		return nil, fmt.Errorf("cannot read rules_go's test.xml %s: no element found", report)
	}
	if root.Space != "" || root.Local != "testsuites" {
		return nil, fmt.Errorf("%s is not rules_go's testsuites report", report)
	}
	if naming != nil {
		return nil, naming
	}
	return cases, nil
}

func topLevel(c string) string {
	top, _, _ := strings.Cut(c, "/")
	return top
}

func splitLines(text string) []string {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

func lineSet(lines []string) map[string]bool {
	set := map[string]bool{}
	for _, line := range lines {
		if line != "" {
			set[line] = true
		}
	}
	return set
}

func subset(small, large map[string]bool) bool {
	for t := range small {
		if !large[t] {
			return false
		}
	}
	return true
}

func sortedKeys(set map[string]bool, keep func(string) bool) []string {
	var kept []string
	for t := range set {
		if keep(t) {
			kept = append(kept, t)
		}
	}
	slices.Sort(kept)
	return kept
}

func pyList(names []string) string {
	shown := make([]string, len(names))
	for i, n := range names {
		shown[i] = pyRepr(n)
	}
	return "[" + strings.Join(shown, ", ") + "]"
}

func pyRepr(s string) string {
	quote := "'"
	if strings.Contains(s, "'") && !strings.Contains(s, `"`) {
		quote = `"`
	}
	var b strings.Builder
	b.WriteString(quote)
	for _, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case string(r) == quote:
			b.WriteString(`\` + quote)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\x%02x`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteString(quote)
	return b.String()
}
