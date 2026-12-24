package w3

import (
	"strings"
	"testing"
)

func TestSpliceKeepsTheSubsectionsTheLedgerDoesNotWrite(t *testing.T) {
	body := "intro\n## Ledger\n\n### Rows (by hand)\n\n- old row\n\n### Labels for the CI clause\n\nlabels\n## After\nend\n"
	out, err := SpliceLedger(body, "## Ledger\n\n### Rows\n\n- new row\n")
	if err != nil {
		t.Fatal(err)
	}
	want := "intro\n## Ledger\n\n### Rows\n\n- new row\n\n### Labels for the CI clause\n\nlabels\n\n## After\nend\n"
	if out != want {
		t.Fatalf("spliced body =\n%q\nwant\n%q", out, want)
	}
}

func TestARowLineKeepsItsClausesAboutATestMainDeletedARevertedBaseAndItsControlsTrees(t *testing.T) {
	own := "`main` deleted the test itself in `ff1c3cc0d88d` (#11224), its cover `TestCover` kept here"
	cover := "stops include those of `TestCover`, the cover of the test `main` deleted in `ff1c3cc0d88d`"
	reverted := "base reverts #8659's one probe subscription through the overlay; head-base tag `preserve/INFRA-8446/1541-head-base-8a640f1c4743` (`5cf19e417d6d`, this head with #8659's one probe subscription reverted)"
	trees := "base `0d72f312b1dd` (the merge base `e6d6f70756c3` with the restart marks recorded after the unlock); head-base `41dfbbf9ba27` (this head with the same)"
	rows := Table{Rows: []Record{
		{"id": "950", "pinned_key": "a@v1:1", "test": "TestGone", "end": "2", "evidence": "dispatch://X/comment/1", "ledger_text": "- found-rows 950 (pinned `a@v1:1`), `TestGone`: R2's second end; evidence dispatch://X/comment/1; " + own + "."},
		{"id": "132", "pinned_key": "b@v1:2", "test": "api_test.go", "end": "1", "owed": "true", "wait": "fix-at-cause-copy", "ledger_text": "- rows-md 132 (pinned `b@v1:2`), `api_test.go`: this pull request, step 5, whose " + cover + "; evidence owed (fix-at-cause-copy)."},
		{"id": "1541", "pinned_key": "d@v1:4", "test": "TestProbe", "end": "1", "owed": "true", "wait": "fix-at-cause-copy", "control": "1541", "base_role": "merge-base", "base_commit": "da8195dfbdc7", "ledger_text": "- found-rows 1541 (pinned `d@v1:4`), `TestProbe`: #8659 (`f1efd2bcebb7`), opened again by #8627's change; evidence owed (fix-at-cause-copy). Control 1541, base = merge base `da8195dfbdc7`; " + reverted + "."},
		{"id": "1755", "pinned_key": "e@v1:5", "test": "TestLane", "end": "1", "owed": "true", "wait": "fix-at-cause-copy", "control": "1755-restart-mark", "ledger_text": "- found-rows 1755 (pinned `e@v1:5`), `TestLane`: #9030 (`bbc93746643c`); ended again by this pull request's control 1755-restart-mark, " + trees + "; evidence owed (fix-at-cause-copy)."},
		{"id": "761", "pinned_key": "c@v1:3", "test": "TestKept", "end": "2", "evidence": "dispatch://X/comment/2", "ledger_text": "- found-rows 761 (pinned `c@v1:3`), `TestKept`: R2's second end; `main` keeps the test."},
	}}
	ledger, err := GenerateLedger(Table{}, rows, Table{}, Table{}, nil, "", LedgerExtra{})
	if err != nil {
		t.Fatal(err)
	}
	lines := LedgerRowLines(ledger)
	for id, clause := range map[string]string{"950": own, "132": cover, "1541": "base merge-base `da8195dfbdc7`; " + reverted, "1755": "control `1755-restart-mark`; " + trees} {
		if !strings.Contains(lines[id], "; "+clause) {
			t.Errorf("row %s's line = %q, want it to keep %q", id, lines[id], clause)
		}
	}
	if strings.Contains(lines["761"], "deleted") || strings.Contains(lines["761"], "reverts") {
		t.Errorf("row 761's line = %q, want no clause about a deletion or a reverted base", lines["761"])
	}
}

func TestTheLedgerNamesOnlyTheGroupsTheHeadDoesNotHoldExactly(t *testing.T) {
	carried := Table{Rows: []Record{
		{"pr": "5701", "group": "imports-held", "end": "1", "mode": "exact", "file": "packages/envoy/internal/bus/a_test.go", "hunk": "1"},
		{"pr": "5052", "group": "watchers", "end": "1", "mode": "exact", "file": "packages/envoy/cmd/listener/b_test.go", "hunk": "1"},
		{"pr": "5052", "group": "watchers", "end": "1", "mode": "adapted", "adapt_commit": "6f399ccfdcae", "file": "packages/envoy/cmd/listener/b_test.go", "hunk": "2"},
		{"pr": "5200", "group": "relay", "end": "3", "file": "packages/envoy/cmd/listener/c_test.go", "hunk": "1"},
	}}
	ledger, err := GenerateLedger(carried, Table{}, Table{}, Table{}, nil, "", LedgerExtra{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(ledger, "#5701/imports-held") {
		t.Errorf("the ledger names a group the head holds exactly:\n%s", ledger)
	}
	for _, group := range []string{"#5052/watchers, 2 items", "#5200/relay, 1 items"} {
		if !strings.Contains(ledger, group) {
			t.Errorf("the ledger lacks %q:\n%s", group, ledger)
		}
	}
}

func TestAGroupWithAHunkEndedLineByLineGivesThatHunksEndsOnceAndLinksTheCommentThere(t *testing.T) {
	const link = "dispatch://INFRA-8446/comment/ranges"
	defer func(old string) { refusedCommentsEnd = old }(refusedCommentsEnd)
	refusedCommentsEnd = link
	file := "packages/envoy/cmd/listener/s_test.go"
	carried := Table{Rows: []Record{
		{"pr": "5200", "group": "reforge", "end": "1", "mode": "adapted", "adapt_commit": "1afc6b27bb61", "kind": "stmt", "file": file, "hunk": "3"},
		{"pr": "5200", "group": "reforge", "end": "5", "link": link, "kind": "comment", "file": file, "hunk": "3"},
		{"pr": "5200", "group": "reforge", "end": "1", "mode": "adapted", "adapt_commit": "1afc6b27bb61", "kind": "stmt", "file": file, "hunk": "2"},
		{"pr": "5200", "group": "waits", "end": "3", "kind": "stmt", "main_commit": "5a468c2c944f", "link": "dispatch://INFRA-8446/comment/waits", "file": file, "hunk": "3"},
		{"pr": "5200", "group": "waits", "end": "3", "kind": "stmt", "main_commit": "5a468c2c944f", "link": "dispatch://INFRA-8446/comment/waits", "file": file, "hunk": "9"},
	}}
	if _, err := GenerateLedger(carried, Table{}, Table{}, Table{}, nil, "", LedgerExtra{}); err == nil {
		t.Fatal("a ledger with a hunk ended line by line and no cleanup commit was written")
	}
	ledger, err := GenerateLedger(carried, Table{}, Table{}, Table{}, nil, "", LedgerExtra{CleanupCommit: "0123456789abcdef"})
	if err != nil {
		t.Fatal(err)
	}
	clause := "hunks ended line by line in " + link + ": `s_test.go` 3 (ends 1, 3, 5); end-1 ranges adapted by the comment cleanup `0123456789ab`"
	for _, group := range []string{"#5200/reforge", "#5200/waits"} {
		line := ""
		for _, l := range strings.Split(ledger, "\n") {
			if strings.HasPrefix(l, "- "+group+",") {
				line = l
			}
		}
		if !strings.Contains(line, clause) || strings.Count(line, link) != 1 {
			t.Errorf("%s's line = %q, want %q once, with the comment linked once", group, line, clause)
		}
	}
}

func TestARowWhoseCIClauseIsOwedIsMarkedOwedAndNotEnded(t *testing.T) {
	rows := Table{Rows: []Record{
		{"id": "584", "pinned_key": "found-rows-md@v1:1", "test": "TestHeld", "end": "1"},
		{"id": "274", "pinned_key": "rows-md@v1:2", "test": "TestRead", "end": "1"},
		{"id": "761", "pinned_key": "found-rows-md@v1:3", "test": "TestKept", "end": "2", "fix_prs": "#10101", "fix_commits": "30d63e1a384e"},
	}}
	why := "left out of the final head's run by its timeout"
	ledger, err := GenerateLedger(Table{}, rows, Table{}, Table{}, nil, "", LedgerExtra{CIOwed: map[string]string{"584": why, "761": why}})
	if err != nil {
		t.Fatal(err)
	}
	lines := LedgerRowLines(ledger)
	if !strings.Contains(lines["584"], "; owed, not ended: "+why) || strings.Contains(lines["584"], "end 1") {
		t.Errorf("row 584's line = %q, want it owed and not ended", lines["584"])
	}
	if !strings.Contains(lines["274"], "; end 1") {
		t.Errorf("row 274's line = %q, want end 1", lines["274"])
	}
	if !strings.Contains(lines["761"], "; end 2") || strings.Contains(lines["761"], "owed, not ended") {
		t.Errorf("row 761's line = %q, want end 2: only a row this pull request ends is owed", lines["761"])
	}
}

func TestTheLedgerKeepsTheStateCellOfEachRowItEnds(t *testing.T) {
	cell := "merged <YYYY-MM-DD> (`<merge commit, 12>`): fixed in #10646"
	rows := Table{Rows: []Record{
		{"id": "584", "pinned_key": "found-rows-md@v1:1", "test": "TestHeld", "end": "1", "state_document": "found-rows-md", "state_key": "found-rows-md@v1:1", "cell_text": cell},
		{"id": "761", "pinned_key": "found-rows-md@v1:2", "test": "TestKept", "end": "2", "state_document": "found-rows-md", "state_key": "found-rows-md@v1:2", "cell_text": "kept"},
	}}
	ledger, err := GenerateLedger(Table{}, rows, Table{}, Table{}, nil, "dispatch://X/artifact/evidence", LedgerExtra{})
	if err != nil {
		t.Fatal(err)
	}
	want := "- found-rows-md, `found-rows-md@v1:1`: " + cell + "\n"
	if !strings.Contains(ledger, want) {
		t.Fatalf("the body lacks the row's document, key and State cell:\n%s", ledger)
	}
	if strings.Contains(ledger, "- found-rows-md, `found-rows-md@v1:2`: kept") {
		t.Fatalf("the body proposes a State cell for a row ended elsewhere:\n%s", ledger)
	}
}

func TestTheLedgerLinksEachCommentOnceAfterTheRowsAndNamesItAfter(t *testing.T) {
	other := "dispatch://INFRA-8446/comment/1698bca5-b449-4dfc-b4ec-8259029cb073"
	tail := "\n### Hunk groups\n\n- a; " + Ruling8530 + ", " + other + ".\n- b; " + Ruling8530 + ".\n### Review findings\n\n- c; " + Ruling8530 + "; " + other + ".\n"
	got := nameRepeatedLinks("## Ledger\n\n### Rows\n\n- 1 at `x`: `T`; end 2.\n" + tail)
	if strings.Count(got, Ruling8530) != 1 || strings.Count(got, Ruling8530Name) != 2 || !strings.Contains(got, "- a; "+Ruling8530+", "+other+".") || !strings.Contains(got, "- c; "+Ruling8530Name+"; comment 1698bca5.") {
		t.Fatalf("a comment is not linked once, at its first group, and named after:\n%s", got)
	}
	row := "- 1 at `x`: `T`; end 2; evidence " + Ruling8530 + ".\n"
	got = nameRepeatedLinks("## Ledger\n\n### Rows\n\n" + row + tail)
	if !strings.Contains(got, row) || strings.Count(got, Ruling8530) != 1 {
		t.Fatalf("a row's evidence link changed, or a later section links the ruling again:\n%s", got)
	}
	cell := "- rows-md, `rows-md@v1:1`: merged; " + other + ".\n"
	got = nameRepeatedLinks("## Ledger\n\n### Rows\n\n" + row + tail + "\n### State cells of the rows this pull request ends\n\n" + cell)
	if !strings.Contains(got, cell) {
		t.Fatalf("a State cell's link was named, so the cell is no longer its text:\n%s", got)
	}
}

func TestSpecTestSectionSaysWhereTheHeadHasEachTest(t *testing.T) {
	carried := Table{Rows: []Record{
		{"pr": "5052", "file": "packages/envoy/cmd/listener/watcher_stop_test.go", "declaration": "TestRigs", "kind": "declaration", "group": "watcher-control", "end": "5", "link": "dispatch://INFRA-1/comment/a"},
		{"pr": "5701", "file": "packages/envoy/cmd/listener/too_large_route_test.go", "declaration": "TestRoute", "kind": "declaration", "group": "route-tests", "end": "1", "symbol": "packages/envoy/cmd/listener/api_test.go#TestCarried", "adapt_commit": "0541325980f7"},
	}}
	manifest := Table{Rows: []Record{{"id": "132", "test": "TestRigs"}}}
	section := specTestSection([]SpecTest{
		{"TestHere", "found", "packages/envoy/cmd/listener/api_test.go:3405 (module packages/envoy)"},
		{"TestRigs", "absent", "-"},
		{"TestAlso", "found", "packages/envoy/internal/bus/nats_test.go:10 (module packages/envoy)"},
		{"TestRoute", "absent", "-"},
		{"TestName", "absent", "-"},
	}, carried, manifest)
	lines := strings.Split(strings.TrimSuffix(section, "\n"), "\n")
	want := [][]string{
		{"- At the head", "`TestHere`, `TestAlso`."},
		{"- `TestRigs`: absent at the head", "end 5", "dispatch://INFRA-1/comment/a", "control `132`"},
		{"- `TestRoute`: absent at the head", "carried as `cmd/listener/api_test.go#TestCarried`", "adapted in `0541325980f7`"},
		{"- `TestName`: absent at the head", "no pull request of the table declares it"},
	}
	if len(lines) != len(want) {
		t.Fatalf("section has %d lines, want %d:\n%s", len(lines), len(want), section)
	}
	for i, parts := range want {
		for _, w := range parts {
			if !strings.Contains(lines[i], w) {
				t.Errorf("line %d = %q, want it to hold %q", i+1, lines[i], w)
			}
		}
	}
}
