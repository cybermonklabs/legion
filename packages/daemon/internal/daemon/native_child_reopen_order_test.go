package daemon

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

const (
	rvRoot    = "LEGION-380"
	rvChild   = "LEGION-381"
	rvResultA = "7ac44e3d-ff55-4eab-918b-336a1ab25c99"
	rvResultB = "1b0c3c1e-52d5-4b8e-9d0a-0d6b6a5c7e11"
	rvHead    = "8d393bec13e211a3d9c8d00b5ea2fa543897ebea"
	rvOther   = "LEGION-390"
)

type rvRig struct {
	pool     *store.Pool
	records  *record.Postgres
	queue    *taskIssueQueue
	snapshot *dispatch.WorkflowSnapshot
	log      []json.RawMessage
}

func rvPerson() dispatch.Actor { return dispatch.Actor{Kind: "user", ID: "smoke"} }

func rvMove(seq int64, status string, fields map[string]any) json.RawMessage {
	payload := map[string]any{"parent": rvRoot}
	for key, value := range fields {
		payload[key] = value
	}
	return nativeStatusMove(rvChild, seq, rvPerson(), status, payload)
}

func rvClose(seq int64) json.RawMessage {
	return issueEvent(rvChild, seq, "issue.closed", rvPerson(), map[string]any{
		"key": rvChild, "parent": rvRoot, "status": record.DoneStatus, "closed_at": time.Date(2026, 10, 23, 17, 0, int(seq), 0, time.UTC),
		"close": map[string]any{"disposition": "verified", "request_id": "ebdda92b-6eba-4bfc-b08e-890681975db9"},
	})
}

func rvResult(seq int64, kind, result string) json.RawMessage {
	return issueEvent(rvChild, seq, kind, rvPerson(), map[string]any{
		"issue": rvChild, "check_issue": rvChild, "result_id": result,
		"check_block_id": "verify-doc", "verdict": "fail", "commit_sha": rvHead,
	})
}

func rvNotice(seq int64, by string, bySeq int64) json.RawMessage {
	return issueEvent(rvChild, seq, intake.StopReachedEventType, rvPerson(), map[string]any{"by": by, "by_seq": bySeq, "cause": "backlog"})
}

func rvReopen(seq int64) json.RawMessage {
	return rvMove(seq, "todo", map[string]any{"changed": []string{"status", "closed_at"}})
}

// newRvRig holds the child closed on passing checks at 2, with its whole log stored.
func newRvRig(t *testing.T, through int64, status string, events ...json.RawMessage) rvRig {
	t.Helper()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	closedAt := time.Date(2026, 10, 23, 17, 0, 2, 0, time.UTC)
	stored := make(map[int64]json.RawMessage, len(events))
	for i, event := range events {
		stored[int64(1001+i)] = event
	}
	root := rvRoot
	putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true})
	holdSlot(t, pool, root)
	openTree(t, pool, "LEGION", root)
	putOutboxIssue(t, pool, records, record.Issue{Key: rvChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Parent: &root, Title: rvChild, Phase: phase.Done, Generation: 1, Status: record.DoneStatus,
		DispatchStatus: record.DoneStatus, Rank: "V", LastDispatchSeq: 2, HandedOver: true, ClosedOnChecksAt: &closedAt})
	snapshot := &dispatch.WorkflowSnapshot{Issue: rvChild, Project: "LEGION", Open: status != record.DoneStatus,
		Labeled: true, Status: status, Revision: through, Parent: &dispatch.WorkflowTaskReference{Issue: root, TaskKey: "default/child"}}
	board := &nativeRecoveryBoard{nativeStopBoard: &nativeStopBoard{events: stored}, log: map[string][]json.RawMessage{rvChild: events}, snapshot: snapshot}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	queue := nativeStopQueue(t, pool, records, board, engine)
	queue.work.engine = engine
	queue.client = nativeRecoverySnapshots{snapshot: snapshot}
	r := rvRig{pool: pool, records: records, queue: queue, snapshot: snapshot, log: events}
	r.at(through, status, true)
	return r
}

func (r rvRig) at(revision int64, status string, labeled bool) {
	r.snapshot.Revision, r.snapshot.Status, r.snapshot.Labeled, r.snapshot.Open = revision, status, labeled, status != record.DoneStatus
	var source int64
	for i, raw := range r.log[:revision] {
		var event struct {
			Type    string `json:"type"`
			Payload struct {
				Changed []string `json:"changed"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			panic(err)
		}
		if event.Type == "issue.closed" || event.Type == "issue.updated" && slices.Contains(event.Payload.Changed, "status") {
			source = int64(i + 1)
		}
	}
	r.snapshot.People = &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{Value: status, IssueRevision: revision,
		Changed: &dispatch.WorkflowPeopleSource{EventID: 1000 + source, Sequence: source, At: time.Date(2026, 10, 23, 17, 0, int(source), 0, time.UTC), Actor: rvPerson()}}}
}

func (r rvRig) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := r.pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (r rvRig) deliver(t *testing.T, hint intake.IssueHint) error {
	t.Helper()
	err := r.queue.reconcile(t.Context(), hint)
	t.Logf(t.Name()+": deliver %s %d (reload=%t) at revision %d: err=%v", hint.Kind, hint.Revision, hint.Reload, r.snapshot.Revision, err)
	return err
}

func (r rvRig) list(t *testing.T) {
	t.Helper()
	w := r.queue.work
	w.taskIssues = r.queue
	w.admission = admit.New(r.records, w.engine, 2, "LEGION", quietLogger())
	root := rvRoot
	listed := []dispatch.IssueSummary{{Key: rvChild, Title: rvChild, Parent: &root,
		Rank: "A", HandedOver: true, Status: r.snapshot.Status, LastSeq: r.snapshot.Revision, ResolvedRepo: "acme/widgets"}}
	err := w.reconcileTaskAdmission(t.Context(), listed, false)
	t.Logf(t.Name()+": listing at revision %d: err=%v", r.snapshot.Revision, err)
}

func (r rvRig) applied(t *testing.T, seq int64) bool {
	t.Helper()
	id := intake.DispatchEventID(1000 + seq)
	got, err := intake.Applied(t.Context(), r.pool, "dispatch", []string{id})
	if err != nil {
		t.Fatal(err)
	}
	return got[id]
}

func (r rvRig) checks(t *testing.T) []string {
	t.Helper()
	defects, err := store.ReadOnly(t.Context(), r.pool, "read the child's carried checks", func(ctx context.Context, tx pgx.Tx) ([]record.Defect, error) {
		return r.records.OpenDefects(ctx, tx, rvChild)
	})
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]string{rvResultA: "A", rvResultB: "B"}
	got := []string{}
	for _, d := range defects {
		if d.Kind == record.DefectKindCheck {
			got = append(got, names[d.Result])
		}
	}
	slices.Sort(got)
	return got
}

func (r rvRig) ends(t *testing.T) []string {
	t.Helper()
	rows, err := r.pool.Query(t.Context(), `select payload->>'role' from outbox where issue = $1 and kind = 'supervise'
		and payload->>'generation' = '1' and payload->>'op' = 'end_session' order by payload->>'role'`, rvChild)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func (r rvRig) state(t *testing.T, what string) *record.Issue {
	t.Helper()
	got := readIssue(t, r.pool, rvChild)
	rows, err := r.pool.Query(t.Context(), `select role || '@' || generation || ':' || state from claims where issue = $1 order by 1`, rvChild)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	t.Logf(t.Name()+": STATE %s: generation=%d readmitted=%d phase=%s status=%s held=%q stopSeq=%d cursor=%d checks=%v ends(gen 1)=%v claims=%v",
		what, got.Generation, got.ReadmittedSeq, got.Phase, got.Status, got.StoppedBy, got.StopSeq, got.LastDispatchSeq, r.checks(t), r.ends(t), claims)
	return got
}

// runningTeam makes the child the live first team whose verified close was missed.
func (r rvRig) runningTeam(t *testing.T) {
	t.Helper()
	r.exec(t, `update issues set phase = 'implementing', status = 'in_progress', dispatch_status = 'in_progress',
		last_dispatch_seq = 1, closed_on_checks_at = null where key = $1`, rvChild)
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		r.exec(t, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'legion', $2, $3, $4, 1, $5, $6, 'idle', 0, 0, 0, 0)`,
			string(mustClaimToken(t, rvChild, role)), rvRoot, rvChild, string(role), "ses-"+string(role), "/sessions/"+string(role)+".jsonl")
	}
}

func TestRvOrdinaryTodoOnARunThatAlreadyReopened(t *testing.T) {
	t.Parallel()
	for _, retracted := range []bool{false, true} {
		t.Run(map[bool]string{false: "check still open", true: "check retracted"}[retracted], func(t *testing.T) {
			t.Parallel()
			fifth := rvMove(5, "in_progress", map[string]any{"changed": []string{"title"}})
			if retracted {
				fifth = rvResult(5, "result.retracted", rvResultA)
			}
			r := newRvRig(t, 4, "todo", rvMove(1, "in_progress", nil), rvClose(2), rvResult(3, "result.recorded", rvResultA), rvReopen(4),
				fifth, rvMove(6, "in_progress", nil), rvMove(7, "todo", nil))
			if err := r.deliver(t, nativeLifecycleHint(rvChild, 4)); err != nil {
				t.Fatal(err)
			}
			if got := r.state(t, "after the reopen"); got.Generation != 2 || !slices.Equal(r.checks(t), []string{"A"}) {
				t.Fatal("premise: todo 4 opens generation 2, which carries check A")
			}
			if retracted {
				r.at(5, "todo", true)
				_ = r.deliver(t, intake.IssueHint{Issue: rvChild, Kind: "result.retracted", Event: 1005, Revision: 5})
			}
			r.exec(t, `update issues set phase = 'implementing', status = 'in_progress', dispatch_status = 'in_progress', last_dispatch_seq = 6 where key = $1`, rvChild)
			r.at(7, "todo", true)
			r.state(t, "before the ordinary todo")
			for range 2 {
				if err := r.deliver(t, nativeLifecycleHint(rvChild, 7)); err != nil {
					t.Errorf(t.Name()+": FAILS_ON_THE_STORED_STATE: %v", err)
				}
			}
			if got := r.state(t, "after the ordinary todo"); got.Generation != 2 || !r.applied(t, 7) {
				t.Errorf(t.Name()+": WRONG_RUN: an ordinary todo on a running generation 2: generation=%d applied=%t", got.Generation, r.applied(t, 7))
			}
		})
	}
}

func TestRvAStopBetweenTwoTodosEndsTheOlderTeam(t *testing.T) {
	t.Parallel()
	head := []json.RawMessage{rvMove(1, "in_progress", nil), rvClose(2), rvResult(3, "result.recorded", rvResultA), rvReopen(4)}
	for _, tc := range []struct {
		name   string
		log    []json.RawMessage
		first  []intake.IssueHint
		todo   int64
		checks []string
	}{
		{"control notice between, todo first", []json.RawMessage{rvNotice(5, rvRoot, 9), rvMove(6, "todo", nil)}, []intake.IssueHint{nativeLifecycleHint(rvChild, 4)}, 6, []string{"A"}},
		{"no stop between, reload", []json.RawMessage{rvMove(5, "in_progress", nil), rvMove(6, "todo", nil)}, []intake.IssueHint{{Issue: rvChild, Revision: 6, Reload: true}}, 6, []string{"A"}},
		{"no stop between, todo first", []json.RawMessage{rvMove(5, "in_progress", nil), rvMove(6, "todo", nil)}, []intake.IssueHint{nativeLifecycleHint(rvChild, 4)}, 6, []string{"A"}},
		{"own park between, todo first", []json.RawMessage{rvMove(5, "backlog", nil), rvMove(6, "todo", nil)}, []intake.IssueHint{nativeLifecycleHint(rvChild, 4)}, 6, []string{"A"}},
		{"own park between, park first", []json.RawMessage{rvMove(5, "backlog", nil), rvMove(6, "todo", nil)}, []intake.IssueHint{nativeLifecycleHint(rvChild, 5)}, 6, []string{"A"}},
		{"own park between, reload", []json.RawMessage{rvMove(5, "backlog", nil), rvMove(6, "todo", nil)}, []intake.IssueHint{{Issue: rvChild, Revision: 6, Reload: true}}, 6, []string{"A"}},
		{"notice before a second close, todo first", []json.RawMessage{rvNotice(5, rvRoot, 9), rvClose(6), rvResult(7, "result.recorded", rvResultB), rvReopen(8)},
			[]intake.IssueHint{nativeLifecycleHint(rvChild, 4)}, 8, []string{"B"}},
		{"notice before a second close, notice first", []json.RawMessage{rvNotice(5, rvRoot, 9), rvClose(6), rvResult(7, "result.recorded", rvResultB), rvReopen(8)},
			[]intake.IssueHint{{Issue: rvChild, Kind: intake.StopReachedEventType, Event: 1005, Revision: 5}}, 8, []string{"B"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRvRig(t, tc.todo, "todo", append(slices.Clone(head), tc.log...)...)
			r.runningTeam(t)
			for _, hint := range tc.first {
				_ = r.deliver(t, hint)
			}
			r.state(t, "after the first delivery")
			for seq := int64(4); seq <= tc.todo; seq++ {
				if seq == 5 && tc.log[0] != nil && (tc.todo == 8 || tc.name == "control notice between, todo first") {
					_ = r.deliver(t, intake.IssueHint{Issue: rvChild, Kind: intake.StopReachedEventType, Event: 1005, Revision: 5})
				} else if seq != 6 && seq != 7 || tc.todo == 6 {
					_ = r.deliver(t, nativeLifecycleHint(rvChild, seq))
				}
			}
			got := r.state(t, "after every event")
			if want := []string{"architect", "implementer", "merger", "planner", "reviewer", "tester"}; !slices.Equal(r.ends(t), want) {
				t.Errorf(t.Name()+": OLDER_TEAM_NOT_ENDED: %v", r.ends(t))
			}
			if got.Generation != 2 || got.ReadmittedSeq != tc.todo || got.StoppedBy != "" {
				t.Errorf(t.Name()+": WRONG_RUN: want generation 2 on todo %d", tc.todo)
			}
			if !slices.Equal(r.checks(t), tc.checks) {
				t.Errorf(t.Name()+": WRONG_CHECKS: %v, want %v", r.checks(t), tc.checks)
			}
		})
	}
}

func TestRvAStopThatTheWalkClaimedBeforeItsNotice(t *testing.T) {
	t.Parallel()
	events := []json.RawMessage{rvMove(1, "in_progress", nil), rvNotice(2, rvOther, 5), rvClose(3), rvResult(4, "result.recorded", rvResultA), rvReopen(5), rvNotice(6, rvRoot, 9)}
	notice := intake.IssueHint{Issue: rvChild, Kind: intake.StopReachedEventType, Event: 1006, Revision: 6}
	for _, tc := range []struct {
		name    string
		receipt bool
		hints   []intake.IssueHint
	}{
		{"control no receipt, todo first", false, []intake.IssueHint{nativeLifecycleHint(rvChild, 5), notice}},
		{"receipt, todo first", true, []intake.IssueHint{nativeLifecycleHint(rvChild, 5), notice}},
		{"receipt, notice first", true, []intake.IssueHint{notice, nativeLifecycleHint(rvChild, 5)}},
		{"receipt, reload", true, []intake.IssueHint{{Issue: rvChild, Revision: 6, Reload: true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRvRig(t, 2, "in_progress", events...)
			r.exec(t, `update issues set phase = 'implementing', status = 'in_progress', dispatch_status = 'in_progress',
				last_dispatch_seq = 1, closed_on_checks_at = null where key = $1`, rvChild)
			_ = r.deliver(t, intake.IssueHint{Issue: rvChild, Kind: intake.StopReachedEventType, Event: 1002, Revision: 2})
			if got := r.state(t, "held by the other ancestor"); got.StoppedBy != rvOther {
				t.Fatal("premise: the other ancestor holds the child")
			}
			if tc.receipt {
				r.exec(t, `insert into issue_stops_seen (issue, by_key, by_seq, seen_at) values ($1, $2, 9, now())`, rvChild, rvRoot)
			}
			r.at(6, "todo", true)
			for range 2 {
				for _, hint := range tc.hints {
					if err := r.deliver(t, hint); err != nil {
						t.Errorf(t.Name()+": FAILS_ON_THE_STORED_STATE: %v", err)
					}
				}
			}
			if got := r.state(t, "after every event"); got.StoppedBy == "" {
				t.Errorf(t.Name()+": UNHELD_AFTER_STORED_STOP: %+v", got)
			}
		})
	}
}

func TestRvACheckThatFailedAfterTheReopen(t *testing.T) {
	t.Parallel()
	for _, late := range []bool{false, true} {
		t.Run(map[bool]string{false: "todo on time", true: "todo late"}[late], func(t *testing.T) {
			t.Parallel()
			r := newRvRig(t, 4, "todo", rvMove(1, "in_progress", nil), rvClose(2), rvResult(3, "result.recorded", rvResultA), rvReopen(4),
				rvResult(5, "result.recorded", rvResultB))
			if late {
				r.at(5, "todo", true)
			}
			_ = r.deliver(t, nativeLifecycleHint(rvChild, 4))
			r.at(5, "todo", true)
			_ = r.deliver(t, intake.IssueHint{Issue: rvChild, Kind: "result.recorded", Event: 1005, Revision: 5})
			r.state(t, "after both")
			if got := r.checks(t); !slices.Equal(got, []string{"A"}) {
				t.Errorf(t.Name()+": WRONG_CHECKS: %v, want only A", got)
			}
		})
	}
}

func TestRvTheListingAndTheNoticeOfASupersededTodoAgree(t *testing.T) {
	t.Parallel()
	for _, listing := range []bool{false, true} {
		t.Run(map[bool]string{false: "notice", true: "listing"}[listing], func(t *testing.T) {
			t.Parallel()
			r := newRvRig(t, 6, "todo", rvMove(1, "in_progress", nil), rvClose(2), rvResult(3, "result.recorded", rvResultA), rvReopen(4),
				rvMove(5, "todo", map[string]any{"parent": "LEGION-382", "changed": []string{"parent"}}),
				rvMove(6, "todo", map[string]any{"changed": []string{"parent"}}))
			if listing {
				r.list(t)
			} else {
				_ = r.deliver(t, nativeLifecycleHint(rvChild, 4))
			}
			if got := r.state(t, "after it"); got.Generation != 1 && len(r.checks(t)) == 0 {
				t.Errorf(t.Name()+": RUN_WITHOUT_ITS_CHECK: generation %d", got.Generation)
			}
		})
	}
}

func TestRvALabelTakenAwayAndGivenBack(t *testing.T) {
	t.Parallel()
	for _, late := range []bool{false, true} {
		t.Run(map[bool]string{false: "in order", true: "todo late"}[late], func(t *testing.T) {
			t.Parallel()
			r := newRvRig(t, 4, "todo", rvMove(1, "in_progress", nil), rvClose(2), rvResult(3, "result.recorded", rvResultA), rvReopen(4),
				rvMove(5, "in_progress", nil),
				rvMove(6, "in_progress", map[string]any{"changed": []string{"labels"}, "labels": []string{}, "legion_label_change": "removed"}),
				rvMove(7, "in_progress", map[string]any{"changed": []string{"labels"}, "legion_label_change": "added"}))
			if late {
				r.at(7, "in_progress", true)
				for _, seq := range []int64{4, 5, 6, 7} {
					_ = r.deliver(t, nativeLifecycleHint(rvChild, seq))
				}
			} else {
				for _, step := range []struct {
					seq     int64
					status  string
					labeled bool
				}{{4, "todo", true}, {5, "in_progress", true}, {6, "in_progress", false}, {7, "in_progress", true}} {
					r.at(step.seq, step.status, step.labeled)
					_ = r.deliver(t, nativeLifecycleHint(rvChild, step.seq))
					r.state(t, "in order")
				}
			}
			if got := r.state(t, "at the end"); got.StoppedBy == "" {
				t.Errorf(t.Name()+": NOT_HELD: the label was given back with no later todo: %+v", got.Generation)
			}
		})
	}
}

func TestRvEachPathCarriesTheCheckOfAMissedClose(t *testing.T) {
	t.Parallel()
	for _, listing := range []bool{false, true} {
		t.Run(map[bool]string{false: "reload", true: "listing"}[listing], func(t *testing.T) {
			t.Parallel()
			r := newRvRig(t, 6, "todo", rvMove(1, "in_progress", nil), rvClose(2), rvResult(3, "result.recorded", rvResultA), rvReopen(4),
				rvMove(5, "in_progress", nil), rvMove(6, "todo", nil))
			r.runningTeam(t)
			if listing {
				r.list(t)
			} else {
				_ = r.deliver(t, intake.IssueHint{Issue: rvChild, Revision: 6, Reload: true})
			}
			if got := r.state(t, "after it"); got.Generation != 2 || !slices.Equal(r.checks(t), []string{"A"}) {
				t.Errorf(t.Name()+": RUN_WITHOUT_ITS_CHECK: generation %d, checks %v", got.Generation, r.checks(t))
			}
		})
	}
}

func TestRvAReopenUnderATreeThatLingers(t *testing.T) {
	t.Parallel()
	for _, lingers := range []bool{false, true} {
		t.Run(map[bool]string{false: "control live tree", true: "the root left the workflow"}[lingers], func(t *testing.T) {
			t.Parallel()
			r := newRvRig(t, 5, "todo", rvMove(1, "in_progress", nil), rvClose(2), rvResult(3, "result.recorded", rvResultA), rvReopen(4),
				rvMove(5, "todo", map[string]any{"changed": []string{"title"}}))
			if lingers {
				r.exec(t, `update issues set phase = 'done', status = 'done', dispatch_status = 'done', linger_until = now() + interval '1 hour' where key = $1`, rvRoot)
			}
			for _, hint := range []intake.IssueHint{nativeLifecycleHint(rvChild, 4), nativeLifecycleHint(rvChild, 4), {Issue: rvChild, Revision: 5, Reload: true}} {
				if err := r.deliver(t, hint); err != nil {
					t.Errorf(t.Name()+": FAILS_ON_THE_STORED_STATE: %v", err)
				}
			}
			r.state(t, "after it")
			t.Logf(t.Name()+": todo applied=%t", r.applied(t, 4))
		})
	}
}

// TestRvEveryEventInOrder is the reference: the older team runs and each event comes when it is stored.
func TestRvEveryEventInOrder(t *testing.T) {
	t.Parallel()
	head := []json.RawMessage{rvMove(1, "in_progress", nil), rvClose(2), rvResult(3, "result.recorded", rvResultA), rvReopen(4)}
	for _, tc := range []struct {
		name string
		log  []json.RawMessage
	}{
		{"no stop between", []json.RawMessage{rvMove(5, "in_progress", nil), rvMove(6, "todo", nil)}},
		{"own park between", []json.RawMessage{rvMove(5, "backlog", nil), rvMove(6, "todo", nil)}},
		{"notice before a second close", []json.RawMessage{rvNotice(5, rvRoot, 9), rvClose(6), rvResult(7, "result.recorded", rvResultB), rvReopen(8)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log := append(slices.Clone(head), tc.log...)
			r := newRvRig(t, 1, "in_progress", log...)
			r.runningTeam(t)
			status := "in_progress"
			for i, raw := range log[1:] {
				seq := int64(i + 2)
				var event struct {
					Type    string `json:"type"`
					Payload struct {
						Status string `json:"status"`
					} `json:"payload"`
				}
				if err := json.Unmarshal(raw, &event); err != nil {
					t.Fatal(err)
				}
				if event.Type == "issue.updated" || event.Type == "issue.closed" {
					status = event.Payload.Status
				}
				r.at(seq, status, true)
				hint := intake.IssueHint{Issue: rvChild, Kind: event.Type, Event: 1000 + seq, Revision: seq}
				hint.Lifecycle = event.Type == "issue.updated" || event.Type == "issue.closed"
				_ = r.deliver(t, hint)
				r.state(t, "in order")
			}
		})
	}
}
