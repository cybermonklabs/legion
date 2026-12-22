package w3

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunsCoverTheArgumentEndsOfTheirGroups(t *testing.T) {
	file := filepath.Join(t.TempDir(), "runs.tsv")
	runs := "id\tgroup\titems\tcommit\tpackage\ttest\texpected\twhy\tresult\n" +
		"N1\t1/third;2/third\tall\tc1\tp\tTestGroup\tPASS\tshows it\t\n" +
		"N2\t1/third\tdeclaration=TestNamed\tc2\tp\tTestOther\tPASS\tshows it\t\n"
	if err := os.WriteFile(file, []byte(runs), 0o644); err != nil {
		t.Fatal(err)
	}
	read, err := ReadRuns(file)
	if err != nil {
		t.Fatal(err)
	}
	items := []Item{{ID: "a", Decl: "TestNamed"}, {ID: "b", Decl: "helper"}, {ID: "c", Decl: "TestNamed"}, {ID: "d", Decl: "TestNamed"}}
	table := Table{Rows: []Record{
		{"id": "a", "pr": "1", "group": "third", "end": "3"},
		{"id": "b", "pr": "1", "group": "third", "end": "3"},
		{"id": "c", "pr": "2", "group": "third", "end": "3"},
		{"id": "d", "pr": "1", "group": "third", "end": "1", "run": "N1"},
	}}
	counts := AssignRuns(nil, items, &table, read)
	for i, want := range []string{"N2", "N1", "N1", ""} {
		if got := table.Rows[i]["run"]; got != want {
			t.Errorf("item %s run = %q, want %q", table.Rows[i]["id"], got, want)
		}
	}
	if counts["N1"] != 2 || counts["N2"] != 1 {
		t.Errorf("counts = %v, want N1 2 and N2 1", counts)
	}

	bad := filepath.Join(t.TempDir(), "bad.tsv")
	if err := os.WriteFile(bad, []byte("id\tgroup\titems\trecord\twhy\nR1\t1/third\tall\tdispatch://INFRA-1/artifact/x-tar-gz\twhy\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadRuns(bad); err == nil {
		t.Fatal("accepted a recorded run that names no file in its artifact")
	}
}

func TestRowLinesGiveTheirTestAndOwedWait(t *testing.T) {
	line := "- rows-md 132 (pinned `rows-md@v90:136`), `api_test.go` (the rigs): this pull request; evidence owed (fix-at-cause-copy); `TestTheRigsStopTheWatchersOfTheStoresTheyOpen`"
	if got := rowTest(line); got != "api_test.go" {
		t.Errorf("rowTest = %q, want the code span after the pinned key", got)
	}
	if m := owedRE.FindStringSubmatch(line); m == nil || m[1] != "fix-at-cause-copy" {
		t.Errorf("owed wait = %v, want fix-at-cause-copy", m)
	}
	if got := rowTest("- found-rows 1756 (pinned `found-rows-archive-md@v18:1311`): R2's second end, `TestX`"); got != "" {
		t.Errorf("rowTest = %q for a line that names its test nowhere after its key", got)
	}
	generated := "## Ledger\n\n### Rows\n\n- 132 at `rows-md@v90:136`: `api_test.go`; end 1; evidence owed (the record).\n"
	if got := LedgerRowLines(generated)["132"]; got == "" {
		t.Error("the generated row line was not read")
	}
}

func TestRowEvidenceKeepsTheResultClauseAfterItsLink(t *testing.T) {
	for _, c := range []struct{ line, want string }{
		{"- found-rows 761 (pinned `found-rows-md@v1093:761`), `TestX`: R2's second end; evidence dispatch://INFRA-7852/comment/42fe; c-found-rows-md-761 pass 1bfec80d at 6a315487f1e9.",
			"dispatch://INFRA-7852/comment/42fe; c-found-rows-md-761 pass 1bfec80d at 6a315487f1e9"},
		{"- found-rows 761 (pinned `found-rows-md@v1093:761`), `TestX`: R2's second end; evidence dispatch://INFRA-7852/comment/42fe; c-found-rows-md-761 pass 39b2df4f at 8a640f1c4743 (spec v19 / Verification v24, approved at dispatch://INFRA-8446/comment/aba6 and dispatch://INFRA-8446/comment/fb6f).",
			"dispatch://INFRA-7852/comment/42fe; c-found-rows-md-761 pass 39b2df4f at 8a640f1c4743 (spec v19 / Verification v24, approved at dispatch://INFRA-8446/comment/aba6 and dispatch://INFRA-8446/comment/fb6f)"},
		{"- found-rows 1756 (pinned `found-rows-archive-md@v18:1311`), `TestY`: R2's second end, dispatch://INFRA-8446/comment/aa; evidence dispatch://INFRA-7852/comment/a920; State cell written.",
			"dispatch://INFRA-7852/comment/a920"},
		{"- rows-md 132 (pinned `rows-md@v90:136`), `api_test.go`: this pull request; evidence owed (fix-at-cause-copy)", ""},
		{"- found-rows 1541 (pinned `found-rows-md@v1075:438`), `TestZ`: standing `c-fix-at-cause` pass `9dc10a30-38d4-4e96-8ab1-fd24481c8e06`", ""},
	} {
		if got := rowEvidence(c.line); got != c.want {
			t.Errorf("rowEvidence(%q) = %q, want %q", c.line, got, c.want)
		}
	}
}

func TestASeparateFixNamesItsPullRequestHeadMergeAndControl(t *testing.T) {
	const result = "9dc10a30-38d4-4e96-8ab1-fd24481c8e06"
	line := "- found-rows 1541 (pinned `found-rows-md@v1075:438`), `TestZ`: R2’s first end, fixed in separate #8659 at its head `6805d34c41d97d8d287cd9685cda98187eb552cd`, merged as `f1efd2bcebb7`; standing `c-fix-at-cause` pass `" + result + "` (forced, base `ecd205863fe5f5778b4f87bb82027163b295f310`), linked by the State cell."
	want := "#8659 at 6805d34c41d9, merged f1efd2bcebb7; control c-fix-at-cause 9dc10a30 (forced, base ecd20586)"
	if got := separateFixEvidence(line, result); got != want {
		t.Errorf("separateFixEvidence = %q, want %q", got, want)
	}
	withoutBase := strings.Replace(line, " (forced, base `ecd205863fe5f5778b4f87bb82027163b295f310`)", "", 1)
	if got := separateFixEvidence(withoutBase, result); got != "c-fix-at-cause:"+result {
		t.Errorf("separateFixEvidence without the control's base = %q, want the bare result id", got)
	}
}
