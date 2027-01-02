package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"
	"unicode"
)

const noMatch = "a^"

var topLevelName = regexp.MustCompile(`^(?:Test|Fuzz|Example)[_\pL\p{Nd}]*$`)

func main() {
	if err := command(os.Args[1:]); err != nil {
		var conflict *intersectionError
		var target string
		if len(os.Args) > 2 {
			target = os.Args[2] + ": "
		}
		fmt.Fprintf(os.Stderr, "wrapper.sh: %s%s\n", target, err)
		if errors.As(err, &conflict) {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

func command(args []string) error {
	switch {
	case len(args) == 5 && args[0] == "inventory":
		inventory, err := readInventory(args[2])
		if err != nil {
			return err
		}
		if err := writeNames(args[3], slices.Concat(inventory.Tests, inventory.FuzzTargets, inventory.Examples)); err != nil {
			return err
		}
		if args[4] == args[3] {
			return nil
		}
		return writeNames(args[4], slices.Concat(inventory.Shard, inventory.FuzzTargets, inventory.Examples))
	case len(args) == 4 && args[0] == "flag-kind":
		inventory, err := readInventory(args[2])
		if err != nil {
			return err
		}
		isBool, ok := inventory.Flags[args[3]]
		if !ok {
			return nil
		}
		kind := "value"
		if isBool {
			kind = "bool"
		}
		_, err = fmt.Println(kind)
		return err
	case len(args) == 12 && args[0] == "plan":
		dir := args[2]
		declared, err := readNames(args[3])
		if err != nil {
			return err
		}
		shard, err := readNames(args[4])
		if err != nil {
			return err
		}
		inventory, err := readInventory(filepath.Join(dir, "inventory.json"))
		if err != nil {
			return err
		}
		plan, err := selectTests(declared, shard, inventory.Benchmarks, args[5:11], args[11] != "")
		if err != nil {
			return err
		}
		if err := writeSelection(dir, plan.selected, plan.required); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "run"), []byte(plan.run), 0600); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "skip"), []byte(plan.skip), 0600); err != nil {
			return err
		}
		_, err = fmt.Println(plan.disjoint)
		return err
	case len(args) == 5 && args[0] == "verify":
		planned, err := readNames(args[2])
		if err != nil {
			return err
		}
		return verifyRecord(planned, args[3], args[4])
	case len(args) == 5 && args[0] == "tagged-run":
		return printTaggedRun(args[2], args[3], args[4] != "")
	case len(args) == 9 && args[0] == "verify-owned":
		observed, err := readCaseRecord(args[3])
		if err != nil {
			return err
		}
		names := observed
		independent := false
		if args[7] != "" {
			names, err = readNames(args[7])
			if err != nil {
				return err
			}
			independent = true
		} else if declared := wholeNames(args[4]); len(declared) != 0 {
			names, independent = declared, true
		} else if declared := wholeNames(args[5]); len(declared) != 0 {
			names, independent = declared, true
		}
		selected, err := ownedSelection(names, args[4], args[5], args[6])
		if err != nil {
			return err
		}
		if err := checkObserved(selected, observed, args[8]); err != nil {
			return err
		}
		var required []string
		if independent {
			required = selected
		}
		if err := writeSelection(args[2], selected, required); err != nil {
			return err
		}
		_, err = fmt.Println(args[7] != "" && len(selected) == 0)
		return err
	default:
		return fmt.Errorf("invalid test-selection helper arguments")
	}
}

type testInventory struct {
	Tests       []string
	Shard       []string
	Benchmarks  []string
	FuzzTargets []string
	Examples    []string
	Flags       map[string]bool
}

func readInventory(path string) (testInventory, error) {
	var inventory testInventory
	data, err := os.ReadFile(path)
	if err != nil {
		return inventory, err
	}
	if err := json.Unmarshal(data, &inventory); err != nil {
		return inventory, fmt.Errorf("read Go test inventory: %w", err)
	}
	if inventory.Flags == nil {
		return inventory, fmt.Errorf("Go test inventory has no flag table")
	}
	return inventory, nil
}

func readNames(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	text := strings.TrimSuffix(string(data), "\n")
	if text == "" {
		return nil, nil
	}
	return strings.Split(text, "\n"), nil
}

func writeNames(path string, names []string) error {
	var text string
	if len(names) != 0 {
		text = strings.Join(names, "\n") + "\n"
	}
	return os.WriteFile(path, []byte(text), 0600)
}

func writeSelection(dir string, selected, required []string) error {
	if err := writeNames(filepath.Join(dir, "selected"), selected); err != nil {
		return err
	}
	return writeNames(filepath.Join(dir, "required"), required)
}

func nameSet(names []string) func(string) bool {
	set := make(map[string]bool, len(names))
	for _, name := range names {
		set[name] = true
	}
	return func(name string) bool { return set[name] }
}

type selector struct {
	text string
	filterMatch
}

func parseSelector(source, text string, match func(string, string) (bool, error)) (selector, error) {
	if text == "" {
		return selector{}, nil
	}
	parsed := splitRegexp(text)
	if err := parsed.verify(source, match); err != nil {
		return selector{}, fmt.Errorf("invalid regexp for %w", err)
	}
	return selector{text, parsed}, nil
}

func bazelPatterns(raw string, match func(string, string) (bool, error)) (string, string, error) {
	var run, skip []string
	if raw != "" {
		for _, entry := range strings.Split(raw, ",") {
			pattern, exclude := strings.CutPrefix(entry, "-")
			if exclude {
				skip = append(skip, pattern)
			} else {
				run = append(run, pattern)
			}
		}
	}
	inclusion, exclusion := strings.Join(run, "|"), strings.Join(skip, "|")
	for _, pattern := range []string{inclusion, exclusion} {
		if _, err := parseSelector("--test_filter", pattern, match); err != nil {
			return "", "", err
		}
	}
	return inclusion, exclusion, nil
}

func (s selector) includes(name []string, match func(string, string) (bool, error)) bool {
	if s.filterMatch == nil {
		return true
	}
	ok, _ := s.matches(name, match)
	return ok
}

func (s selector) excludes(name []string, match func(string, string) (bool, error)) bool {
	if s.filterMatch == nil {
		return false
	}
	ok, partial := s.matches(name, match)
	return ok && !partial
}

type selection struct {
	run, skip          string
	selected, required []string
	disjoint           bool
}

func cachedMatcher() func(string, string) (bool, error) {
	compiled := make(map[string]*regexp.Regexp)
	return func(pattern, name string) (bool, error) {
		re := compiled[pattern]
		if re == nil {
			var err error
			re, err = regexp.Compile(pattern)
			if err != nil {
				return false, err
			}
			compiled[pattern] = re
		}
		return re.MatchString(name), nil
	}
}

func ownedSelection(names []string, taggedText, runText, skipText string) ([]string, error) {
	match := cachedMatcher()
	tagged, err := parseSelector("--tagged", taggedText, match)
	if err != nil {
		return nil, err
	}
	run, err := parseSelector("-test.run", runText, match)
	if err != nil {
		return nil, err
	}
	skip, err := parseSelector("-test.skip", skipText, match)
	if err != nil {
		return nil, err
	}
	var selected []string
	for _, name := range names {
		path := []string{name}
		if tagged.includes(path, match) && run.includes(path, match) && !skip.excludes(path, match) {
			selected = append(selected, name)
		}
	}
	return selected, nil
}

func wholeNames(pattern string) []string {
	pattern = rewrite(pattern)
	if name, ok := literal(pattern); ok && topLevelName.MatchString(name) {
		return []string{name}
	}
	body, hasPrefix := strings.CutPrefix(pattern, "^(")
	body, hasSuffix := strings.CutSuffix(body, ")$")
	if !hasPrefix || !hasSuffix {
		return nil
	}
	names := strings.Split(body, "|")
	if slices.ContainsFunc(names, func(name string) bool { return !topLevelName.MatchString(name) }) {
		return nil
	}
	return names
}

func printTaggedRun(tagged, owned string, extraTests bool) error {
	names := wholeNames(tagged)
	if len(names) == 0 {
		return fmt.Errorf("invalid tagged test name list %q", tagged)
	}
	plan, err := selectTests(names, names, nil, []string{tagged, owned, "", "", "", ""}, extraTests)
	if err != nil {
		return err
	}
	_, err = fmt.Println(plan.run)
	return err
}

func selectTests(declared, shard, benchmarks []string, args []string, extraTests bool) (selection, error) {
	match := cachedMatcher()
	bazelRun, bazelSkip, err := bazelPatterns(args[5], match)
	if err != nil {
		return selection{}, err
	}
	var runs, skips []selector
	for _, text := range []string{args[0], args[1], args[2], bazelRun} {
		run, err := parseSelector("-test.run", text, match)
		if err != nil {
			return selection{}, err
		}
		runs = append(runs, run)
	}
	for _, text := range []string{args[3], args[4], bazelSkip} {
		skip, err := parseSelector("-test.skip", text, match)
		if err != nil {
			return selection{}, err
		}
		skips = append(skips, skip)
	}
	for _, run := range runs {
		if extraTests && (run.text == "^$" || run.text == noMatch) {
			continue
		}
		if run.text != "" && !slices.ContainsFunc(declared, func(name string) bool {
			return run.includes([]string{name}, match)
		}) {
			return selection{}, fmt.Errorf("no tests matched filter %s", run.text)
		}
	}

	var plan selection
	var restrictedRuns, presentSkips []selector
	for _, run := range runs {
		if run.text != "" {
			restrictedRuns = append(restrictedRuns, run)
		}
	}
	for _, skip := range skips {
		if skip.text != "" {
			presentSkips = append(presentSkips, skip)
		}
	}
	plan.skip, err = mergeSkips(slices.Concat(declared, benchmarks), presentSkips, match)
	if err != nil {
		return selection{}, err
	}
	inShard := nameSet(shard)
	var branches []simpleMatch
	positiveOnTarget := false
	for _, name := range declared {
		if !inShard(name) {
			continue
		}
		path := []string{name}
		if runs[0].includes(path, match) && runs[1].includes(path, match) && !skips[0].excludes(path, match) {
			plan.required = append(plan.required, name)
		}
		if slices.ContainsFunc(runs, func(s selector) bool { return !s.includes(path, match) }) || skips[0].excludes(path, match) {
			continue
		}
		if skips[1].excludes(path, match) || skips[2].excludes(path, match) {
			positiveOnTarget = true
			continue
		}
		if len(restrictedRuns) > 1 {
			paths, err := intersect(name, restrictedRuns, match)
			if err != nil {
				return selection{}, err
			}
			if len(paths) == 0 {
				continue
			}
			branches = append(branches, paths...)
		}
		positiveOnTarget = true
		plan.selected = append(plan.selected, name)
	}
	switch len(restrictedRuns) {
	case 0:
	case 1:
		plan.run = rewrite(restrictedRuns[0].text)
	default:
		switch {
		case len(branches) == 0:
			plan.run = noMatch
		case !slices.ContainsFunc(branches, func(b simpleMatch) bool { return len(b) > 1 }):
			plan.run = anchoredList(plan.selected)
		default:
			plan.run = serialize(branches)
		}
	}
	plan.disjoint = len(plan.selected) == 0 && (!slices.Equal(declared, shard) ||
		!positiveOnTarget && (runs[2].text != "" || runs[3].text != ""))
	if plan.disjoint {
		plan.run = noMatch
	}
	return plan, nil
}

func alternatives(m filterMatch) []simpleMatch {
	switch m := m.(type) {
	case simpleMatch:
		return []simpleMatch{m}
	case alternationMatch:
		out := make([]simpleMatch, 0, len(m))
		for _, branch := range m {
			out = append(out, branch.(simpleMatch))
		}
		return out
	default:
		return nil
	}
}

func anchor(name string) string {
	return "^" + regexp.QuoteMeta(name) + "$"
}

func anchoredList(names []string) string {
	quoted := make([]string, 0, len(names))
	for _, name := range names {
		quoted = append(quoted, regexp.QuoteMeta(name))
	}
	return "^(" + strings.Join(quoted, "|") + ")$"
}

func serialize(branches []simpleMatch) string {
	seen := make(map[string]bool)
	parts := make([]string, 0, len(branches))
	for _, branch := range branches {
		text := strings.Join(branch, "/")
		if !seen[text] {
			seen[text] = true
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "|")
}

func mergeSkips(declared []string, skips []selector, match func(string, string) (bool, error)) (string, error) {
	switch len(skips) {
	case 0:
		return "", nil
	case 1:
		return skips[0].text, nil
	}
	var whole []string
	var nested []simpleMatch
	for _, name := range declared {
		path := []string{name}
		if slices.ContainsFunc(skips, func(s selector) bool { return s.excludes(path, match) }) {
			whole = append(whole, name)
			continue
		}
		for _, skip := range skips {
			var preceding []simpleMatch
			for _, branch := range alternatives(skip.filterMatch) {
				if ok, _ := branch.matches(path, match); !ok {
					continue
				}
				projected := append(simpleMatch{anchor(name)}, branch[1:]...)
				resolved, err := preserveSkipOrder(name, projected, preceding, match)
				if err != nil {
					return "", err
				}
				nested = append(nested, resolved)
				preceding = append(preceding, projected)
			}
		}
	}
	slices.SortStableFunc(nested, func(a, b simpleMatch) int { return len(a) - len(b) })
	if len(whole) != 0 {
		nested = append([]simpleMatch{{anchoredList(whole)}}, nested...)
	}
	return serialize(nested), nil
}

func preserveSkipOrder(parent string, branch simpleMatch, preceding []simpleMatch, match func(string, string) (bool, error)) (simpleMatch, error) {
	for {
		shadowed, overlaps := false, false
		for _, earlier := range preceding {
			if len(earlier) <= len(branch) {
				continue
			}
			contained, possible := pathOverlap(earlier, branch, match)
			shadowed = shadowed || contained
			overlaps = overlaps || possible
		}
		if shadowed {
			branch = append(slices.Clone(branch), "")
			continue
		}
		if overlaps {
			return nil, fmt.Errorf("cannot combine exclusions for %s at level %d without changing their order", parent, len(branch))
		}
		return branch, nil
	}
}

func pathOverlap(earlier, branch simpleMatch, match func(string, string) (bool, error)) (contained, possible bool) {
	contained = true
	for level, narrow := range branch {
		wide := earlier[level]
		if wide == "" || wide == narrow {
			continue
		}
		if names, finite := literalNames(narrow); finite {
			matching := matchingNames(names, wide, match)
			if len(matching) == 0 {
				return false, false
			}
			contained = contained && len(matching) == len(names)
			continue
		}
		if names, finite := literalNames(wide); finite && len(matchingNames(names, narrow, match)) == 0 {
			return false, false
		}
		if disjointPrefixes(wide, narrow) {
			return false, false
		}
		contained = false
	}
	return contained, true
}

type intersectionError struct {
	parent, first, second string
	level                 int
}

func (e *intersectionError) Error() string {
	return fmt.Sprintf("cannot narrow subtest selector for %s at level %d: %q and %q", e.parent, e.level, e.first, e.second)
}

func intersect(name string, runs []selector, match func(string, string) (bool, error)) ([]simpleMatch, error) {
	paths := []simpleMatch{{anchor(name)}}
	for _, run := range runs {
		var next []simpleMatch
		for _, candidate := range alternatives(run.filterMatch) {
			if ok, _ := candidate.matches([]string{name}, match); !ok {
				continue
			}
			for _, path := range paths {
				combined, err := intersectPaths(name, path, candidate, match)
				if err != nil {
					return nil, err
				}
				if combined != nil {
					next = append(next, combined)
				}
			}
		}
		paths = next
	}
	return paths, nil
}

func intersectPaths(parent string, current, candidate simpleMatch, match func(string, string) (bool, error)) (simpleMatch, error) {
	combined := make(simpleMatch, max(len(current), len(candidate)))
	copy(combined, candidate)
	combined[0] = current[0]
	var conflict *intersectionError
	for level := 1; level < len(current); level++ {
		piece, ok := intersectElement(current[level], combined[level], match)
		if piece == noMatch {
			return nil, nil
		}
		if !ok && conflict == nil {
			conflict = &intersectionError{parent, current[level], combined[level], level + 1}
		}
		combined[level] = piece
	}
	if conflict != nil {
		return nil, conflict
	}
	return combined, nil
}

func literal(pattern string) (string, bool) {
	re, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil || re.Op != syntax.OpConcat || len(re.Sub) != 3 {
		return "", false
	}
	start, name, end := re.Sub[0], re.Sub[1], re.Sub[2]
	if start.Op != syntax.OpBeginText || name.Op != syntax.OpLiteral || end.Op != syntax.OpEndText || name.Flags&syntax.FoldCase != 0 {
		return "", false
	}
	return string(name.Rune), true
}

func intersectElement(a, b string, match func(string, string) (bool, error)) (string, bool) {
	if a == "" || a == b {
		return b, true
	}
	if b == "" {
		return a, true
	}
	for _, pair := range [][2]string{{a, b}, {b, a}} {
		if names, finite := literalNames(pair[0]); finite {
			common := matchingNames(names, pair[1], match)
			switch len(common) {
			case 0:
				return noMatch, true
			case 1:
				return anchor(common[0]), true
			default:
				if len(common) == len(names) {
					return pair[0], true
				}
				return anchoredList(common), true
			}
		}
	}
	if disjointPrefixes(a, b) {
		return noMatch, true
	}
	return "", false
}

func matchingNames(names []string, pattern string, match func(string, string) (bool, error)) []string {
	return slices.DeleteFunc(slices.Clone(names), func(name string) bool {
		ok, _ := match(pattern, name)
		return !ok
	})
}

func withoutCapture(re *syntax.Regexp) *syntax.Regexp {
	for re.Op == syntax.OpCapture {
		re = re.Sub[0]
	}
	return re
}

func literalNames(pattern string) ([]string, bool) {
	re, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return nil, false
	}
	re = withoutCapture(re)
	if re.Op != syntax.OpConcat || len(re.Sub) < 2 ||
		re.Sub[0].Op != syntax.OpBeginText || re.Sub[len(re.Sub)-1].Op != syntax.OpEndText {
		return nil, false
	}
	names, finite := literalAlternatives(&syntax.Regexp{Op: syntax.OpConcat, Sub: re.Sub[1 : len(re.Sub)-1]})
	return slices.DeleteFunc(names, func(name string) bool {
		return strings.Contains(name, "/") || name != rewrite(name)
	}), finite
}

func literalAlternatives(re *syntax.Regexp) ([]string, bool) {
	re = withoutCapture(re)
	switch re.Op {
	case syntax.OpNoMatch:
		return nil, true
	case syntax.OpEmptyMatch:
		return []string{""}, true
	case syntax.OpLiteral:
		if re.Flags&syntax.FoldCase == 0 {
			return []string{string(re.Rune)}, true
		}
		names := []string{""}
		for _, r := range re.Rune {
			letters := []string{string(r)}
			for folded := unicode.SimpleFold(r); folded != r; folded = unicode.SimpleFold(folded) {
				letters = append(letters, string(folded))
			}
			names = concatenateNames(names, letters)
		}
		return names, true
	case syntax.OpCharClass:
		var names []string
		for i := 0; i < len(re.Rune); i += 2 {
			for r := re.Rune[i]; r <= re.Rune[i+1]; r++ {
				names = append(names, string(r))
			}
		}
		return names, true
	case syntax.OpAlternate, syntax.OpConcat:
		var names []string
		if re.Op == syntax.OpConcat {
			names = []string{""}
		}
		for _, term := range re.Sub {
			options, finite := literalAlternatives(term)
			if !finite {
				return nil, false
			}
			if re.Op == syntax.OpConcat {
				names = concatenateNames(names, options)
			} else {
				names = append(names, options...)
			}
		}
		return names, true
	case syntax.OpQuest:
		names, finite := literalAlternatives(re.Sub[0])
		return append([]string{""}, names...), finite
	case syntax.OpRepeat:
		if re.Max >= 0 {
			options, finite := literalAlternatives(re.Sub[0])
			if !finite {
				return nil, false
			}
			var names []string
			terms := []string{""}
			for count := 0; count <= re.Max; count++ {
				if count >= re.Min {
					names = append(names, terms...)
				}
				if count < re.Max {
					terms = concatenateNames(terms, options)
				}
			}
			return names, true
		}
	}
	return nil, false
}

func concatenateNames(prefixes, terms []string) []string {
	var names []string
	for _, prefix := range prefixes {
		for _, term := range terms {
			names = append(names, prefix+term)
		}
	}
	return names
}

func disjointPrefixes(a, b string) bool {
	first, second := anchoredPrefix(a), anchoredPrefix(b)
	return first != "" && second != "" && !strings.HasPrefix(first, second) && !strings.HasPrefix(second, first)
}

func anchoredPrefix(pattern string) string {
	re, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return ""
	}
	re = withoutCapture(re)
	if re.Op != syntax.OpConcat || len(re.Sub) < 2 || re.Sub[0].Op != syntax.OpBeginText {
		return ""
	}
	prefix := withoutCapture(re.Sub[1])
	if prefix.Op != syntax.OpLiteral || prefix.Flags&syntax.FoldCase != 0 {
		return ""
	}
	return string(prefix.Rune)
}

func verifyRecord(planned []string, path, emptyError string) error {
	observed, err := readCaseRecord(path)
	if err != nil {
		return err
	}
	return checkObserved(planned, observed, emptyError)
}

func checkObserved(planned, observed []string, emptyError string) error {
	allowed := nameSet(planned)
	for _, name := range observed {
		if !allowed(name) {
			return fmt.Errorf("test %s ran outside the planned selection", name)
		}
	}
	if len(observed) == 0 && emptyError != "" {
		return errors.New(emptyError)
	}
	return nil
}

func readCaseRecord(path string) ([]string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var observed []string
	complete := false
	scan := bufio.NewScanner(file)
	for scan.Scan() {
		var row struct {
			Case     string `json:"case"`
			Complete bool   `json:"complete"`
		}
		if err := json.Unmarshal(scan.Bytes(), &row); err != nil || complete || row.Complete == (row.Case != "") {
			return nil, fmt.Errorf("invalid Go case record %s", path)
		}
		if row.Complete {
			complete = true
			continue
		}
		observed = append(observed, row.Case)
	}
	if err := scan.Err(); err != nil {
		return nil, err
	}
	if !complete {
		return nil, fmt.Errorf("incomplete Go case record %s", path)
	}
	return observed, nil
}
