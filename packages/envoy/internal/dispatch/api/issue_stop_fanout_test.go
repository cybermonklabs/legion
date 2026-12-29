package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type stoppedEvent struct {
	issue string
	by    string
	bySeq int64
	cause string
	seq   int64
}

// stopNotices reads every stop notification the database holds, with the recipient's own sequence
// beside the source sequence the payload carries. The two are read together on purpose: a fill
// that took the recipient's sequence instead of the source's is the mistake this shape catches,
// and with only one of them in hand the two are indistinguishable.
func stopNotices(t *testing.T, rig *legionStatusRig) []stoppedEvent {
	t.Helper()
	rows, err := rig.database.Pool.Query(t.Context(), `
		select issue_key, payload->>'by', coalesce((payload->>'by_seq')::bigint, 0), payload->>'cause', seq
		from events where type = $1 order by issue_key`, contracts.DispatchIssueStopped)
	if err != nil {
		t.Fatalf("read the stop notifications: %v", err)
	}
	defer rows.Close()
	var notices []stoppedEvent
	for rows.Next() {
		var got stoppedEvent
		if err := rows.Scan(&got.issue, &got.by, &got.bySeq, &got.cause, &got.seq); err != nil {
			t.Fatalf("scan a stop notification: %v", err)
		}
		notices = append(notices, got)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the stop notifications: %v", err)
	}
	return notices
}

func reachedBy(notices []stoppedEvent) []string {
	keys := make([]string, 0, len(notices))
	for _, notice := range notices {
		keys = append(keys, notice.issue)
	}
	slices.Sort(keys)
	return keys
}

type stopNoticeCase struct {
	name string
	want map[string]int
}

func checkBacklogNotices(t *testing.T, source string, notices []stoppedEvent, cases ...stopNoticeCase) {
	t.Helper()
	byIssue := make(map[string][]stoppedEvent)
	for _, notice := range notices {
		byIssue[notice.issue] = append(byIssue[notice.issue], notice)
	}
	named := make(map[string]bool)
	for _, tc := range cases {
		for issue := range tc.want {
			named[issue] = true
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for issue, want := range tc.want {
				got := byIssue[issue]
				if len(got) != want {
					t.Errorf("the backlog of %s wrote %d issue.stopped notices for %s, want %d",
						source, len(got), issue, want)
				}
				for _, notice := range got {
					if notice.by != source || notice.cause != "backlog" {
						t.Errorf("the notification on %s carries by %q and cause %q, want %q and %q",
							notice.issue, notice.by, notice.cause, source, "backlog")
					}
				}
			}
		})
	}
	t.Run("unexpected_recipients", func(t *testing.T) {
		for issue, got := range byIssue {
			if !named[issue] {
				t.Errorf("the backlog of %s notified %s, which no case names: %+v", source, issue, got)
			}
		}
	})
}

// issueIn writes an issue in the named project. legionStatusRig.issue always writes in
// brokerTestProject.
func (rig *legionStatusRig) issueIn(t *testing.T, project, parent, status string, labels ...string) string {
	t.Helper()
	body := map[string]any{"project": project, "title": rig.title(), "force": true}
	if len(labels) > 0 {
		body["labels"] = labels
	}
	if parent != "" {
		body["parent"] = parent
	}
	created := rig.asPerson(t, http.MethodPost, "/api/v1/issues", body)
	if created.Code != http.StatusCreated {
		t.Fatalf("make an issue in %s: status=%d body=%s", project, created.Code, created.Body.String())
	}
	key := decodeBody[model.Issue](t, created).Key
	if status != "" && status != model.IssueStatusTriage {
		rig.moveAsPerson(t, key, status)
	}
	return key
}

func (rig *legionStatusRig) moveAsPerson(t *testing.T, key, status string) model.Issue {
	t.Helper()
	moved := rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": status})
	if moved.Code != http.StatusOK {
		t.Fatalf("move %s to %s: status=%d body=%s", key, status, moved.Code, moved.Body.String())
	}
	return decodeBody[model.Issue](t, moved)
}

func (rig *legionStatusRig) lastSeqOf(t *testing.T, key string) int64 {
	t.Helper()
	var seq int64
	if err := rig.database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, key).Scan(&seq); err != nil {
		t.Fatalf("read the sequence of %s: %v", key, err)
	}
	return seq
}

// stopFanoutChain has a root and child in P1, with four grandchildren in P2: three open (two in
// progress and one in icebox) and one done. A P1 issue beneath the first in-progress P2 grandchild
// exercises the stop crossing back into P1. The outside root belongs to a separate tree.
type stopFanoutChain struct {
	root, child, grandchild, under, second, closed, iceboxed, outsider string
}

func seedStopFanoutChain(t *testing.T, rig *legionStatusRig) stopFanoutChain {
	t.Helper()
	seedProject(t, rig.brokerTokenRig, legionOtherProject, "Other")
	var chain stopFanoutChain
	chain.root = rig.issueIn(t, brokerTestProject, "", "in_progress", "legion")
	chain.child = rig.issueIn(t, brokerTestProject, chain.root, "in_progress", "legion")
	chain.grandchild = rig.issueIn(t, legionOtherProject, chain.child, "in_progress", "legion")
	chain.under = rig.issueIn(t, brokerTestProject, chain.grandchild, "in_progress", "legion")
	chain.second = rig.issueIn(t, legionOtherProject, chain.child, "in_progress", "legion")
	chain.closed = rig.issueIn(t, legionOtherProject, chain.child, "done")
	chain.iceboxed = rig.issueIn(t, legionOtherProject, chain.child, "icebox", "legion")
	chain.outsider = rig.issueIn(t, legionOtherProject, "", "in_progress", "legion")
	// The source's sequence is driven past every recipient's on purpose. Without this the two
	// happen to meet — measured: with the chain seeded plainly, the stopped root's sequence and
	// the grandchild's were both 4 — and a fill that took the recipient's sequence instead of the
	// source's would read as correct.
	for range 4 {
		retitled := rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+chain.root, map[string]any{"title": rig.title()})
		if retitled.Code != http.StatusOK {
			t.Fatalf("drive the sequence of %s: status=%d body=%s", chain.root, retitled.Code, retitled.Body.String())
		}
	}
	return chain
}

func TestAStopNotifiesEveryOpenDescendantInEveryProject(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t)
	chain := seedStopFanoutChain(t, rig)
	directIcebox := rig.issueIn(t, legionOtherProject, chain.root, "icebox", "legion")
	openBeneathIcebox := rig.issueIn(t, legionOtherProject, directIcebox, "in_progress", "legion")

	// The premise, read as a positive first: the chain exists and no stop has been written. A rig
	// that wrote nothing at all would otherwise pass every "not notified" assertion below.
	if notices := stopNotices(t, rig); len(notices) != 0 {
		t.Fatalf("premise: the chain already holds stop notifications %+v, want none before the stop", notices)
	}

	rig.moveAsPerson(t, chain.root, "backlog")

	notices := stopNotices(t, rig)
	checkBacklogNotices(t, chain.root, notices,
		stopNoticeCase{name: "direct_icebox_branch", want: map[string]int{directIcebox: 1, openBeneathIcebox: 1}},
		stopNoticeCase{name: "icebox_beneath_local_child", want: map[string]int{chain.iceboxed: 1}},
		stopNoticeCase{name: "foreign_grandchild", want: map[string]int{chain.grandchild: 1}},
		stopNoticeCase{name: "second_foreign_grandchild", want: map[string]int{chain.second: 1}},
		stopNoticeCase{name: "local_issue_beneath_foreign_grandchild", want: map[string]int{chain.under: 1}},
		stopNoticeCase{name: "local_child", want: map[string]int{chain.child: 1}},
		stopNoticeCase{name: "done_descendant", want: map[string]int{chain.closed: 0}},
		stopNoticeCase{name: "unrelated_root", want: map[string]int{chain.outsider: 0}},
	)
	stopSeq := rig.lastSeqOf(t, chain.root)
	for _, notice := range notices {
		if notice.bySeq != stopSeq {
			t.Errorf("the notification on %s carries by_seq %d, want %d", notice.issue, notice.bySeq, stopSeq)
		}
		// by_seq names the source's sequence, never the recipient's. Where a recipient's own
		// sequence happened to equal the source's, a fill of the wrong one would read as correct,
		// so the two are required to differ rather than assumed to.
		if notice.seq == notice.bySeq {
			t.Errorf("the notification on %s carries by_seq %d, which is also its own sequence: "+
				"this case cannot tell the source's sequence from the recipient's", notice.issue, notice.bySeq)
		}
	}
}

func TestABacklogStopReachesAnIceboxGrandchildBeneathAnOpenForeignChild(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t)
	const thirdProject = "THR"
	seedProject(t, rig.brokerTokenRig, legionOtherProject, "Other")
	seedProject(t, rig.brokerTokenRig, thirdProject, "Third")
	root := rig.issueIn(t, brokerTestProject, "", "in_progress", "legion")
	child := rig.issueIn(t, legionOtherProject, root, "in_progress", "legion")
	iceboxGrandchild := rig.issueIn(t, thirdProject, child, "icebox", "legion")
	doneGrandchild := rig.issueIn(t, thirdProject, child, "done", "legion")

	if notices := stopNotices(t, rig); len(notices) != 0 {
		t.Fatalf("premise: the chain already holds stop notifications %+v, want none before the stop", notices)
	}
	rig.moveAsPerson(t, root, "backlog")

	checkBacklogNotices(t, root, stopNotices(t, rig),
		stopNoticeCase{name: "open_foreign_child", want: map[string]int{child: 1}},
		stopNoticeCase{name: "foreign_icebox_grandchild", want: map[string]int{iceboxGrandchild: 1}},
		stopNoticeCase{name: "done_grandchild", want: map[string]int{doneGrandchild: 0}},
	)
}

// TestEveryOpenDescendantGetsOneNoticeWhateverItsProject: Dispatch infers no reach from a shared
// project. A notified issue's daemon walks beneath it only when it records the issue and the issue is
// in the workflow, and the stopped issue's own daemon walks only through rows it records, so an
// icebox row, or one a daemon never recorded, would hide every row beneath it from a daemon walk.
// Each shape stops a P1 root; each open row in it gets exactly one notice, and a done row gets none.
func TestEveryOpenDescendantGetsOneNoticeWhateverItsProject(t *testing.T) {
	t.Parallel()
	const thirdProject = "THR"
	type row struct {
		name, project, status string
		notices               int
	}
	for _, tc := range []struct {
		name  string
		chain []row // each row the child of the one before it; the first is the root's child
	}{
		{name: "open_p2_icebox_p3_open_p3", chain: []row{
			{"open_p2", legionOtherProject, "in_progress", 1},
			{"icebox_p3", thirdProject, "icebox", 1},
			{"open_p3", thirdProject, "in_progress", 1},
		}},
		{name: "icebox_p2_icebox_p2_open_p2", chain: []row{
			{"icebox_p2", legionOtherProject, "icebox", 1},
			{"second_icebox_p2", legionOtherProject, "icebox", 1},
			{"open_p2", legionOtherProject, "in_progress", 1},
		}},
		{name: "done_p1_icebox_p2_open_p2", chain: []row{
			{"done_p1", brokerTestProject, "done", 0},
			{"icebox_p2", legionOtherProject, "icebox", 1},
			{"open_p2", legionOtherProject, "in_progress", 1},
		}},
		{name: "open_p2_open_p2", chain: []row{
			{"open_p2", legionOtherProject, "in_progress", 1},
			{"open_p2_grandchild", legionOtherProject, "in_progress", 1},
		}},
		{name: "open_p1_open_p1", chain: []row{
			{"open_p1", brokerTestProject, "in_progress", 1},
			{"open_p1_grandchild", brokerTestProject, "in_progress", 1},
		}},
		{name: "icebox_p1_open_p1", chain: []row{
			{"icebox_p1", brokerTestProject, "icebox", 1},
			{"open_p1", brokerTestProject, "in_progress", 1},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newLegionStatusRig(t)
			seedProject(t, rig.brokerTokenRig, legionOtherProject, "Other")
			seedProject(t, rig.brokerTokenRig, thirdProject, "Third")
			root := rig.issueIn(t, brokerTestProject, "", "in_progress", "legion")
			keys := make([]string, len(tc.chain))
			parent := root
			for i, at := range tc.chain {
				// Each row is made in progress and moved to its status once the row beneath it
				// exists, so a done row is closed with its open descendants already in place.
				keys[i] = rig.issueIn(t, at.project, parent, "in_progress", "legion")
				parent = keys[i]
			}
			for i := len(tc.chain) - 1; i >= 0; i-- {
				if tc.chain[i].status != "in_progress" {
					rig.moveAsPerson(t, keys[i], tc.chain[i].status)
				}
			}
			for i, at := range tc.chain {
				if got := rig.issueStatus(t, keys[i]); got != at.status {
					t.Fatalf("premise: %s (%s) stands %s, want %s", keys[i], at.name, got, at.status)
				}
			}
			// Moving a row of the shape to icebox or backlog is itself a stop of that row, and it
			// notifies the open rows beneath it. Those notices name the row, not the root; only the
			// root's are counted below, and none may exist before its stop.
			for _, notice := range stopNotices(t, rig) {
				if notice.by == root {
					t.Fatalf("premise: the shape already holds a stop notification by %s %+v, want none before the stop", root, notice)
				}
			}
			rig.moveAsPerson(t, root, "backlog")
			cases := make([]stopNoticeCase, len(tc.chain))
			for i, at := range tc.chain {
				cases[i] = stopNoticeCase{name: at.name, want: map[string]int{keys[i]: at.notices}}
			}
			var byRoot []stoppedEvent
			for _, notice := range stopNotices(t, rig) {
				if notice.by == root {
					byRoot = append(byRoot, notice)
				}
			}
			checkBacklogNotices(t, root, byRoot, cases...)
		})
	}
}

func TestAWriteThatStopsNothingFansOutNothing(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t)
	chain := seedStopFanoutChain(t, rig)
	// The acceptance counterpart of the refusals above: the same rig and the same chain, with
	// writes that are not stops. A producer that fanned out on every write fails here; one that
	// fanned out on none fails the case above.
	const architect = "ses-architect-of-the-fan-out-root"
	rig.publishRoles(t, chain.root, architectOf(architect))
	requireTaken(t, "the root's architect moves it to needs_review", rig.provenSession(t, architect).send(t, http.MethodPatch,
		"/api/v1/issues/"+chain.root, map[string]any{"status": "needs_review"}), http.StatusOK)
	rig.moveAsPerson(t, chain.root, "in_progress")
	if retitled := rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+chain.root,
		map[string]any{"title": "Renamed without stopping"}); retitled.Code != http.StatusOK {
		t.Fatalf("retitle %s: status=%d body=%s", chain.root, retitled.Code, retitled.Body.String())
	}
	if notices := stopNotices(t, rig); len(notices) != 0 {
		t.Fatalf("writes that stop nothing notified %+v, want none", notices)
	}
	// And the same rig does fan out when a write is a stop, so the emptiness above is the writes'
	// and not the rig's.
	rig.moveAsPerson(t, chain.root, "backlog")
	if notices := stopNotices(t, rig); len(notices) == 0 {
		t.Fatal("the backlog of the same root in the same rig notified nobody: the case above proves nothing")
	}
}

// TestTheFanOutFollowsTheParentEdgesAsTheyStandWhenTheStopIsWritten is REPARENTING, in its
// cross-project form. E6's proof covers the local form — a member of one project's tree moved
// while its own daemon walks it — and this one covers the other: the walk Dispatch makes is over
// the parent edges recorded **at the moment of the stop**, so a cross-project child moved out
// from under the stopped root before the write is not notified, and one moved in is.
//
// The two are different claims on different trees. Neither may be cited for the other.
func TestTheFanOutFollowsTheParentEdgesAsTheyStandWhenTheStopIsWritten(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t)
	chain := seedStopFanoutChain(t, rig)
	reparent := func(key string, parent any) {
		t.Helper()
		moved := rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"parent": parent})
		if moved.Code != http.StatusOK {
			t.Fatalf("move %s under %v: status=%d body=%s", key, parent, moved.Code, moved.Body.String())
		}
	}
	// Out from under the stopped root: the second cross-project child becomes a child of another
	// team's root, which the stop does not reach.
	reparent(chain.second, chain.outsider)
	// In: an open row of another team's tree is moved under the stopped root's same-project child.
	// Before the move the stop could not reach it; after it, it is an open descendant, so a walk over
	// the edges as they stand at the stop notifies it.
	movedIn := rig.issueIn(t, legionOtherProject, chain.outsider, "in_progress", "legion")
	reparent(movedIn, chain.child)

	before := reachedBy(stopNotices(t, rig))
	if len(before) != 0 {
		t.Fatalf("premise: the moves alone notified %v, want none: only a stop fans out", before)
	}
	rig.moveAsPerson(t, chain.root, "backlog")

	want := []string{chain.child, chain.grandchild, chain.iceboxed, chain.under, movedIn}
	slices.Sort(want)
	if got := reachedBy(stopNotices(t, rig)); !slices.Equal(got, want) {
		t.Fatalf("after the reparenting the backlog of %s notified %v, want exactly %v: %s was moved out from under it "+
			"and %s was moved in from under %s", chain.root, got, want, chain.second, movedIn, chain.outsider)
	}
}

func TestEachStopCauseFansOutItsOwnOriginatingCause(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		cause string
		stop  func(t *testing.T, rig *legionStatusRig, chain stopFanoutChain)
	}{
		{name: "a person's backlog move", cause: contracts.DispatchStopCauseBacklog,
			stop: func(t *testing.T, rig *legionStatusRig, chain stopFanoutChain) {
				rig.moveAsPerson(t, chain.root, "backlog")
			}},
		{name: "a person's icebox move", cause: contracts.DispatchStopCauseBacklog,
			stop: func(t *testing.T, rig *legionStatusRig, chain stopFanoutChain) {
				rig.moveAsPerson(t, chain.root, "icebox")
			}},
		{name: "a person's removal of the legion label", cause: contracts.DispatchStopCauseLabelRemoved,
			stop: func(t *testing.T, rig *legionStatusRig, chain stopFanoutChain) {
				removed := rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+chain.root, map[string]any{"labels": []string{}})
				if removed.Code != http.StatusOK {
					t.Fatalf("remove the legion label of %s: status=%d body=%s", chain.root, removed.Code, removed.Body.String())
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newLegionStatusRig(t)
			chain := seedStopFanoutChain(t, rig)
			tc.stop(t, rig, chain)
			notices := stopNotices(t, rig)
			if len(notices) == 0 {
				t.Fatalf("%s notified nobody", tc.name)
			}
			for _, notice := range notices {
				// The cause is the originating one. A producer that sent "ancestor" would make
				// every cross-project descendant of an unlabelled root record a backlog move.
				if notice.cause != tc.cause {
					t.Errorf("%s notified %s with cause %q, want %q", tc.name, notice.issue, notice.cause, tc.cause)
				}
			}
		})
	}
}

// The names are the receiver's, written as literals: the daemon decodes `by`, `by_seq` and `cause`
// (packages/daemon/internal/intake/decode_stop_reached.go). Built from the producer's own
// constants, the expectation would follow a rename of the producer's names that the receiver
// never made.
func TestAStopNotificationCarriesOnlyTheFieldsItsReceiverReads(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t)
	chain := seedStopFanoutChain(t, rig)
	rig.moveAsPerson(t, chain.root, "backlog")
	var payload []byte
	if err := rig.database.Pool.QueryRow(t.Context(),
		`select payload from events where type = $1 and issue_key = $2`,
		contracts.DispatchIssueStopped, chain.grandchild).Scan(&payload); err != nil {
		t.Fatalf("read the notification of %s: %v", chain.grandchild, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		t.Fatalf("decode the notification of %s: %v", chain.grandchild, err)
	}
	want := []string{"by", "by_seq", "cause"}
	got := make([]string, 0, len(fields))
	for name := range fields {
		got = append(got, name)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("the notification of %s carries %v, want exactly %v: %s", chain.grandchild, got, want, payload)
	}
}

func TestStopCauseOfNamesTheOriginatingStopAndNothingElse(t *testing.T) {
	t.Parallel()
	labelled, bare := []string{"legion"}, []string{}
	at := func(status string, labels []string) model.Issue { return model.Issue{Status: status, Labels: labels} }
	for _, tc := range []struct {
		name          string
		before, after model.Issue
		cancelled     bool
		cause         string
		stops         bool
	}{
		{name: "in_progress to backlog", before: at("in_progress", labelled), after: at("backlog", labelled),
			cause: contracts.DispatchStopCauseBacklog, stops: true},
		{name: "in_progress to icebox", before: at("in_progress", labelled), after: at("icebox", labelled),
			cause: contracts.DispatchStopCauseBacklog, stops: true},
		{name: "the legion label removed", before: at("in_progress", labelled), after: at("in_progress", bare),
			cause: contracts.DispatchStopCauseLabelRemoved, stops: true},
		{name: "a close as cancelled", before: at("in_progress", labelled), after: at("done", labelled), cancelled: true,
			cause: contracts.DispatchStopCauseCancelled, stops: true},
		// The rows below are the ones a predicate that read only the state after the write, or
		// only its status, would get wrong.
		{name: "backlog to icebox, already stopped", before: at("backlog", labelled), after: at("icebox", labelled)},
		{name: "a close that is not a cancellation", before: at("in_progress", labelled), after: at("done", labelled)},
		{name: "a label added", before: at("in_progress", bare), after: at("in_progress", labelled)},
		{name: "no change at all", before: at("in_progress", labelled), after: at("in_progress", labelled)},
		{name: "a resume out of the backlog", before: at("backlog", labelled), after: at("todo", labelled)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cause, stops := stopCauseOf(tc.before, tc.after, tc.cancelled)
			if stops != tc.stops || cause != tc.cause {
				t.Fatalf("stopCauseOf(%+v, %+v, cancelled=%t) = %q, %t; want %q, %t",
					tc.before, tc.after, tc.cancelled, cause, stops, tc.cause, tc.stops)
			}
		})
	}
}
