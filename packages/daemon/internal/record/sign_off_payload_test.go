package record

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// signOffRefusal is the validation's words for a supervise row marked as the merger's start after
// the owner's sign-off (SuperviseRequest.AfterSignOff) that is no start of the merger in merging
// carrying a task.
const signOffRefusal = "is marked as the merger's start after the owner's sign-off; only a start of the merger in merging that carries a task is marked so"

// The mark of the owner's sign-off rides on the merger's start in merging alone, the start the
// move into merging owes after the sign-off (dispatch://INFRA-8036 R1): the outbox marks the
// claim a row carrying it starts, and its launch waits in the wake pacing's first queue. A row
// that carries the mark and is anything else — another role's start, the merger's start of
// another phase, a start with no task, another op — is refused before it is queued and refused
// again where a stored row is decoded, so no other start can take the first queue by it. The
// merger's start that carries it is queued and decodes as it was written.
func TestOnlyTheMergersStartInMergingCarriesTheSignOffMark(t *testing.T) {
	now := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	marked := SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleMerger, Generation: 3, Phase: phase.Merging,
		Task: "Merge LEGION-208.", Entry: 4, AfterSignOff: true}
	row, err := NewOutboxRow("LEGION-208", marked, now)
	if err != nil {
		t.Fatalf("NewOutboxRow of the merger's start after the sign-off = %v, want it queued", err)
	}
	if got, err := DecodeOutboxPayload(row); err != nil || !reflect.DeepEqual(got, marked) {
		t.Fatalf("the merger's start after the sign-off decodes as %#v, %v; want %#v", got, err, marked)
	}
	for _, tc := range []struct {
		name    string
		payload SuperviseRequest
	}{
		{name: "a tester's start in testing", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 3,
			Phase: phase.Testing, Task: "Test LEGION-208.", Entry: 2, AfterSignOff: true}},
		{name: "an architect's start", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleArchitect, Generation: 3,
			Task: "Sign off LEGION-208.", AfterSignOff: true}},
		{name: "the merger's start in the retro", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleMerger, Generation: 3,
			Phase: phase.Retro, Task: "Merge LEGION-208.", AfterSignOff: true}},
		{name: "the merger's start of no phase", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleMerger, Generation: 3,
			Task: "Merge LEGION-208.", AfterSignOff: true}},
		{name: "the merger's start in merging with no task", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleMerger,
			Generation: 3, Phase: phase.Merging, AfterSignOff: true}},
		{name: "the merger's suspend in merging", payload: SuperviseRequest{Op: "suspend", Tree: "LEGION-208", Role: claim.RoleMerger, Generation: 3,
			Phase: phase.Merging, Reason: "its pod was released", AfterSignOff: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewOutboxRow("LEGION-208", tc.payload, now); err == nil || !strings.Contains(err.Error(), signOffRefusal) {
				t.Fatalf("NewOutboxRow error = %v, want %q", err, signOffRefusal)
			}
			encoded, err := json.Marshal(tc.payload)
			if err != nil {
				t.Fatal(err)
			}
			stored := OutboxRow{ID: 7, Kind: OutboxKindSupervise, Issue: "LEGION-208", Payload: encoded}
			if _, err := DecodeOutboxPayload(stored); err == nil || !strings.Contains(err.Error(), signOffRefusal) {
				t.Fatalf("DecodeOutboxPayload error = %v, want %q", err, signOffRefusal)
			}
		})
	}
}
