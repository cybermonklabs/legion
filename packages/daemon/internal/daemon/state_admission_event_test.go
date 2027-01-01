package daemon

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestAnAdmissionStateEventNamesNoIssue(t *testing.T) {
	block := json.RawMessage(`{"cap":2,"active":["LEGION-208"],"held":[{"issue":"LEGION-209","reason":"design_gate","heldBy":["LEGION-208"]}]}`)
	for _, issue := range []string{"LEGION", "LEGION-208"} {
		row, err := record.NewOutboxRow(issue, record.StateAdmission{Project: "LEGION", Run: stateTestRun, Admission: block}, time.Now())
		if err != nil {
			t.Fatalf("queue the admission block on the row of %s: %v", issue, err)
		}
		row.ID, row.StateSeq = 7, 42
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode the admission row of %s: %v", issue, err)
		}
		encoded, project, run, err := stateEventOf(row, payload)
		if err != nil {
			t.Fatalf("encode the admission event of the row of %s: %v", issue, err)
		}
		if project != "LEGION" || run != stateTestRun {
			t.Fatalf("the admission event of the row of %s is published for project %q, run %q; want LEGION, %s", issue, project, run, stateTestRun)
		}
		var members map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &members); err != nil {
			t.Fatalf("decode the admission event %s: %v", encoded, err)
		}
		if named, ok := members["issue"]; ok {
			t.Fatalf("the admission event of the row of %s names the issue %s: %s; the contract refuses an admission event that names an issue", issue, named, encoded)
		}
		if got := slices.Sorted(maps.Keys(members)); !slices.Equal(got, []string{"admission", "kind", "seq"}) {
			t.Fatalf("the admission event of the row of %s carries the members %v: %s; want seq, kind and admission alone", issue, got, encoded)
		}
		if string(members["kind"]) != `"admission"` || string(members["seq"]) != "42" {
			t.Fatalf("the admission event of the row of %s is %s; want kind admission at sequence 42", issue, encoded)
		}
		var want bytes.Buffer
		if err := json.Compact(&want, block); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(members["admission"], want.Bytes()) {
			t.Fatalf("the admission event of the row of %s carries the block %s; want %s as queued", issue, members["admission"], want.Bytes())
		}
	}
}
