package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"testing"
)

// identifierTreeListPath is the pinned list of the owner tree tests that run on the tree a
// rehearsal image is built from and on B's tree, each by its package and -run selector, with the
// files of its case's path from its input to the stored value. Items maps each case Verification
// v18 (c-enforcement-production) names for those trees to the pinned test that runs it, and, where
// one test runs two, to the subtests of each. Copied names the files that the step
// (scripts/e2e/lib/owner-tree-tests.ts) copies from the head checkout into both trees: the pinned
// tests' files and their support, which B's tree and a tree with the enforcement merge reverted
// lack.
const identifierTreeListPath = "testdata/identifier-refusals/owner-tree-tests.json"

type identifierTreeListTest struct {
	Case    string   `json:"case"`
	Package string   `json:"package"`
	Test    string   `json:"test"`
	Run     string   `json:"run"`
	Path    []string `json:"path"`
}

// identifierTreeListItem maps one named case to its pinned test; Subtests, a pattern of the first
// level of the test's subtest names, says which of them run the case.
type identifierTreeListItem struct {
	Item     string `json:"item"`
	Package  string `json:"package"`
	Test     string `json:"test"`
	Subtests string `json:"subtests,omitempty"`
}

type identifierTreeList struct {
	Items  []identifierTreeListItem `json:"items"`
	Copied []string                 `json:"copied"`
	Tests  []identifierTreeListTest `json:"tests"`
}

func readIdentifierTreeList(file string) (identifierTreeList, error) {
	var list identifierTreeList
	raw, err := os.ReadFile(file)
	if err != nil {
		return list, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&list); err != nil {
		return list, fmt.Errorf("%s: %w", file, err)
	}
	return list, nil
}

// owns reports whether a dump's name is one of the test's: a test of a package writes its dumps
// under the package's last element (IDENTIFIER_TREE_DUMP_DIR of its run), by its own name.
func (e identifierTreeListTest) owns(name string) bool {
	prefix := path.Base(e.Package) + "/" + e.Test
	return name == prefix || strings.HasPrefix(name, prefix+"/")
}

func (l identifierTreeList) owner(name string) (identifierTreeListTest, bool) {
	for _, e := range l.Tests {
		if e.owns(name) {
			return e, true
		}
	}
	return identifierTreeListTest{}, false
}

// identifierTreeHistory is what the tree judge reads of a rehearsal's history (the recovery
// launcher's REHEARSAL_HISTORY): every first-parent commit after B up to the target main but the
// enforcement commit, each with the files it changed.
type identifierTreeHistory struct {
	BCommit     string `json:"b_commit"`
	ImageCommit string `json:"image_commit"`
	Changes     []struct {
		Commit string   `json:"commit"`
		Files  []string `json:"files"`
	} `json:"changes"`
}

// identifierTreePathChanges are the commits of the history that change a file of the test's path
// other than a test file: the commits the case is recorded with. A test file is not of the path,
// since the step runs the head's copies of the pinned tests' files on every tree.
func identifierTreePathChanges(test identifierTreeListTest, history identifierTreeHistory) []string {
	var commits []string
	for _, change := range history.Changes {
		if slices.ContainsFunc(change.Files, func(file string) bool {
			return !strings.HasSuffix(file, "_test.go") && slices.ContainsFunc(test.Path, func(prefix string) bool { return strings.HasPrefix(file, prefix) })
		}) {
			commits = append(commits, change.Commit)
		}
	}
	return commits
}

// identifierTreeRehearsalVerdict judges one owner tree test's dump on the rehearsal tree against
// B's dump of the same test. Where no commit after H changes the case's path, the rehearsal must
// equal B: each difference is Unexplained. Where commits do, its differences are Recorded with
// those commits. On either path each lone CR that B keeps and the rehearsal converts or replaces
// is a Kept protection.
type identifierTreeRehearsalVerdict struct {
	Changes     []string
	Kept        []string
	Unexplained []string
	Recorded    []string
}

func (v identifierTreeRehearsalVerdict) failed() bool {
	return len(v.Kept) > 0 || len(v.Unexplained) > 0
}

// identifierTreeRehearsalConfig is the owner comparison without what H's own judge takes as R4:
// the conversions, the window guard row's write or skip and the refusal guard's converting write.
// A rehearsal keeps none of them. Of the owner comparison's pair permissions it keeps only the
// search coverage inputs', whose parts each run mints.
func identifierTreeRehearsalConfig(test string, b, rehearsal identifierTreeSide) identifierTreeCompareConfig {
	cfg := identifierTreeOwnerConfig(test, b, rehearsal)
	owner := cfg.PairPermissions
	cfg.LoneCRColumns, cfg.TakeOut = nil, nil
	cfg.PairPermissions = func(table, leftKey string, left, right map[string]any) []r4TablePermission {
		if table != "search_coverage_issues" {
			return nil
		}
		return owner(table, leftKey, left, right)
	}
	return cfg
}

func judgeIdentifierTreeRehearsal(test string, b, rehearsal identifierTreeSide, changes []string, control bool) identifierTreeRehearsalVerdict {
	cfg := identifierTreeRehearsalConfig(test, b, rehearsal)
	cfg.Control = control
	res := compareIdentifierTreeDumps(b, rehearsal, cfg)
	v := identifierTreeRehearsalVerdict{Changes: changes, Kept: identifierTreeKeptProtections(b, rehearsal)}
	switch {
	case res.Equal:
	case len(changes) == 0:
		v.Unexplained = res.Differences
	default:
		v.Recorded = res.Differences
	}
	return v
}

func identifierTreeLoneCRCount(s string) int {
	n := 0
	for i := range len(s) {
		if s[i] == '\r' && (i+1 == len(s) || s[i+1] != '\n') {
			n++
		}
	}
	return n
}

// identifierTreeLoneCRStrings walks a decoded JSON value and calls found with each string that
// holds a lone CR.
func identifierTreeLoneCRStrings(value any, found func(string)) {
	switch v := value.(type) {
	case string:
		if r4StringHoldsLoneCR(v) {
			found(v)
		}
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(v)) {
			identifierTreeLoneCRStrings(v[key], found)
		}
	case []any:
		for _, item := range v {
			identifierTreeLoneCRStrings(item, found)
		}
	}
}

// identifierTreeLoneCRValues is every string of a side that holds a lone CR, by where it is held:
// "table.column" for the dump's rows, at any depth of a JSON column, and github_requests.body for
// what the code sent the stand-ins.
func identifierTreeLoneCRValues(side identifierTreeSide) map[string][]string {
	out := map[string][]string{}
	for table, dumped := range side.Dump.Tables {
		for _, raw := range dumped.Rows {
			decoded, _ := decodeStrictJSON(raw)
			row, _ := decoded.(map[string]any)
			for column, value := range row {
				identifierTreeLoneCRStrings(value, func(s string) { out[table+"."+column] = append(out[table+"."+column], s) })
			}
		}
	}
	where := identifierTreeRequestsTable + ".body"
	for _, exchange := range side.Requests {
		if decoded, err := decodeStrictJSON(exchange.Body); err == nil {
			identifierTreeLoneCRStrings(decoded, func(s string) { out[where] = append(out[where], s) })
		} else if r4StringHoldsLoneCR(string(exchange.Body)) {
			out[where] = append(out[where], string(exchange.Body))
		}
	}
	return out
}

// identifierTreeKeptProtections names each place where the rehearsal holds fewer lone CRs than B,
// with a value of B's that the rehearsal does not hold: a conversion or a replacement of a lone CR
// B keeps, which line 11 of Verification v18 counts as a kept protection.
func identifierTreeKeptProtections(b, rehearsal identifierTreeSide) []string {
	held, got := identifierTreeLoneCRValues(b), identifierTreeLoneCRValues(rehearsal)
	var kept []string
	for _, where := range slices.Sorted(maps.Keys(held)) {
		count := func(values []string) int {
			n := 0
			for _, s := range values {
				n += identifierTreeLoneCRCount(s)
			}
			return n
		}
		bCount, rCount := count(held[where]), count(got[where])
		if rCount >= bCount {
			continue
		}
		left := slices.Clone(got[where])
		missing := ""
		for _, s := range held[where] {
			if i := slices.Index(left, s); i >= 0 {
				left = slices.Delete(left, i, i+1)
				continue
			}
			missing = s
			break
		}
		kept = append(kept, fmt.Sprintf("kept protection at %s: B holds %d lone CRs there and the rehearsal %d, so the rehearsal converts or replaces a lone CR B keeps, as in B's %q",
			where, bCount, rCount, missing))
	}
	return kept
}

// identifierTreeControlCommit is the commit a control records for a case's path, as the history
// of a later commit that changed it would.
const identifierTreeControlCommit = "0000000000000000000000000000000000c0ffee"

// identifierTreeRehearsalControl is a change of the rehearsal side of a pair the rehearsal judge
// passes, judged with changes as the commits recorded for the case, and what the verdict must say.
type identifierTreeRehearsalControl struct {
	name    string
	changes []string
	apply   func(b, rehearsal *identifierTreeSide) bool
	want    func(v identifierTreeRehearsalVerdict) error
}

func identifierTreeWantKept(v identifierTreeRehearsalVerdict) error {
	if !v.failed() || !slices.ContainsFunc(v.Kept, func(k string) bool { return strings.HasPrefix(k, "kept protection at ") }) {
		return fmt.Errorf("no kept protection named: %+v", v)
	}
	return nil
}

var identifierTreeRehearsalControls = []identifierTreeRehearsalControl{
	{
		name:  "a lone CR B keeps converted where no commit after H changed the path",
		apply: identifierTreeRehearsalConvert,
		want:  identifierTreeWantKept,
	},
	{
		name:    "a lone CR B keeps converted where a recorded commit changed the path",
		changes: []string{identifierTreeControlCommit},
		apply:   identifierTreeRehearsalConvert,
		want:    identifierTreeWantKept,
	},
	{
		name:  "a difference where no commit after H changed the path",
		apply: identifierTreeChangeRow,
		want: func(v identifierTreeRehearsalVerdict) error {
			if !v.failed() || len(v.Kept) > 0 || !slices.ContainsFunc(v.Unexplained, func(d string) bool { return strings.Contains(d, "value mismatch") }) {
				return fmt.Errorf("the difference failed as no unexplained value mismatch: %+v", v)
			}
			return nil
		},
	},
	{
		name:    "a difference where a recorded commit changed the path",
		changes: []string{identifierTreeControlCommit},
		apply:   identifierTreeChangeRow,
		want: func(v identifierTreeRehearsalVerdict) error {
			if v.failed() || !slices.ContainsFunc(v.Recorded, func(d string) bool { return strings.Contains(d, "value mismatch") }) {
				return fmt.Errorf("the difference was not recorded with the commit alone: %+v", v)
			}
			return nil
		},
	},
}

// identifierTreeRehearsalConvert writes, in the rehearsal's first value of the eight owner columns
// that holds a lone CR, each lone CR as a line feed, as H's owner does.
func identifierTreeRehearsalConvert(_, rehearsal *identifierTreeSide) bool {
	for _, store := range identifierTreeOwnerLoneCRColumns {
		table, column, _ := strings.Cut(store, ".")
		if identifierTreeEditRows(rehearsal, table, func(rows []map[string]any) ([]map[string]any, bool) {
			for _, row := range rows {
				if converted, ok := identifierTreeConvertFirst(row[column]); ok {
					row[column] = converted
					return rows, true
				}
			}
			return rows, false
		}) {
			return true
		}
	}
	return false
}

// identifierTreeConvertFirst converts the first string of a decoded JSON value that holds a lone CR.
func identifierTreeConvertFirst(value any) (any, bool) {
	switch v := value.(type) {
	case string:
		if r4StringHoldsLoneCR(v) {
			return r4StringLoneCRToLF(v), true
		}
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(v)) {
			if converted, ok := identifierTreeConvertFirst(v[key]); ok {
				v[key] = converted
				return v, true
			}
		}
	case []any:
		for i, item := range v {
			if converted, ok := identifierTreeConvertFirst(item); ok {
				v[i] = converted
				return v, true
			}
		}
	}
	return value, false
}

// runIdentifierTreeRehearsalControls runs each rehearsal control, as a subtest, on the first pair
// of names, in their order, that the judge passes with no commit recorded and that holds what the
// control changes. A control no such pair can take is a failure.
func runIdentifierTreeRehearsalControls(t *testing.T, names []string, pair func(name string) ([2]identifierTreeSide, error)) {
	t.Helper()
	for _, control := range identifierTreeRehearsalControls {
		t.Run(control.name, func(t *testing.T) {
			t.Parallel()
			for _, name := range names {
				sides, err := pair(name)
				if err != nil {
					continue
				}
				if v := judgeIdentifierTreeRehearsal(name, sides[0], sides[1], nil, false); v.failed() || len(v.Recorded) > 0 {
					continue
				}
				b, rehearsal := sides[0], sides[1]
				if !control.apply(&b, &rehearsal) {
					continue
				}
				v := judgeIdentifierTreeRehearsal(name, b, rehearsal, control.changes, true)
				t.Logf("control on %s with commits %v: kept=%q unexplained=%q recorded=%q", name, control.changes, v.Kept, v.Unexplained, v.Recorded)
				if err := control.want(v); err != nil {
					t.Fatalf("on %s: %v", name, err)
				}
				return
			}
			t.Fatal("no dump pair the rehearsal judge passes holds what the control changes")
		})
	}
}

// The rehearsal judge passes a rehearsal that equals B, fails a rehearsal that keeps H's
// conversion, the window guard row's skip or the refusal guard's converting write as kept
// protections, and each of its controls holds on dumps written here, so they need no owner test's
// run.
func TestIdentifierTreeRehearsalJudgeControls(t *testing.T) {
	t.Parallel()
	pairs := identifierTreeSyntheticPairs(t)
	asRehearsal := func(side identifierTreeSide) identifierTreeSide {
		side.Role = "rehearsal"
		return side
	}
	same := map[string][2]identifierTreeSide{}
	for name, sides := range pairs {
		same[name] = [2]identifierTreeSide{sides[0], asRehearsal(sides[0])}
		if v := judgeIdentifierTreeRehearsal(name, sides[0], asRehearsal(sides[0]), nil, false); v.failed() || len(v.Recorded) > 0 {
			t.Fatalf("a rehearsal equal to B on %s was not passed: %+v", name, v)
		}
	}
	// The synthetic pairs whose H side converts a lone CR B keeps: its stored reason, the window
	// guard row's skip of B's write of GitHub's lone CR, and the refusal guard's converting write.
	for _, name := range []string{"synthetic/owner-rows", "synthetic/TestWindowReconcileRecordsAndLogsEachUnreadCause" + identifierTreeGuardSkipRow, identifierTreeSyntheticRefusalGuard} {
		sides, ok := pairs[name]
		if !ok {
			t.Fatalf("identifierTreeSyntheticPairs holds no pair %s", name)
		}
		v := judgeIdentifierTreeRehearsal(name, sides[0], asRehearsal(sides[1]), nil, false)
		t.Logf("H's dumps as the rehearsal's on %s: kept=%q", name, v.Kept)
		if err := identifierTreeWantKept(v); err != nil {
			t.Fatalf("H's dumps as the rehearsal's on %s: %v", name, err)
		}
	}
	names := slices.Sorted(maps.Keys(same))
	runIdentifierTreeRehearsalControls(t, names, func(name string) ([2]identifierTreeSide, error) { return same[name], nil })

	t.Run("a change of a case's path", func(t *testing.T) {
		test := identifierTreeListTest{Package: "internal/dispatch/mergebot/mergebotstore", Test: "TestRefuseMerge", Path: []string{"packages/envoy/internal/dispatch/mergebot/"}}
		var history identifierTreeHistory
		if err := json.Unmarshal([]byte(`{"changes": [
			{"commit": "a1", "files": ["packages/envoy/internal/dispatch/mergebot/mergebotstore/landing.go"]},
			{"commit": "a2", "files": ["packages/envoy/internal/dispatch/mergebot/mergebotstore/lone_cr_test.go"]},
			{"commit": "a3", "files": ["packages/envoy/internal/dispatch/delivery/store.go"]}
		]}`), &history); err != nil {
			t.Fatal(err)
		}
		if got := identifierTreePathChanges(test, history); !slices.Equal(got, []string{"a1"}) {
			t.Fatalf("the commits of the path are %v, want [a1]: a test file or a file off the path counted", got)
		}
		if !test.owns("mergebotstore/TestRefuseMerge/sub") || test.owns("mergebotstore/TestRefuseMergeOther") || test.owns("mergebot/TestRefuseMerge") {
			t.Fatal("a dump's name was matched to a test of another name or package")
		}
	})
}
