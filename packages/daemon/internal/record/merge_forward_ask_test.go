package record

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// In merging the merge is the merger's, so the daemon asks the merger to merge the base forward,
// and in every phase before it the implementer (cybermonklabs/legion#4979). The ask the record keeps
// names the role asked; an ask a daemon before that change wrote names none, and it asked the
// implementer in every phase, so such an ask reads as the implementer's, merging included.
func TestAMergeForwardNamesTheRoleItAsks(t *testing.T) {
	for _, tc := range []struct {
		at   phase.Phase
		want claim.Role
	}{
		{phase.Implementing, claim.RoleImplementer},
		{phase.Testing, claim.RoleImplementer},
		{phase.Reviewing, claim.RoleImplementer},
		{phase.Accepting, claim.RoleImplementer},
		{phase.Retro, claim.RoleImplementer},
		{phase.Merging, claim.RoleMerger},
	} {
		if got := MergeForwardAsker(tc.at); got != tc.want {
			t.Errorf("MergeForwardAsker(%s) = %s, want %s", tc.at, got, tc.want)
		}
	}

	var before MergeForward
	if err := json.Unmarshal([]byte(`{"head":"c0de","base":"main","phase":"merging","why":"merge-next","askedAt":"2026-11-19T01:00:00Z"}`), &before); err != nil {
		t.Fatalf("decode an ask a daemon before the merger's asks wrote: %v", err)
	}
	if got := before.Asked(); got != claim.RoleImplementer {
		t.Fatalf("an ask that names no role reads as the %s's, want the implementer's: the daemon that wrote it asked the implementer in merging", got)
	}
	after := MergeForward{Head: "c0de", Base: "main", Role: claim.RoleMerger, Phase: phase.Merging, Why: ConflictMergeNext}
	encoded, err := json.Marshal(after)
	if err != nil {
		t.Fatalf("encode the merger's ask: %v", err)
	}
	var read MergeForward
	if err := json.Unmarshal(encoded, &read); err != nil || read.Asked() != claim.RoleMerger {
		t.Fatalf("the merger's ask %s reads back as the %s's (%v), want the merger's", encoded, read.Asked(), err)
	}
}

// The merger's ask names the head and the base, and tells it that the merge is its own and that
// the head its merge leaves merges once the repository's required checks pass, with no review
// asked. The implementer's ask of the same head says neither.
func TestTheMergersAskSaysTheMergeIsItsOwn(t *testing.T) {
	merger := MergeForwardMessage{Role: claim.RoleMerger, Step: MergeForwardAsk, Head: "c0de", Base: "main", Phase: phase.Merging,
		PullRequest: 42, Why: ConflictMergeNext}
	said := merger.Message("LEGION-208", "sjawhar/legion")
	for _, want := range []string{"LEGION-208:", "sjawhar/legion#42 at head c0de", "base branch main", "yours to resolve", "needs no new review", "$LEGION_WORKSPACE"} {
		if !strings.Contains(said, want) {
			t.Errorf("the merger's ask reads %q, want it to name %q", said, want)
		}
	}
	if strings.Contains(said, "approv") {
		t.Errorf("the merger's ask reads %q, want no approval asked", said)
	}
	implementer := merger
	implementer.Role = claim.RoleImplementer
	if said := implementer.Message("LEGION-208", "sjawhar/legion"); strings.Contains(said, "yours to resolve") || strings.Contains(said, "new review") {
		t.Fatalf("the implementer's ask in merging reads %q, want none of the merger's terms", said)
	}
}

// A reviewer's process reads only the commit its launch gave it, so the merge-forward messages it
// is sent go to it alone of its role's topic and tell it to read through the verified reader. Its
// hold names the head it must not complete at and tells it its process is started again at the
// new head, which ends the jobs of its turn, so it does not tell it to keep them or to stop
// writing a workspace it does not write. Its landed names both heads, and the verified reader's
// diff since the old head, and never a Git command that reads the working copy. The control is the
// tester's hold and landed of the same merge, which keep their Git reads and their jobs.
func TestAReviewersMergeForwardMessagesReadTheRecordedHead(t *testing.T) {
	for _, step := range []MergeForwardStep{MergeForwardHold, MergeForwardLanded} {
		if !MergeForwardReaches(step, claim.RoleReviewer) {
			t.Fatalf("a merge-forward %s does not reach the reviewer", step)
		}
	}
	hold := MergeForwardMessage{Role: claim.RoleReviewer, Step: MergeForwardHold, Head: "c0de", Base: "main", Phase: phase.Reviewing,
		PullRequest: 42, Why: ConflictCheckNotGreen}
	said := hold.Message("LEGION-208", "sjawhar/legion")
	for _, want := range []string{"at head c0de", "Do not complete your phase at head c0de", "Stop your review now", "ends this process and the jobs of your turn"} {
		if !strings.Contains(said, want) {
			t.Errorf("the reviewer's hold reads %q, want it to say %q", said, want)
		}
	}
	for _, never := range []string{"Stop writing the workspace", "Keep your session and the jobs of your turn", "clone"} {
		if strings.Contains(said, never) {
			t.Errorf("the reviewer's hold reads %q, want no %q", said, never)
		}
	}
	landed := hold
	landed.Step, landed.Landed, landed.Why = MergeForwardLanded, "d00d", ""
	said = landed.Message("LEGION-208", "sjawhar/legion")
	for _, want := range []string{"The old head is c0de, and the new head is d00d.", "`legion review-read diff c0de`", "`legion review-read diff`"} {
		if !strings.Contains(said, want) {
			t.Errorf("the reviewer's landed reads %q, want it to say %q", said, want)
		}
	}
	for _, never := range []string{"git show", "git diff"} {
		if strings.Contains(said, never) {
			t.Errorf("the reviewer's landed reads %q, want no %q, which reads the working copy", said, never)
		}
	}

	tester := hold
	tester.Role, tester.Phase = claim.RoleTester, phase.Testing
	if said := tester.Message("LEGION-208", "sjawhar/legion"); !strings.Contains(said, "Stop writing the workspace now.") || !strings.Contains(said, "Keep your session and the jobs of your turn.") {
		t.Errorf("control: the tester's hold reads %q, want it to stop its writes and keep its jobs", said)
	}
	tester.Step, tester.Landed, tester.Why = MergeForwardLanded, "d00d", ""
	if said := tester.Message("LEGION-208", "sjawhar/legion"); !strings.Contains(said, "`git show --remerge-diff d00d`") || strings.Contains(said, "review-read") {
		t.Errorf("control: the tester's landed reads %q, want its Git read of the merge and no verified reader", said)
	}
}

// A landed merge forward stored with the key reviewAsked, which no code writes or reads, still
// decodes, with the head it landed at, since scanPullRequest decodes pull_requests.merge_forward
// with no refusal of an unknown key.
func TestALandedMergeForwardStoredWithReviewAskedStillReads(t *testing.T) {
	var before MergeForward
	if err := json.Unmarshal([]byte(`{"head":"c0de","base":"main","role":"merger","phase":"merging","why":"merge-next","askedAt":"2026-11-19T01:00:00Z","landed":"d00d","reviewAsked":true}`), &before); err != nil {
		t.Fatalf("decode a landed ask stored with reviewAsked: %v", err)
	}
	if before.Landed != "d00d" || before.Asked() != claim.RoleMerger {
		t.Fatalf("the stored ask reads %+v, want the merger's ask landed at d00d", before)
	}
}

// The message of an ask and of a hold of required-check-not-green says that the head conflicts
// with its base and names each required check that had no pass on the head
// (MergeForwardMessage.Checks), each quoted as a Go string, so a newline in a name does not break
// the line an agent reads. It says nothing of what GitHub runs, since a head that conflicts with
// its base can still have checks running. A row that names no check, as every row a release
// before the checks queued does, still decodes and is still valid, and its message says that the
// head conflicts, names no check and says nothing of what GitHub runs.
func TestMergeForwardReasonNamesTheChecksWithNoPass(t *testing.T) {
	ask := MergeForwardMessage{Role: claim.RoleImplementer, Step: MergeForwardAsk, Head: "c0de", Base: "main", Phase: phase.Planning,
		PullRequest: 42, Why: ConflictCheckNotGreen, Checks: []string{"ci", "lint"}}
	hold := ask
	hold.Role, hold.Step = claim.RolePlanner, MergeForwardHold
	oneCheck := ask
	oneCheck.Checks = []string{"ci"}
	// A check's name is the workflow's text: a quote or a newline in it is escaped, never left to
	// close the quotes around it or to break the line an agent reads.
	oddName := ask
	oddName.Checks = []string{"build \"fast\"\nnext"}
	for _, tc := range []struct {
		name    string
		message MergeForwardMessage
	}{
		{"the ask", ask},
		{"the hold", hold},
		{"the ask naming one check", oneCheck},
		{"the ask naming a check whose name holds a quote and a newline", oddName},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row, err := NewOutboxRow("LEGION-208", tc.message, time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC))
			if err != nil {
				t.Fatalf("%s cannot be queued: %v", tc.name, err)
			}
			read, err := DecodeOutboxPayload(row)
			if err != nil {
				t.Fatalf("the row of %s, %s, does not decode: %v", tc.name, row.Payload, err)
			}
			said := read.(MergeForwardMessage).Message("LEGION-208", "sjawhar/legion")
			if !strings.Contains(said, "conflicts") {
				t.Errorf("%s reads %q, want it to say that the head conflicts with its base", tc.name, said)
			}
			for _, check := range tc.message.Checks {
				if !strings.Contains(said, strconv.Quote(check)) {
					t.Errorf("%s reads %q, want it to name the check %s", tc.name, said, strconv.Quote(check))
				}
			}
			if strings.Contains(said, "GitHub runs") {
				t.Errorf("%s reads %q, want nothing said of what GitHub runs", tc.name, said)
			}
			if strings.Contains(said, "\nnext") {
				t.Errorf("%s reads %q, want the newline in the check's name escaped", tc.name, said)
			}
		})
	}

	// A row of the release before: the same ask with no checks key.
	before := OutboxRow{ID: 7, Kind: OutboxKindMergeForward, Issue: "LEGION-208",
		Payload: json.RawMessage(`{"role":"implementer","step":"ask","head":"c0de","base":"main","phase":"planning","pullRequest":42,"why":"required-check-not-green"}`)}
	read, err := DecodeOutboxPayload(before)
	if err != nil {
		t.Fatalf("a row the release before queued does not decode: %v", err)
	}
	unnamed := read.(MergeForwardMessage)
	if _, err := NewOutboxRow("LEGION-208", unnamed, time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)); err != nil {
		t.Fatalf("a row of required-check-not-green that names no check is refused: %v", err)
	}
	said := unnamed.Message("LEGION-208", "sjawhar/legion")
	if !strings.Contains(said, "conflicts") {
		t.Errorf("the ask with no checks reads %q, want it to say that the head conflicts with its base", said)
	}
	// A message quotes each check it names (strconv.Quote) and nothing else, so one that names no
	// check holds no double quote.
	if strings.Contains(said, `"`) {
		t.Errorf("the ask with no checks reads %q, want no check named", said)
	}
	if strings.Contains(said, "GitHub runs") {
		t.Errorf("the ask with no checks reads %q, want nothing said of what GitHub runs", said)
	}
}
