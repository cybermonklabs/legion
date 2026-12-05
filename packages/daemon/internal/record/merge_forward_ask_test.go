package record

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/texts"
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

// The merger's ask is the merge-forward ask's record, with the facts of the implementer's: the
// pull request, the head that conflicts with the base, the base, that the head conflicts with it,
// that two reads of GitHub found it so, the phase the issue stays in, why the daemon acted and the
// branch the merge is pushed to. What the merger's ask said beside them - that the merge and its conflict
// are its own to resolve, and that, once its merge lands, the new head needs no new review and
// merges once the checks the repository requires pass - is a step its prompt gives
// (internal/prompts/go/merger.md), so the record holds neither sentence. An ask of the
// implementer that a daemon before that change queued in merging reads as the same record, on the
// implementer's own topic.
func TestTheMergersAskSaysTheMergeIsItsOwn(t *testing.T) {
	merger := MergeForwardMessage{Role: claim.RoleMerger, Step: MergeForwardAsk, Head: "c0de", Base: "main", Phase: phase.Merging,
		PullRequest: 42, Why: ConflictMergeNext}
	want := texts.MergeForwardAskRecord{RoleHead: texts.RoleHead{Kind: texts.MergeForwardAsk, Issue: "LEGION-208"}, PullRequest: "sjawhar/legion#42",
		Head: "c0de", ConflictsWith: "main", HeadConflictsWithBase: true, ConflictReads: texts.ConflictReadsConfirmed, Phase: phase.Merging,
		Why: string(ConflictMergeNext), PushTo: claim.IssueBranch("LEGION-208")}
	got := merger.Record("LEGION-208", "sjawhar/legion")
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
	if got := implementer.Record("LEGION-208", "sjawhar/legion"); !reflect.DeepEqual(got, want) {
		t.Fatalf("the implementer's ask in merging is %+v, want the same record as the merger's %+v", got, want)
	}
}

// The hold tells the worker of the phase the issue stays in that the implementer merges the base
// forward. Every worker but the reviewer works the issue workspace the merge is made in, so its
// hold has no field that says otherwise. The reviewer works in a clone of its own, which the merge
// does not change, and the daemon starts it again in a clone at the new head before it tells it
// that head, so its hold alone carries workspace: own_clone and relaunch: at_new_head, and what it
// does with them (stop its review, keep its session, lose its process and its turn's jobs to the
// relaunch) is its prompt's. The control is the tester's hold, which carries neither.
func TestTheReviewersHoldNamesItsOwnClone(t *testing.T) {
	reviewer := MergeForwardMessage{Role: claim.RoleReviewer, Step: MergeForwardHold, Head: "c0de", Base: "main", Phase: phase.Reviewing,
		PullRequest: 42, Why: ConflictCheckNotGreen}
	want := texts.MergeForwardHoldRecord{RoleHead: texts.RoleHead{Kind: texts.MergeForwardHold, Issue: "LEGION-208"}, PullRequest: "sjawhar/legion#42",
		Head: "c0de", ConflictsWith: "main", Phase: phase.Reviewing, Why: string(ConflictCheckNotGreen), Asked: claim.RoleImplementer,
		Workspace: texts.HoldWorkspaceOwnClone, Relaunch: texts.HoldRelaunchAtNewHead}
	got := reviewer.Record("LEGION-208", "sjawhar/legion")
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the reviewer's hold is %+v, want %+v", got, want)
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("encode the reviewer's hold: %v", err)
	}
	for _, field := range []string{`"workspace":"own_clone"`, `"relaunch":"at_new_head"`, `"asked":"implementer"`} {
		if !strings.Contains(string(encoded), field) {
			t.Errorf("the reviewer's hold %s lacks %s", encoded, field)
		}
	}
	tester := reviewer
	tester.Role, tester.Phase = claim.RoleTester, phase.Testing
	want.Phase, want.Workspace, want.Relaunch = phase.Testing, "", ""
	got = tester.Record("LEGION-208", "sjawhar/legion")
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
