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

// The ask the record keeps names the role asked, and reads back as that role's. An ask that names
// no role, which a daemon that asked the implementer in every phase stored, reads as the
// implementer's, merging included.
func TestAMergeForwardNamesTheRoleItAsks(t *testing.T) {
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

// The ask and the holds of a merge forward name the asked agent's own working copy of the issue's
// branch, which `legion working-copy` makes, and never the issue's workspace, $LEGION_WORKSPACE,
// which holds no file of the repository and in which no session works.
func TestAMergeForwardNamesTheAskedAgentsOwnCopyAndNotTheIssuesWorkspace(t *testing.T) {
	t.Parallel()
	pr := PullRequest{Repo: "acme/widgets"}
	for _, m := range []MergeForwardMessage{
		{Step: MergeForwardAsk, Head: "c0de", Base: "main", Phase: phase.Implementing, Role: claim.RoleImplementer, PullRequest: 7},
		{Step: MergeForwardHold, Head: "c0de", Base: "main", Phase: phase.Testing, Role: claim.RoleTester, PullRequest: 7},
		{Step: MergeForwardHold, Head: "c0de", Base: "main", Phase: phase.Reviewing, Role: claim.RoleReviewer, PullRequest: 7},
	} {
		text := m.Message("WIDGETS-42", pr)
		if strings.Contains(text, "LEGION_WORKSPACE") || strings.Contains(text, "shared issue workspace") || strings.Contains(text, "which you share") {
			t.Fatalf("the %s message to the %s says %q, want no shared issue workspace named", m.Step, m.Role, text)
		}
		if !strings.Contains(text, "own working copy") {
			t.Fatalf("the %s message to the %s says %q, want it to name the asked agent's own working copy", m.Step, m.Role, text)
		}
	}
	ask := MergeForwardMessage{Step: MergeForwardAsk, Head: "c0de", Base: "main", Phase: phase.Implementing, Role: claim.RoleImplementer, PullRequest: 7}.Message("WIDGETS-42", pr)
	if !strings.Contains(ask, "`legion working-copy --branch legion/WIDGETS-42`") {
		t.Fatalf("the ask says %q, want it to name the command that prints the agent's own copy", ask)
	}
}

// A merge forward belongs to one pull request, and a task's pull request is on the task's branch:
// the ask names the copy of that branch and its push, and so does every hold, never the issue's
// own branch, whose copy holds none of the task's work.
func TestAMergeForwardOfATasksPullRequestNamesTheTasksBranch(t *testing.T) {
	t.Parallel()
	pr := PullRequest{Repo: "acme/widgets", Task: "b", Branch: "legion/WIDGETS-42.b"}
	for _, m := range []MergeForwardMessage{
		{Step: MergeForwardAsk, Head: "c0de", Base: "main", Phase: phase.Implementing, Role: claim.RoleImplementer, PullRequest: 7},
		{Step: MergeForwardHold, Head: "c0de", Base: "main", Phase: phase.Testing, Role: claim.RoleTester, PullRequest: 7},
		{Step: MergeForwardHold, Head: "c0de", Base: "main", Phase: phase.Reviewing, Role: claim.RoleReviewer, PullRequest: 7},
		{Step: MergeForwardHold, Head: "c0de", Base: "main", Phase: phase.Merging, Role: claim.RoleMerger, PullRequest: 7},
	} {
		text := m.Message("WIDGETS-42", pr)
		if !strings.Contains(text, "legion/WIDGETS-42.b") || strings.Contains(text, "issue branch") || strings.Contains(text, "issue's branch") {
			t.Fatalf("the %s message to the %s says %q, want it to name the pull request's branch legion/WIDGETS-42.b and not the issue's", m.Step, m.Role, text)
		}
	}
	ask := MergeForwardMessage{Step: MergeForwardAsk, Head: "c0de", Base: "main", Phase: phase.Implementing, Role: claim.RoleImplementer, PullRequest: 7}.Message("WIDGETS-42", pr)
	if !strings.Contains(ask, "`legion working-copy --branch legion/WIDGETS-42.b`") || !strings.Contains(ask, "push legion/WIDGETS-42.b") {
		t.Fatalf("the ask says %q, want the task branch's copy command and its push", ask)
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
			said := read.(MergeForwardMessage).Message("LEGION-208", PullRequest{Repo: "sjawhar/legion"})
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
	said := unnamed.Message("LEGION-208", PullRequest{Repo: "sjawhar/legion"})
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
