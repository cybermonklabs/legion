package main

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

// baselineFile lists the refused imports of the module rules, and crossingListFile those of the
// crossing rules, each under packages/envoy. The two are apart so that the crossing list only
// shrinks (check --exact --base) while the baseline keeps its own rules.
const (
	baselineFile     = "cmd/dispatch-modules/baseline.txt"
	crossingListFile = "cmd/dispatch-modules/crossing.txt"
)

// The names of the rules that write makes: six fixed rules, and three forms that end in a module
// note's id or a use case's name.
const (
	libEnvoyRule    = "dispatch-lib-envoy-packages"
	wireRule        = "dispatch-wire-families"
	testSupportRule = "dispatch-test-support-from-tests-only"
	reachesRule     = "dispatch-reaches-envoy-through-public-packages"
	cipherRule      = "dispatch-cipher-published-only"
	stayRule        = "dispatch-internal-from-dispatch-only"
	orderPrefix     = "dispatch-module-order-"
	usecasePrefix   = "dispatch-usecase-"
	contractPrefix  = "dispatch-contract-"
)

// importList is one of the two lists of the imports that a rule refuses today, each with its own
// file, rules, lint file and importer form. The baseline holds the module rules' lines, each naming
// the importing package's directory; the crossing list holds the crossing rules' lines, each naming
// the importing file, since a cut deletes the lines of the files it moves.
type importList struct {
	file   string // the list, under packages/envoy
	lint   string // the lint file that holds the list's rules and its lines' exclusions
	byFile bool   // a line names the importing file, else the importing package's directory
}

var (
	baselineList = importList{file: baselineFile, lint: lintFile}
	crossingList = importList{file: crossingListFile, lint: crossingFile, byFile: true}
	// lists are the two, in the order write fills their lint files.
	lists = []importList{baselineList, crossingList}
)

// listOf gives the list that holds the lines of the rule named rule: the crossing list for the
// three crossing rules, and the baseline for every other.
func listOf(rule string) importList {
	if rule == reachesRule || rule == cipherRule || rule == stayRule {
		return crossingList
	}
	return baselineList
}

// importer gives the importer that a line of the list names for file, a repository-relative Go
// file under packages/envoy.
func (l importList) importer(file string) string {
	if !l.byFile {
		file = path.Dir(file)
	}
	rel, _ := tables.EnvoyRel(file)
	return rel
}

// importerField is how the list names a line's first field.
func (l importList) importerField() string {
	if l.byFile {
		return "<importing file>"
	}
	return "<importing package>"
}

// exclusionPath gives the path of the exclusion that write makes for a line of the list whose
// importer is importer, relative to packages/envoy: the file alone, or the package's own files.
func (l importList) exclusionPath(importer string) string {
	if l.byFile {
		return "^" + regexp.QuoteMeta(importer) + "$"
	}
	return "^" + regexp.QuoteMeta(importer) + `/[^/]+\.go$`
}

// baselineLine is one line of the baseline or of the crossing list: an import that a rule refuses
// today, and what removes it.
type baselineLine struct {
	// Importer is, for a module rule, the importing package as its path under packages/envoy, and
	// for a crossing rule the importing file's path under packages/envoy, since each file's import
	// is a line of its own there and a cut deletes the lines of the files it moves.
	Importer string
	// Imported is the imported package: its path under packages/envoy for a package of this Go
	// module, and its import path for any other.
	Imported string
	Rule     string
	// Key is the remover: the key of the issue, or the name of the plan part, that removes the
	// line.
	Key string
}

func (l baselineLine) String() string {
	return l.Importer + " " + l.Imported + " " + l.Rule + " " + l.Key
}

// A remover is an issue's key, <PROJECT>-<number>, or a plan part's name, lower-case words joined
// by -, such as rm-cut-listener.
var (
	issueKey = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[1-9][0-9]*$`)
	partName = regexp.MustCompile(`^[a-z]+(-[a-z]+)+$`)
)

// readList reads the list l of the packages/envoy at envoy and returns its lines sorted, by
// parseList over the module notes that set holds.
func readList(envoy string, l importList, set *tables.Set) ([]baselineLine, error) {
	data, err := os.ReadFile(filepath.Join(envoy, filepath.FromSlash(l.file)))
	if err != nil {
		return nil, err
	}
	return parseList(l.file, data, moduleIDs(set), l)
}

// moduleIDs holds the id of each module note that set holds.
func moduleIDs(set *tables.Set) map[string]bool {
	ids := make(map[string]bool, len(set.Modules))
	for _, m := range set.Modules {
		ids[m.ID] = true
	}
	return ids
}

// parseList reads the list l from data, named name, and returns its lines sorted. It refuses,
// naming each line, a line of another count of fields than four, a rule of no form that write
// makes, an order or contract rule that names no module (modules holds the ids of the module
// notes), a rule whose lines the other list holds, an importer of the other list's form, a remover
// that is neither an issue key nor a plan part's name, and two lines for one importer, import and
// rule. A line whose rule write does not make at the head is no failure here.
func parseList(name string, data []byte, modules map[string]bool, l importList) ([]baselineLine, error) {
	importer := l.importerField()
	var lines []baselineLine
	var problems []error
	seen := map[[3]string]int{}
	number := 0
	for text := range strings.Lines(string(data)) {
		number++
		fail := func(format string, args ...any) {
			problems = append(problems, fmt.Errorf("%s:%d: %s", name, number, fmt.Sprintf(format, args...)))
		}
		fields := strings.Fields(text)
		if len(fields) != 4 {
			fail("a line has four fields, %s <imported package> <rule> <remover>, and this one has %d", importer, len(fields))
			continue
		}
		line := baselineLine{Importer: fields[0], Imported: fields[1], Rule: fields[2], Key: fields[3]}
		if err := ruleForm(line.Rule, modules); err != nil {
			fail("%v", err)
		}
		goFile := strings.HasSuffix(line.Importer, ".go")
		switch {
		case listOf(line.Rule) != l && l == crossingList:
			fail("the rule %s is no crossing rule (%s, %s or %s), and the crossing list holds their lines alone", line.Rule, reachesRule, cipherRule, stayRule)
		case listOf(line.Rule) != l:
			fail("the rule %s is a crossing rule, whose lines are in %s", line.Rule, listOf(line.Rule).file)
		case l.byFile && !goFile:
			fail("the importer %q is no Go file's path, and a line of a crossing rule names the importing file", line.Importer)
		case !l.byFile && goFile:
			fail("the importer %q is a Go file's path, and a line of a module rule names the importing package's directory", line.Importer)
		}
		if !issueKey.MatchString(line.Key) && !partName.MatchString(line.Key) {
			fail("the remover %q is neither an issue key, <PROJECT>-<number>, nor a plan part's name, lower-case words joined by -", line.Key)
		}
		pair := [3]string{line.Importer, line.Imported, line.Rule}
		if first, ok := seen[pair]; ok {
			fail("line %d names the same import, %s of %s, and the same rule %s", first, line.Importer, line.Imported, line.Rule)
			continue
		}
		seen[pair] = number
		lines = append(lines, line)
	}
	if err := errors.Join(problems...); err != nil {
		return nil, err
	}
	sortBaseline(lines)
	return lines, nil
}

// ruleForm refuses a rule name of no form that write makes, and an order or contract rule whose
// module has no note.
func ruleForm(rule string, modules map[string]bool) error {
	switch rule {
	case libEnvoyRule, wireRule, testSupportRule, reachesRule, cipherRule, stayRule:
		return nil
	}
	for _, prefix := range []string{orderPrefix, contractPrefix} {
		if id, ok := strings.CutPrefix(rule, prefix); ok {
			if !modules[id] {
				return fmt.Errorf("the rule %s names the module %q, which has no module note dispatch-%s.md", rule, id, id)
			}
			return nil
		}
	}
	if op, ok := strings.CutPrefix(rule, usecasePrefix); ok && op != "" {
		return nil
	}
	return fmt.Errorf("the rule %s is of no form that write makes (%s, %s, %s, %s, %s, %s, %s<module>, %s<op> or %s<module>)",
		rule, libEnvoyRule, wireRule, testSupportRule, reachesRule, cipherRule, stayRule, orderPrefix, usecasePrefix, contractPrefix)
}

func sortBaseline(lines []baselineLine) {
	slices.SortFunc(lines, func(a, b baselineLine) int { return strings.Compare(a.String(), b.String()) })
}

// formatBaseline gives the baseline's text: one line each, in the order given.
func formatBaseline(lines []baselineLine) []byte {
	var b strings.Builder
	for _, line := range lines {
		b.WriteString(line.String())
		b.WriteByte('\n')
	}
	return []byte(b.String())
}
