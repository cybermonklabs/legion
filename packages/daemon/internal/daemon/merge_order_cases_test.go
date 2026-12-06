package daemon

// The cases of the merge order's live proof (TestMergeOrderLive in merge_order_live_test.go, which
// scripts/e2e/merge-order.sh runs): each case is one subtest of the driver and one checkpoint line
// of the script, `checkpoint order-<case> pass`. This file carries no build tag, so CI's daemon-go
// holds the case list to the checks that name the cases, and the driver's two reads of a run, the
// case selection and the checkpoints, to their rules, with no rig at all.

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// mergeOrderCase is one case of the live proof: its name, the check whose run selects it, whether
// it runs real Oh My Pi sessions on the model gateway (model), and the minutes its run may take,
// which scripts/e2e/merge-order.sh adds up into the driver's deadline.
type mergeOrderCase struct {
	name, check string
	model       bool
	minutes     int
}

// mergeOrderCases is every case of the live proof, in the order the driver runs the cases a run
// selects: each case of c-merge-order, of c-guidance-order and of the root's c-explicit-order and
// c-order-grouping (TestExplicitOrderCasesCoverEveryCheckCase). A case with no model turn takes
// its minutes for its waits on Dispatch's reconcile and evaluator passes; read-gap adds the 16
// minutes the stand-in answers no read. Each case with a model turn runs its sessions 3 times at
// the head, and architect-order 3 times more on main's whole architect toolset. Without gateway
// refusals, one run took about 2.5 minutes for architect-order, 1 for fold-order and 3 for
// merger-waits. The full run with gateway refusals took 99 minutes for architect-order and 29 for
// merger-waits; the minutes leave room for those retries.
var mergeOrderCases = []mergeOrderCase{
	{name: "merge-order", check: "c-merge-order", minutes: 30},
	{name: "merge-completion", check: "c-merge-order", minutes: 30},
	{name: "remove-order", check: "c-merge-order", minutes: 20},
	{name: "read-gap", check: "c-merge-order", minutes: 45},
	{name: "architect-order", check: "c-guidance-order", model: true, minutes: 110},
	{name: "fold-order", check: "c-guidance-order", model: true, minutes: 25},
	{name: "merger-waits", check: "c-guidance-order", model: true, minutes: 40},
	{name: "three-pr-cycle", check: "c-explicit-order", minutes: 30},
	{name: "two-pr-cycle", check: "c-explicit-order", minutes: 25},
	{name: "chain", check: "c-explicit-order", minutes: 30},
	{name: "unread-predecessor", check: "c-explicit-order", minutes: 20},
	{name: "late-order", check: "c-explicit-order", minutes: 25},
	{name: "board-kept", check: "c-explicit-order", minutes: 25},
	{name: "shared-head-order", check: "c-order-grouping", minutes: 25},
	{name: "different-orders", check: "c-order-grouping", minutes: 25},
	{name: "shared-head-unread", check: "c-order-grouping", minutes: 20},
	{name: "stack-run-order", check: "c-order-grouping", minutes: 25},
	{name: "inside-run", check: "c-order-grouping", minutes: 25},
	{name: "unsatisfiable-head", check: "c-order-grouping", minutes: 20},
	{name: "queued-alias", check: "c-order-grouping", minutes: 25},
}

// selectedMergeOrderCases is the cases of mergeOrderCases that pattern, MERGE_ORDER_CASES, selects,
// in the order the driver runs them: pattern is a Go regular expression matched against each case's
// name unanchored, as the checks' runs anchor their own (`^(merge-order|…)$`), and an empty pattern
// selects every case. A pattern that does not compile, and one that selects no case, is an error
// that names it, so a selection that names nothing never reads as a run that passed.
func selectedMergeOrderCases(pattern string) ([]mergeOrderCase, error) {
	if pattern == "" {
		return slices.Clone(mergeOrderCases), nil
	}
	compiled, err := regexp.Compile(pattern)
	if err != nil {
		return nil, fmt.Errorf("MERGE_ORDER_CASES %q is no Go regular expression: %w", pattern, err)
	}
	var selected []mergeOrderCase
	for _, c := range mergeOrderCases {
		if compiled.MatchString(c.name) {
			selected = append(selected, c)
		}
	}
	if len(selected) == 0 {
		names := make([]string, len(mergeOrderCases))
		for i, c := range mergeOrderCases {
			names[i] = c.name
		}
		return nil, fmt.Errorf("MERGE_ORDER_CASES %q selects no case; the cases are %s", pattern, strings.Join(names, ", "))
	}
	return selected, nil
}

// mergeOrderCheckpoint is one case's checkpoint as the driver printed it: begun
// (`== order-<case>`), passed (`ok order-<case>`), or failed with the reason its line gave
// (`FAIL order-<case>: <reason>`).
type mergeOrderCheckpoint struct {
	passed  bool
	failure string
}

// mergeOrderCheckpoints reads the driver's output into each case's checkpoint, by case name. Only
// the lines of a case's own checkpoint count, `order-` and the name after the marker; a step's
// lines (`== <case>.<step>`, `ok <case>.<step> (<s>s)`) and every other line are passed over,
// whatever its length, and each line is read without its ending ("\n" or "\r\n"). A checkpoint
// begun and neither passed nor failed is present and not passed, with no reason: the run stopped
// inside it.
func mergeOrderCheckpoints(output []byte) map[string]mergeOrderCheckpoint {
	checkpoints := map[string]mergeOrderCheckpoint{}
	for raw := range bytes.Lines(output) {
		line := string(bytes.TrimRight(raw, "\r\n"))
		switch {
		case strings.HasPrefix(line, "== order-"):
			checkpoints[strings.TrimPrefix(line, "== order-")] = mergeOrderCheckpoint{}
		case strings.HasPrefix(line, "ok order-"):
			checkpoints[strings.TrimPrefix(line, "ok order-")] = mergeOrderCheckpoint{passed: true}
		case strings.HasPrefix(line, "FAIL order-"):
			name, reason, _ := strings.Cut(strings.TrimPrefix(line, "FAIL order-"), ": ")
			checkpoints[name] = mergeOrderCheckpoint{failure: reason}
		}
	}
	return checkpoints
}

// mergeOrderVerdict holds a run's checkpoints to the cases it selected: passed is each selected case
// whose checkpoint passed, in order, and failed one line for each other selected case, saying
// whether the run never reached it, stopped inside it, or failed it, and why.
func mergeOrderVerdict(selected []mergeOrderCase, checkpoints map[string]mergeOrderCheckpoint) (passed, failed []string) {
	for _, c := range selected {
		checkpoint, ran := checkpoints[c.name]
		switch {
		case !ran:
			failed = append(failed, fmt.Sprintf("order-%s: the run never reached it", c.name))
		case checkpoint.passed:
			passed = append(passed, c.name)
		case checkpoint.failure == "":
			failed = append(failed, fmt.Sprintf("order-%s: the run stopped inside it", c.name))
		default:
			failed = append(failed, fmt.Sprintf("order-%s: %s", c.name, checkpoint.failure))
		}
	}
	return passed, failed
}

// The checks' patterns select their cases in order, an empty pattern selects every case, and a
// pattern that names no case, or is no regular expression, is refused rather than run as a run of
// nothing.
func TestMergeOrderSelectedCases(t *testing.T) {
	t.Parallel()
	names := func(cases []mergeOrderCase) []string {
		var out []string
		for _, c := range cases {
			out = append(out, c.name)
		}
		return out
	}
	for _, row := range []struct {
		pattern string
		want    []string
	}{
		{"^(merge-order|merge-completion|remove-order|read-gap)$", []string{"merge-order", "merge-completion", "remove-order", "read-gap"}},
		{"^(architect-order|fold-order|merger-waits)$", []string{"architect-order", "fold-order", "merger-waits"}},
		{"^(read-gap|merge-order)$", []string{"merge-order", "read-gap"}},
		{"^merge-order$", []string{"merge-order"}},
		{"order", []string{"merge-order", "remove-order", "architect-order", "fold-order", "late-order", "shared-head-order", "different-orders", "stack-run-order"}},
		{"", names(mergeOrderCases)},
	} {
		got, err := selectedMergeOrderCases(row.pattern)
		if err != nil || !reflect.DeepEqual(names(got), row.want) {
			t.Errorf("selectedMergeOrderCases(%q) = %v, %v; want %v", row.pattern, names(got), err, row.want)
		}
	}
	got, err := selectedMergeOrderCases("^(architect-order|merge-order)$")
	if err != nil || len(got) != 2 || got[0].model || !got[1].model {
		t.Errorf("selectedMergeOrderCases names architect-order a model case and merge-order none: got %+v, %v", got, err)
	}
	for _, pattern := range []string{"^nothing$", "^(merge-order"} {
		if got, err := selectedMergeOrderCases(pattern); err == nil || !strings.Contains(err.Error(), strconv.Quote(pattern)) {
			t.Errorf("selectedMergeOrderCases(%q) = %v, %v; want a refusal naming the pattern", pattern, names(got), err)
		}
	}
}

// A run's checkpoints are read from the driver's own case lines: a pass, a failure with its reason,
// and one begun that the run stopped inside, with each step's lines passed over. The verdict names
// each selected case that did not pass, the one the run never reached among them. A line longer
// than a line scanner holds (bufio.Scanner's 4 MiB), such as a session's whole reply, and a line
// ended "\r\n" hide no checkpoint after them.
func TestMergeOrderCheckpoints(t *testing.T) {
	t.Parallel()
	output := strings.Join([]string{
		"== the-window-is-enforced",
		"ok the-window-is-enforced (40s)",
		"== order-merge-order",
		"== merge-order.start",
		"   a note",
		"ok merge-order.start (12s)",
		"ok order-merge-order",
		"== order-merge-completion",
		"== merge-completion.first-merge",
		"FAIL merge-completion.first-merge at released (3s)",
		"FAIL order-merge-completion: merge-completion.first-merge at released",
		"== order-remove-order",
		"checkpoint order-merge-order pass",
	}, "\n")
	got := mergeOrderCheckpoints([]byte(output))
	want := map[string]mergeOrderCheckpoint{
		"merge-order":      {passed: true},
		"merge-completion": {failure: "merge-completion.first-merge at released"},
		"remove-order":     {},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("mergeOrderCheckpoints = %#v, want %#v", got, want)
	}
	selected, err := selectedMergeOrderCases("^(merge-order|merge-completion|remove-order|read-gap)$")
	if err != nil {
		t.Fatal(err)
	}
	passed, failed := mergeOrderVerdict(selected, got)
	wantFailed := []string{
		"order-merge-completion: merge-completion.first-merge at released",
		"order-remove-order: the run stopped inside it",
		"order-read-gap: the run never reached it",
	}
	if !reflect.DeepEqual(passed, []string{"merge-order"}) || !reflect.DeepEqual(failed, wantFailed) {
		t.Fatalf("mergeOrderVerdict = %v, %v; want [merge-order], %v", passed, failed, wantFailed)
	}
	long := strings.Join([]string{"== order-merge-order", strings.Repeat("x", 5<<20), "ok order-merge-order\r", "== order-read-gap\r", ""}, "\n")
	if got, want := mergeOrderCheckpoints([]byte(long)), map[string]mergeOrderCheckpoint{"merge-order": {passed: true}, "read-gap": {}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("mergeOrderCheckpoints past a line of 5 MiB = %#v, want %#v", got, want)
	}
}

// The checks' cases: each check whose run selects cases of the live proof (the check table of
// scripts/e2e/README.md's merge-order.sh section), with every case its run selects. The driver
// must run each of them (mergeOrderLiveCases), and the test fails for one it does not run, and for
// a case of the driver that no check names.
//
// The negative control is a case left out of mergeOrderLiveCases: the test then names it and the
// check that runs it.
func TestExplicitOrderCasesCoverEveryCheckCase(t *testing.T) {
	t.Parallel()
	checks := []struct {
		check string
		cases []string
	}{
		{"c-merge-order", []string{"merge-order", "merge-completion", "remove-order", "read-gap"}},
		{"c-guidance-order", []string{"architect-order", "fold-order", "merger-waits"}},
		{"c-explicit-order", []string{"three-pr-cycle", "two-pr-cycle", "chain", "unread-predecessor", "late-order", "board-kept"}},
		{"c-order-grouping", []string{"shared-head-order", "different-orders", "shared-head-unread", "stack-run-order", "inside-run", "unsatisfiable-head", "queued-alias"}},
	}
	driven := mergeOrderDriverCases(t)
	var named []string
	for _, check := range checks {
		for _, name := range check.cases {
			named = append(named, name)
			if !slices.Contains(driven, name) {
				t.Errorf("%s runs the case %s, which the driver does not run: mergeOrderLiveCases in merge_order_live_test.go has no entry for it", check.check, name)
			}
			planned := slices.IndexFunc(mergeOrderCases, func(c mergeOrderCase) bool { return c.name == name })
			switch {
			case planned < 0:
				t.Errorf("%s runs the case %s, which mergeOrderCases does not plan, so no run selects it", check.check, name)
			case mergeOrderCases[planned].check != check.check:
				t.Errorf("mergeOrderCases plans %s under %s, and %s runs it", name, mergeOrderCases[planned].check, check.check)
			}
		}
	}
	for _, name := range driven {
		if !slices.Contains(named, name) {
			t.Errorf("the driver runs the case %s, which no check names", name)
		}
	}
	for _, c := range mergeOrderCases {
		if !slices.Contains(named, c.name) {
			t.Errorf("mergeOrderCases plans the case %s, which no check names", c.name)
		}
	}
}

// mergeOrderDriverCases is each case the driver runs: the key of each entry of mergeOrderLiveCases,
// the map literal merge_order_live_test.go declares, read from that file's source, since the
// driver carries the e2e build tag and this test does not. A key that is not a string literal
// fails the test, so no case is skipped for how it is spelled.
func mergeOrderDriverCases(t *testing.T) []string {
	t.Helper()
	const file = "merge_order_live_test.go"
	parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("read the driver's cases: %v", err)
	}
	var cases []string
	found := false
	ast.Inspect(parsed, func(node ast.Node) bool {
		spec, ok := node.(*ast.ValueSpec)
		if !ok || len(spec.Names) != 1 || spec.Names[0].Name != "mergeOrderLiveCases" || len(spec.Values) != 1 {
			return true
		}
		literal, ok := spec.Values[0].(*ast.CompositeLit)
		if !ok {
			t.Fatalf("%s declares mergeOrderLiveCases as a %T, want a map literal", file, spec.Values[0])
		}
		found = true
		for _, element := range literal.Elts {
			entry, ok := element.(*ast.KeyValueExpr)
			if !ok {
				t.Fatalf("an element of %s's mergeOrderLiveCases is a %T, want a key and a value", file, element)
			}
			key, ok := entry.Key.(*ast.BasicLit)
			if !ok || key.Kind != token.STRING {
				t.Fatalf("a key of %s's mergeOrderLiveCases is a %T, want a string literal", file, entry.Key)
			}
			name, err := strconv.Unquote(key.Value)
			if err != nil {
				t.Fatalf("a key of %s's mergeOrderLiveCases, %s: %v", file, key.Value, err)
			}
			cases = append(cases, name)
		}
		return false
	})
	if !found {
		t.Fatalf("%s declares no mergeOrderLiveCases", file)
	}
	return cases
}
