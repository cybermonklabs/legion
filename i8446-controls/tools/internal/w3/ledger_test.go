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

func TestSpecTestLinesSayWhereTheHeadHasEachTest(t *testing.T) {
	carried := Table{Rows: []Record{
		{"pr": "5052", "file": "packages/envoy/cmd/listener/watcher_stop_test.go", "declaration": "TestRigs", "kind": "declaration", "group": "watcher-control", "end": "5", "link": "dispatch://INFRA-1/comment/a"},
		{"pr": "5701", "file": "packages/envoy/cmd/listener/too_large_route_test.go", "declaration": "TestRoute", "kind": "declaration", "group": "route-tests", "end": "1", "symbol": "packages/envoy/cmd/listener/api_test.go#TestCarried", "adapt_commit": "0541325980f7"},
	}}
	manifest := Table{Rows: []Record{{"id": "132", "test": "TestRigs"}}}
	for _, c := range []struct {
		test SpecTest
		want []string
	}{
		{SpecTest{"TestHere", "found", "packages/envoy/cmd/listener/api_test.go:3405 (module packages/envoy)"}, []string{"at the head", "`cmd/listener/api_test.go#TestHere`"}},
		{SpecTest{"TestRigs", "absent", "-"}, []string{"absent at the head", "end 5", "dispatch://INFRA-1/comment/a", "control `132`"}},
		{SpecTest{"TestRoute", "absent", "-"}, []string{"carried as `cmd/listener/api_test.go#TestCarried`", "adapted in `0541325980f7`"}},
		{SpecTest{"TestName", "absent", "-"}, []string{"no pull request of the table declares it"}},
	} {
		line := specTestLine(c.test, carried, manifest)
		for _, w := range c.want {
			if !strings.Contains(line, w) {
				t.Errorf("line for %s = %q, want it to hold %q", c.test.Name, line, w)
			}
		}
	}
}
