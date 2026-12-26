package workflow

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	stopRoot       = "LEGION-208"
	stopChild      = "LEGION-209"
	stopGrandchild = "LEGION-210"
)

type stopRig struct {
	t      *testing.T
	pool   *pgxpool.Pool
	engine *Engine
	apply  func(id string, fact intake.Fact) intake.Result
}

func newStopRig(t *testing.T, grandchildAt phase.Phase, grandchildStatus string, childLabelled bool) *stopRig {
	t.Helper()
	pool := migratedPool(t)
	now := time.Date(2026, 11, 4, 4, 0, 0, 0, time.UTC)
	engine := New(record.NewStore(), Config{Project: "LEGION", Linger: time.Hour, ProductionCheckBound: 48 * time.Hour,
		Clock: func() time.Time { return now }}, nil, testCore)
	root, child := stopRoot, stopChild
	seedAt(t, pool, record.Issue{Key: stopRoot, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: stopRoot, Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 7,
		Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true}, phase.Implementing)
	seedAt(t, pool, record.Issue{Key: stopChild, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: stopRoot, Parent: &root, Project: "LEGION", Title: "child", Phase: phase.Implementing, Generation: 7,
		Status: "in_progress", DispatchStatus: "in_progress", Rank: "V1", LastDispatchSeq: 1, HandedOver: childLabelled}, phase.Implementing)
	seedAt(t, pool, record.Issue{Key: stopGrandchild, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: stopRoot, Parent: &child, Project: "LEGION", Title: "grandchild", Phase: grandchildAt, Generation: 7,
		Status: grandchildStatus, DispatchStatus: grandchildStatus, Rank: "V2", LastDispatchSeq: 1}, grandchildAt)
	seedTreeLifecycle(t, pool, stopRoot)
	return &stopRig{t: t, pool: pool, engine: engine, apply: applyFacts(t, pool, engine)}
}

func (r *stopRig) claimOf(issue string, role claim.Role) string {
	r.t.Helper()
	token := treeRoleToken(r.t, issue, role)
	session := "ses-" + issue + "-" + string(role)
	if _, err := r.pool.Exec(r.t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', $2, $3, $4, 7, $5, $6, $7, 0, 0, 0, 0)`,
		string(token), stopRoot, issue, string(role), session, "/sessions/"+session+".jsonl", string(supervise.StateWorking)); err != nil {
		r.t.Fatalf("seed the %s claim of %s: %v", role, issue, err)
	}
	return token
}

func (r *stopRig) move(id, key, status, parent string, labelled bool, seq int64) {
	r.t.Helper()
	kind := "issue.updated"
	if status == record.DoneStatus {
		kind = "issue.closed"
	}
	r.apply(id, intake.DispatchIssue{Key: key, ResolvedRepo: "sjawhar/legion", Seq: seq, Type: kind, Status: status, Title: key,
		Parent: parent, Rank: "U", HandedOver: labelled, PersonActor: "smoke"})
	recordTheStatusAMoveShows(r.t, r.pool, key, status)
}

func (r *stopRig) wantStopped(key, why string) {
	r.t.Helper()
	if got := issueRecord(r.t, r.pool, key); record.InWorkflow(*got) {
		r.t.Fatalf("%s stands at %s with status %s, in the workflow: %s", key, got.Phase, got.Status, why)
	}
}

func (r *stopRig) wantNoHandOver(key, why string) {
	r.t.Helper()
	if fences := handoverFences(r.t, r.pool); slices.Contains(fences, key) {
		r.t.Fatalf("the hand-over fences after the linger's end are %v, want none for %s: %s", fences, key, why)
	}
}

func TestALabelRemovalNamesNoStatusThePersonDidNotSet(t *testing.T) {
	t.Parallel()
	rig := newStopRig(t, phase.Implementing, "in_progress", true)
	rig.claimOf(stopChild, claim.RoleImplementer)
	rig.claimOf(stopGrandchild, claim.RoleImplementer)
	rig.apply("child-unlabelled", intake.DispatchIssue{Key: stopChild, ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated",
		Status: "in_progress", Title: "child", Parent: stopRoot, Rank: "V1", PersonActor: "smoke"})
	rig.wantStopped(stopChild, "the removal of its legion label stops it")
	var said []string
	for _, notice := range noticesOf(t, rig.pool, stopChild, "child-status") {
		said = append(said, notice.Reason)
	}
	for _, key := range []string{stopChild, stopGrandchild} {
		for _, end := range superviseRowsOf(t, rig.pool, key, "end_session") {
			said = append(said, end.Reason)
		}
	}
	if len(said) < 3 {
		t.Fatalf("the label removal said %q, want the child's status notice and an end of each issue's implementer", said)
	}
	for _, words := range said {
		if strings.Contains(words, stopChild+" is ") {
			t.Errorf("the label removal said %q, want it to name no status the person did not set", words)
		}
	}
}

func TestARootReleasedForWantOfASlotStopsNoMember(t *testing.T) {
	t.Parallel()
	rig := newStopRig(t, phase.Implementing, "in_progress", false)
	root := issueRecord(t, rig.pool, stopRoot)
	applyInTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		return rig.engine.LeaveUnslotted(ctx, tx, *root)
	})
	for _, key := range []string{stopChild, stopGrandchild} {
		got := issueRecord(t, rig.pool, key)
		if got.StoppedBy != "" || got.Phase == phase.Done {
			t.Errorf("%s after its labelled root lost its slot stands at %s, stopped by %q; want its run kept for the root's return: capacity is no stop",
				key, got.Phase, got.StoppedBy)
		}
		for _, end := range superviseRowsOf(t, rig.pool, key, "end_session") {
			if end.Release {
				t.Errorf("the end of %s's %s after the root lost its slot asks for a release, want a plain stop", key, end.Role)
			}
		}
	}
}
