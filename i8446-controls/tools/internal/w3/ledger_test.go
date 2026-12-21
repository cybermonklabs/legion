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

func TestTheLedgerNamesOnlyTheGroupsTheHeadDoesNotHoldExactly(t *testing.T) {
	carried := Table{Rows: []Record{
		{"pr": "5701", "group": "imports-held", "end": "1", "mode": "exact", "file": "packages/envoy/internal/bus/a_test.go", "hunk": "1"},
		{"pr": "5052", "group": "watchers", "end": "1", "mode": "exact", "file": "packages/envoy/cmd/listener/b_test.go", "hunk": "1"},
		{"pr": "5052", "group": "watchers", "end": "1", "mode": "adapted", "adapt_commit": "6f399ccfdcae", "file": "packages/envoy/cmd/listener/b_test.go", "hunk": "2"},
		{"pr": "5200", "group": "relay", "end": "3", "file": "packages/envoy/cmd/listener/c_test.go", "hunk": "1"},
	}}
	ledger, err := GenerateLedger(carried, Table{}, Table{}, Table{}, nil, "")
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
