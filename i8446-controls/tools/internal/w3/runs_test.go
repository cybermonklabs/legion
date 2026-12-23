package w3

import (
	"os"
	"path/filepath"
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

func TestRowsReadMainFixesAndTheSeparateCarry(t *testing.T) {
	const head = "596cf88c2ede5cd389a16a24c76fbee82322b1ba"
	body := "## Ledger\n\n### Rows (spec v36)\n\n" +
		"- rows-md 126 (pinned `rows-md@v112:126`), `TestA`: R2's second end for two parts, fixed on `main` by #4475 (merge commit `d1639be3c4ab`) and fixed on `main` by #4343 (merge commit `109477b48717`); evidence owed (evidence-after-merge); earlier control record cited, none owed: dispatch://INFRA-7852/comment/f6ca.\n" +
		"- found-rows-2-md 24 (pinned `found-rows-2-md@v22:24`), `TestB`: carried, not ended, by this issue's separate pull request https://github.com/cybermonklabs/legion/pull/11600 at its current head `" + head + "`.\n" +
		"- found-rows 761 (pinned `found-rows-md@v1093:761`), `TestC`: R2's second end, fixed on `main` by #10101, landed by #10180 (merge commit `30d63e1a384e`); evidence owed (evidence-after-merge).\n"
	rows, err := (&Importer{}).Rows(body)
	if err != nil {
		t.Fatal(err)
	}
	got := indexRecords(rows)
	if r := got["126"]; r["end"] != "2" || r["fix_prs"] != "#4475;#4343" || r["fix_commits"] != "d1639be3c4ab;109477b48717" || r["evidence"] != "" || r["wait"] != "evidence-after-merge" {
		t.Errorf("row 126 = end %q, prs %q, commits %q, evidence %q, wait %q", r["end"], r["fix_prs"], r["fix_commits"], r["evidence"], r["wait"])
	}
	if r := got["24"]; r["end"] != CarriedSeparate || r["pinned_key"] != "found-rows-2-md@v22:24" || r["fix_commits"] != head || r["evidence"] != "https://github.com/cybermonklabs/legion/pull/11600 at its head `596cf88c2ede`" {
		t.Errorf("row 24 = end %q, pin %q, commits %q, evidence %q", r["end"], r["pinned_key"], r["fix_commits"], r["evidence"])
	}
	if r := got["761"]; r["end"] != "2" || r["fix_prs"] != "#10101, landed by #10180" || r["fix_commits"] != "30d63e1a384e" {
		t.Errorf("row 761 = end %q, prs %q, commits %q", r["end"], r["fix_prs"], r["fix_commits"])
	}
}
