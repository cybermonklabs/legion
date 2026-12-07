package record

import (
	"bytes"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// A notice names the claim it goes to (Notice.To) where its writer decided it from the task the
// notice is about, and its row keeps that claim: a notice to an architect's claim, and one to a
// task's sub-owner's, the owner of a part (OwnerClaim), are taken (NoticeGoesTo) and decode with To
// as written, and a notice that names none decodes with none. A controller notice goes to the
// project's controller alone, so its row holds no claim it goes to, a copy of a notice that names
// one among them (ControllerNotice.MarshalJSON), and it decodes with none. The refusals of a To
// that names neither are rows of TestNewOutboxRowRefusesInvalidPayloads.
//
// The controls are a ControllerNotice with no encoding of its own, under which its row carries
// "to", and a NoticeGoesTo of an architect's claim alone, under which the sub-owner's row is
// refused.
func TestANoticeKeepsTheClaimItNamesAndAControllerNoticeNone(t *testing.T) {
	const to claim.Token = "legion-legion-legion-209-architect"
	if !NoticeGoesTo(to) {
		t.Fatalf("NoticeGoesTo(%s) = false, want an architect's claim taken", to)
	}
	subOwner, role, err := OwnerClaim(ownerIssue, runOfTasks(PlanTask{Task: "f", OwnerRole: "architect"}, PlanTask{Task: "f1", PartOf: "f"}), "f1")
	if err != nil || role != claim.RoleSubOwner || !NoticeGoesTo(subOwner) {
		t.Fatalf("the owner of the part f1 of task f = %q (role %q), %v; want a part's owner, a claim a notice goes to", subOwner, role, err)
	}
	at := time.Date(2026, 11, 29, 6, 0, 0, 0, time.UTC)
	named := Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Reason: "review_round_cap", To: to}
	for _, tc := range []struct {
		name    string
		payload OutboxPayload
		want    claim.Token
	}{
		{name: "a notice to an architect's claim", payload: named, want: to},
		{name: "a notice to a task's sub-owner's claim", payload: Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Reason: "review_round_cap", To: subOwner}, want: subOwner},
		{name: "a notice that names no claim", payload: Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Reason: "review_round_cap"}},
		{name: "a controller notice made from a notice that names a claim", payload: ControllerNotice(named)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row, err := NewOutboxRow("LEGION-210", tc.payload, at)
			if err != nil {
				t.Fatalf("the row of %+v is refused: %v", tc.payload, err)
			}
			if carries := bytes.Contains(row.Payload, []byte(`"to"`)); carries != (tc.want != "") {
				t.Fatalf("the row's payload %s carries \"to\" = %t, want %t", row.Payload, carries, tc.want != "")
			}
			decoded, err := DecodeOutboxPayload(row)
			if err != nil {
				t.Fatalf("decode the row %s: %v", row.Payload, err)
			}
			var got claim.Token
			switch value := decoded.(type) {
			case Notice:
				got = value.To
			case ControllerNotice:
				got = value.To
			default:
				t.Fatalf("the row decodes as %T, want a notice", decoded)
			}
			if got != tc.want {
				t.Fatalf("the decoded notice goes to %q, want %q", got, tc.want)
			}
		})
	}
}
