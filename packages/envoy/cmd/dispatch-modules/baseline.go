package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

const baselineFile = "cmd/dispatch-modules/baseline.txt"

const (
	libEnvoyRule    = "dispatch-lib-envoy-packages"
	wireRule        = "dispatch-wire-families"
	cipherRule      = "dispatch-cipher-published-only"
	testSupportRule = "dispatch-test-support-from-tests-only"
	orderPrefix     = "dispatch-module-order-"
	usecasePrefix   = "dispatch-usecase-"
	contractPrefix  = "dispatch-contract-"
)

type baselineLine struct {
	Importer string
	Imported string
	Rule     string
	Key      string
}

func (l baselineLine) String() string {
	return l.Importer + " " + l.Imported + " " + l.Rule + " " + l.Key
}

var issueKey = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[1-9][0-9]*$`)

func readBaseline(envoy string, set *tables.Set) ([]baselineLine, error) {
	data, err := os.ReadFile(filepath.Join(envoy, filepath.FromSlash(baselineFile)))
	if err != nil {
		return nil, err
	}
	return parseBaseline(baselineFile, data, moduleIDs(set))
}

func moduleIDs(set *tables.Set) map[string]bool {
	ids := make(map[string]bool, len(set.Modules))
	for _, m := range set.Modules {
		ids[m.ID] = true
	}
	return ids
}

func parseBaseline(name string, data []byte, modules map[string]bool) ([]baselineLine, error) {
	var lines []baselineLine
	var problems []error
	seen := map[[3]string]int{}
	number := 0
	for text := range strings.Lines(string(data)) {
		number++
		fields := strings.Fields(text)
		if len(fields) != 4 {
			problems = append(problems, fmt.Errorf("%s:%d: a line has four fields, <importing package> <imported package> <rule> <issue key>, and this one has %d", name, number, len(fields)))
			continue
		}
		line := baselineLine{Importer: fields[0], Imported: fields[1], Rule: fields[2], Key: fields[3]}
		if err := ruleForm(line.Rule, modules); err != nil {
			problems = append(problems, fmt.Errorf("%s:%d: %w", name, number, err))
		}
		if line.Rule == cipherRule || line.Rule == reachesRule || line.Rule == stayRule {
			problems = append(problems, fmt.Errorf("%s:%d: the crossing rule %s belongs in %s", name, number, line.Rule, crossingListFile))
		}
		if !issueKey.MatchString(line.Key) {
			problems = append(problems, fmt.Errorf("%s:%d: the issue key %q is not <PROJECT>-<number>", name, number, line.Key))
		}
		pair := [3]string{line.Importer, line.Imported, line.Rule}
		if first, ok := seen[pair]; ok {
			problems = append(problems, fmt.Errorf("%s:%d: line %d names the same import, %s of %s, and the same rule %s", name, number, first, line.Importer, line.Imported, line.Rule))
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

func ruleForm(rule string, modules map[string]bool) error {
	switch rule {
	case libEnvoyRule, wireRule, cipherRule, testSupportRule:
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
	return fmt.Errorf("the rule %s is of no form that write makes (%s, %s, %s, %s, %s<module>, %s<op> or %s<module>)",
		rule, libEnvoyRule, wireRule, cipherRule, testSupportRule, orderPrefix, usecasePrefix, contractPrefix)
}

func sortBaseline(lines []baselineLine) {
	slices.SortFunc(lines, func(a, b baselineLine) int { return strings.Compare(a.String(), b.String()) })
}

func formatBaseline(lines []baselineLine) []byte {
	var b strings.Builder
	for _, line := range lines {
		b.WriteString(line.String())
		b.WriteByte('\n')
	}
	return []byte(b.String())
}
