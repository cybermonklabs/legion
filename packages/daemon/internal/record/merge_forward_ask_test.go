package record

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/texts"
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

// The merger's ask is the merge-forward ask's record, with the facts of the implementer's: the
// pull request, the head that conflicts with the base, the base, that the head conflicts with it,
// that two reads of GitHub found it so, the phase the issue stays in, why the daemon acted and the
// branch the merge is pushed to. What the merger's ask said beside them - that the merge and its conflict
// are its own to resolve, and that, once its merge lands, the new head needs no new review and
// merges once the checks the repository requires pass - is a step its prompt gives
// (internal/prompts/roles/merger.md), so the record holds neither sentence. An ask of the
// implementer that a daemon before that change queued in merging reads as the same record, on the
// implementer's own topic.
func TestTheMergersAskSaysTheMergeIsItsOwn(t *testing.T) {
	merger := MergeForwardMessage{Role: claim.RoleMerger, Step: MergeForwardAsk, Head: "c0de", Base: "main", Phase: phase.Merging,
		PullRequest: 42, Why: ConflictMergeNext}
	want := texts.MergeForwardAskRecord{RoleHead: texts.RoleHead{Kind: texts.MergeForwardAsk, Issue: "LEGION-208"}, PullRequest: "sjawhar/legion#42",
		Head: "c0de", ConflictsWith: "main", HeadConflictsWithBase: true, ConflictReads: texts.ConflictReadsConfirmed, Phase: phase.Merging,
		Why: string(ConflictMergeNext), PushTo: claim.IssueBranch("LEGION-208")}
	got := merger.Record("LEGION-208", PullRequest{Repo: "sjawhar/legion"})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the merger's ask is %+v, want %+v", got, want)
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("encode the merger's ask: %v", err)
	}
	for _, step := range []string{"yours to resolve", "new review", "approv"} {
		if strings.Contains(string(encoded), step) {
			t.Errorf("the merger's ask %s says %q, a step the merger's prompt gives", encoded, step)
		}
	}
	implementer := merger
	implementer.Role = claim.RoleImplementer
	if got := implementer.Record("LEGION-208", PullRequest{Repo: "sjawhar/legion"}); !reflect.DeepEqual(got, want) {
		t.Fatalf("the implementer's ask in merging is %+v, want the same record as the merger's %+v", got, want)
	}
}

// A reviewer shares the issue workspace, but its process must relaunch at the new recorded head.
func TestTheReviewersHoldNamesItsSharedWorkspaceAndRelaunch(t *testing.T) {
	reviewer := MergeForwardMessage{Role: claim.RoleReviewer, Step: MergeForwardHold, Head: "c0de", Base: "main", Phase: phase.Reviewing,
		PullRequest: 42, Why: ConflictCheckNotGreen}
	want := texts.MergeForwardHoldRecord{RoleHead: texts.RoleHead{Kind: texts.MergeForwardHold, Issue: "LEGION-208"}, PullRequest: "sjawhar/legion#42",
		Head: "c0de", ConflictsWith: "main", Phase: phase.Reviewing, Why: string(ConflictCheckNotGreen), Asked: claim.RoleImplementer,
		Workspace: texts.HoldWorkspaceShared, Relaunch: texts.HoldRelaunchAtNewHead}
	got := reviewer.Record("LEGION-208", PullRequest{Repo: "sjawhar/legion"})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the reviewer's hold is %+v, want %+v", got, want)
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("encode the reviewer's hold: %v", err)
	}
	for _, field := range []string{`"workspace":"shared"`, `"relaunch":"at_new_head"`, `"asked":"implementer"`} {
		if !strings.Contains(string(encoded), field) {
			t.Errorf("the reviewer's hold %s lacks %s", encoded, field)
		}
	}
	tester := reviewer
	tester.Role, tester.Phase = claim.RoleTester, phase.Testing
	want.Phase, want.Workspace, want.Relaunch = phase.Testing, "", ""
	got = tester.Record("LEGION-208", PullRequest{Repo: "sjawhar/legion"})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("control: the tester's hold is %+v, want %+v, with none of the reviewer's fields", got, want)
	}
	if encoded, err = json.Marshal(got); err != nil {
		t.Fatalf("encode the tester's hold: %v", err)
	}
	for _, field := range []string{"workspace", "relaunch"} {
		if strings.Contains(string(encoded), `"`+field+`"`) {
			t.Errorf("control: the tester's hold %s carries %s, a field of the reviewer's hold alone", encoded, field)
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

// The message of an ask and of a hold of required-check-not-green says that the head conflicts
// with its base and names each required check that had no pass on the head
// (MergeForwardMessage.Checks), on one line of the rendered record (texts.Render), where a name
// that needs it is quoted with its quote and newline escaped, so a newline in a name does not
// break the line an agent reads. It says nothing of what GitHub runs, since a head that conflicts
// with its base can still have checks running. A row that names no check, as every row a release
// before the checks queued does, still decodes and is still valid, and its message says that the
// head conflicts, names no check and says nothing of what GitHub runs.
func TestMergeForwardReasonNamesTheChecksWithNoPass(t *testing.T) {
	ask := MergeForwardMessage{Role: claim.RoleImplementer, Step: MergeForwardAsk, Head: "c0de", Base: "main", Phase: phase.Planning,
		PullRequest: 42, Why: ConflictCheckNotGreen, Checks: []string{"ci", "lint"}}
	hold := ask
	hold.Role, hold.Step = claim.RolePlanner, MergeForwardHold
	oneCheck := ask
	oneCheck.Checks = []string{"ci"}
	// A check's name is the workflow's text: the rendered record escapes a quote or a newline in
	// it, so neither closes the quotes around it or breaks the line an agent reads.
	oddName := ask
	oddName.Checks = []string{"build \"fast\"\nnext"}
	for _, tc := range []struct {
		name    string
		message MergeForwardMessage
		line    string
	}{
		{"the ask", ask, "checks[2]: ci,lint"},
		{"the hold", hold, "checks[2]: ci,lint"},
		{"the ask naming one check", oneCheck, "checks[1]: ci"},
		{"the ask naming a check whose name holds a quote and a newline", oddName, `checks[1]: "build \"fast\"\nnext"`},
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
			published := read.(MergeForwardMessage).Record("LEGION-208", PullRequest{Repo: "sjawhar/legion"})
			var checks []string
			switch rec := published.(type) {
			case texts.MergeForwardAskRecord:
				checks = rec.Checks
				if !rec.HeadConflictsWithBase || rec.ConflictsWith != "main" {
					t.Errorf("ask omits the conflict: %+v", rec)
				}
			case texts.MergeForwardHoldRecord:
				checks = rec.Checks
				if rec.ConflictsWith != "main" {
					t.Errorf("hold omits the conflict: %+v", rec)
				}
			default:
				t.Fatalf("unexpected record %T", published)
			}
			if !slices.Equal(checks, tc.message.Checks) {
				t.Errorf("checks = %q, want every original name %q", checks, tc.message.Checks)
			}
			text, err := texts.Render(published)
			if err != nil {
				t.Fatalf("render %+v: %v", published, err)
			}
			if !slices.Contains(strings.Split(text, "\n"), tc.line) || strings.Contains(text, "checks_on_head") {
				t.Errorf("the rendered record holds no line %q, or claims GitHub runs no checks:\n%s", tc.line, text)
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
	rec := unnamed.Record("LEGION-208", PullRequest{Repo: "sjawhar/legion"}).(texts.MergeForwardAskRecord)
	if !rec.HeadConflictsWithBase || rec.ConflictsWith != "main" || len(rec.Checks) != 0 {
		t.Errorf("the legacy ask lost its conflict or invented check names: %+v", rec)
	}
}
