package record

import (
	"encoding/json"
	"slices"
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

// The merger's ask tells it that the merge and its conflict are its own and that, once its merge
// lands, the new head needs no new review and merges once the checks the repository requires pass.
// The implementer's ask in merging says none of that.
func TestTheMergersAskSaysTheMergeIsItsOwn(t *testing.T) {
	merger := MergeForwardMessage{Role: claim.RoleMerger, Step: MergeForwardAsk, Head: "c0de", Base: "main", Phase: phase.Merging,
		PullRequest: 42, Why: ConflictMergeNext}
	said := merger.Message("LEGION-208", "sjawhar/legion")
	for _, want := range []string{
		"LEGION-208: pull request sjawhar/legion#42 at head c0de conflicts with its base branch main",
		"The issue stays in merging.",
		"Merge main forward in the issue workspace",
		"The merge and its conflict are yours to resolve, as your role says.",
		"When your merge lands, the new head needs no new review: merge it once the checks that the repository requires pass.",
	} {
		if !strings.Contains(said, want) {
			t.Errorf("the merger's ask reads %q, want it to say %q", said, want)
		}
	}
	if strings.Contains(said, "approv") {
		t.Errorf("the merger's ask reads %q, want no approval named", said)
	}
	implementer := merger
	implementer.Role = claim.RoleImplementer
	if said := implementer.Message("LEGION-208", "sjawhar/legion"); strings.Contains(said, "yours to resolve") || strings.Contains(said, "new review") {
		t.Fatalf("the implementer's ask in merging reads %q, want none of the merger's sentences", said)
	}
}

// The hold tells the worker of the phase the issue stays in that the implementer merges the base
// forward in the issue workspace. Every worker but the reviewer works that workspace, and is told
// it shares it, to stop writing it, and to keep its session and its turn's jobs. The reviewer works
// in a clone of its own, so its hold says its $LEGION_WORKSPACE is that clone, which the merge does
// not change, that it is started again in a clone at the new head before it is told that head, and
// to stop its review; it says nothing of a workspace it shares. That relaunch keeps its session and
// ends its process with the jobs of its turn, so the hold says that, and does not tell it to keep
// those jobs. The control is the tester's hold, which keeps the shared workspace's words.
func TestTheReviewersHoldNamesItsOwnClone(t *testing.T) {
	reviewer := MergeForwardMessage{Role: claim.RoleReviewer, Step: MergeForwardHold, Head: "c0de", Base: "main", Phase: phase.Reviewing,
		PullRequest: 42, Why: ConflictCheckNotGreen}
	said := reviewer.Message("LEGION-208", "sjawhar/legion")
	for _, want := range []string{
		"The implementer is asked to merge main forward in the issue workspace.",
		"Your $LEGION_WORKSPACE is your own clone of the issue, not that workspace, and the merge does not change it.",
		"Before the daemon tells you the new head, it starts your process again in a clone at that head.",
		"The issue stays in reviewing. Stop your review now.",
		"Do not complete your phase at head c0de.",
		"Your session is kept. The relaunch at the new head ends this process and the jobs of your turn.",
	} {
		if !strings.Contains(said, want) {
			t.Errorf("the reviewer's hold reads %q, want it to say %q", said, want)
		}
	}
	for _, never := range []string{"share", "Stop writing the workspace", "Keep your session and the jobs of your turn"} {
		if strings.Contains(said, never) {
			t.Errorf("the reviewer's hold reads %q, want no %q: its workspace is its own clone, and its relaunch ends its jobs", said, never)
		}
	}
	tester := reviewer
	tester.Role, tester.Phase = claim.RoleTester, phase.Testing
	said = tester.Message("LEGION-208", "sjawhar/legion")
	for _, want := range []string{
		"The implementer is asked to merge main forward in the issue workspace, $LEGION_WORKSPACE, which you share with it.",
		"The issue stays in testing. Stop writing the workspace now.",
		"Keep your session and the jobs of your turn.",
	} {
		if !strings.Contains(said, want) {
			t.Errorf("control: the tester's hold reads %q, want it to say %q", said, want)
		}
	}
	for _, never := range []string{"own clone", "The relaunch at the new head"} {
		if strings.Contains(said, never) {
			t.Errorf("control: the tester's hold reads %q, want none of the reviewer's words", said)
		}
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

// The reason an ask and a hold give for required-check-not-green names each required check that
// had no pass on the head (MergeForwardMessage.Checks), each quoted as a Go string, and says that
// the head conflicts with its base; it says nothing of what GitHub runs, since a head that
// conflicts with its base can still have checks running (dispatch://INFRA-8195 R3). A row that
// names no check, as every row a release before the checks queued does, still reads and is still
// valid: its reason says that the head conflicts and that a check the base requires has no pass,
// and names no check. The other three reasons keep their sentences.
func TestMergeForwardReasonNamesTheChecksWithNoPass(t *testing.T) {
	const conflicts = "This head conflicts with its base branch main"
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
		want    string
	}{
		{"the ask", ask, conflicts + `, and each of these checks that main requires has no pass on this head: "ci", "lint".`},
		{"the hold", hold, conflicts + `, and each of these checks that main requires has no pass on this head: "ci", "lint".`},
		{"the ask naming one check", oneCheck, conflicts + `, and this check that main requires has no pass on this head: "ci".`},
		{"the ask naming a check whose name holds a quote and a newline", oddName,
			conflicts + `, and this check that main requires has no pass on this head: ` + strconv.Quote("build \"fast\"\nnext") + `.`},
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
			if !strings.Contains(said, tc.want) {
				t.Errorf("%s reads %q, want it to say %q", tc.name, said, tc.want)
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
	reason := mergeForwardReason(ConflictCheckNotGreen, "main", nil)
	if want := conflicts + ", and a check that main requires has no pass on this head."; reason != want {
		t.Errorf("the reason with no checks reads %q, want %q", reason, want)
	}
	if strings.Contains(reason, `"`) || strings.Contains(reason, "GitHub runs") {
		t.Errorf("the reason with no checks reads %q, want no check named and nothing said of what GitHub runs", reason)
	}
	for _, message := range []MergeForwardMessage{unnamed, {Role: claim.RolePlanner, Step: MergeForwardHold, Head: "c0de", Base: "main",
		Phase: phase.Planning, PullRequest: 42, Why: ConflictCheckNotGreen}} {
		if said := message.Message("LEGION-208", "sjawhar/legion"); !strings.Contains(said, reason) {
			t.Errorf("the %s with no checks reads %q, want it to say %q", message.Step, said, reason)
		}
	}

	// The other reasons name no check and keep their sentences.
	for why, want := range map[ConflictWhy]string{
		ConflictMergeNext:       "The next step of the issue is the merge, and GitHub cannot merge a head that conflicts with its base.",
		ConflictRulesUnread:     "The daemon could not read the rules of main, so it cannot tell if every check that main requires passed on this head.",
		ConflictRequiresCurrent: "A ruleset of main requires a pull request to be current with main before it merges.",
	} {
		if got := mergeForwardReason(why, "main", nil); got != want {
			t.Errorf("the reason for %s reads %q, want %q", why, got, want)
		}
	}
}

// The record's ask keeps the checks it names in its jsonb, under `checks`, and leaves the key out
// while it names none; an ask stored without the key, as a release before wrote it, reads with no
// checks.
func TestAMergeForwardKeepsTheChecksItNamesInItsJSON(t *testing.T) {
	asked := MergeForward{Head: "c0de", Base: "main", Role: claim.RoleImplementer, Phase: phase.Implementing, Why: ConflictCheckNotGreen,
		Checks: []string{"ci", "lint"}, AskedAt: time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)}
	encoded, err := json.Marshal(asked)
	if err != nil {
		t.Fatalf("encode the ask: %v", err)
	}
	var read MergeForward
	if err := json.Unmarshal(encoded, &read); err != nil || !slices.Equal(read.Checks, asked.Checks) {
		t.Fatalf("the ask %s reads back with the checks %q (%v), want %q", encoded, read.Checks, err, asked.Checks)
	}
	asked.Checks = nil
	if encoded, err := json.Marshal(asked); err != nil || strings.Contains(string(encoded), `"checks"`) {
		t.Fatalf("the ask with no checks encodes as %s (%v), want no checks key", encoded, err)
	}
	var before MergeForward
	if err := json.Unmarshal([]byte(`{"head":"c0de","base":"main","phase":"implementing","why":"required-check-not-green","askedAt":"2026-11-19T01:00:00Z"}`), &before); err != nil || before.Checks != nil {
		t.Fatalf("an ask stored without checks reads as %+v (%v), want no checks", before, err)
	}
}
