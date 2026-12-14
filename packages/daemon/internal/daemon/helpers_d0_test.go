package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// giveRootPlan writes the plan of root's generation that completes its design (record.ReadDesigned):
// the project's default steps as one task, serving no block. It names no giver, so no first step
// passes it over as an earlier owner's.
func giveRootPlan(ctx context.Context, tx pgx.Tx, records record.Store, root record.Issue) error {
	return putServingPlan(ctx, tx, records, root, nil)
}

// gatePublishProject is the Dispatch project the publication tests record under. The outbox scopes
// a row to its issue key's prefix (record.Store.DueRows), so the project the runner claims for and
// the keys the records carry are one.
const gatePublishProject = "LEGION"

// gatePublishDispatch is a Dispatch that takes every write and answers every read with nothing:
// the client a publication test embeds and overrides the one call it watches on.
type gatePublishDispatch struct {
	noArtifacts
	// t is the test IssueEvent fails, since the fake serves no stored Dispatch event
	// (dispatchtest.NoStoredEvents); a rig that hands the fake to a consumer sets it.
	t testing.TB
}

func (d *gatePublishDispatch) PutStep(context.Context, string, string, dispatch.StepWrite) error {
	return nil
}

func (d *gatePublishDispatch) PutStepRating(context.Context, string, string, dispatch.StepWrite, dispatch.PlanRating) error {
	return nil
}

func (d *gatePublishDispatch) PutStepExperiment(context.Context, string, string, dispatch.StepWrite, dispatch.StepExperiment) error {
	return nil
}

func (d *gatePublishDispatch) PutPlan(context.Context, string, string, dispatch.PlanWrite) error {
	return nil
}

func (d *gatePublishDispatch) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}
func (d *gatePublishDispatch) ListChildren(context.Context, string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}
func (d *gatePublishDispatch) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	return dispatch.Issue{Key: key}, nil
}
func (d *gatePublishDispatch) SetStatusAt(context.Context, dispatch.Issue, string) (dispatch.Issue, error) {
	return dispatch.Issue{}, nil
}
func (d *gatePublishDispatch) SetAcceptanceStatus(context.Context, dispatch.AcceptanceWrite) (dispatch.Issue, error) {
	return dispatch.Issue{}, nil
}
func (d *gatePublishDispatch) SetStatusMarked(ctx context.Context, issue dispatch.Issue, status, _ string, _ int) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, issue, status)
}
func (d *gatePublishDispatch) ReleaseClaim(context.Context, string) error { return nil }
func (d *gatePublishDispatch) HandOver(context.Context, dispatch.Issue, string) error {
	return errors.New("gatePublishDispatch takes no hand-over")
}
func (d *gatePublishDispatch) PostMessage(context.Context, string, string, string) error { return nil }
func (d *gatePublishDispatch) MessageBodiesSince(context.Context, string, time.Time) ([]string, error) {
	return nil, nil
}
func (d *gatePublishDispatch) EventsAfter(context.Context, string, int64) ([]json.RawMessage, error) {
	return nil, nil
}
func (d *gatePublishDispatch) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(d.t, "gatePublishDispatch", key, id)
}
func (d *gatePublishDispatch) ProjectEvent(_ context.Context, project string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(d.t, "gatePublishDispatch", project, id)
}
func (d *gatePublishDispatch) Approval(context.Context, string) (dispatch.Approval, error) {
	return dispatch.Approval{}, nil
}
func (d *gatePublishDispatch) Handoff(context.Context, string) (dispatch.Handoff, error) {
	return dispatch.Handoff{}, nil
}
func (d *gatePublishDispatch) WebhookAppInstalled(context.Context, string) (bool, error) {
	return true, nil
}
func (d *gatePublishDispatch) ArtifactChanges(context.Context, string, int, int) (dispatch.ArtifactChanges, error) {
	return dispatch.ArtifactChanges{}, nil
}
func (d *gatePublishDispatch) ApprovedVersionBefore(context.Context, string, int) (int, []dispatch.Review, error) {
	return 0, nil, nil
}
func (d *gatePublishDispatch) PutGatedSteps(context.Context, string, []string) error { return nil }

// noticesOfKind is every notice of kind the outbox holds keyed by issue, oldest first, delivered
// or not: what the daemon told an architect, as a rig reads it.
func noticesOfKind(t *testing.T, pool *store.Pool, issue string, kind record.NoticeKind) []record.Notice {
	t.Helper()
	return noticesIn(t, pool, "outbox", issue, kind)
}

// noticesIn is every notice of kind that table holds keyed by issue, or of every kind where kind
// is "", oldest first: the outbox itself (noticesOfKind) or its record of every row written
// (outbox_written, writtenNotices).
func noticesIn(t *testing.T, pool *store.Pool, table, issue string, kind record.NoticeKind) []record.Notice {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select payload from `+table+` where kind = $1 and issue = $2
		and ($3::text = '' or payload->>'kind' = $3) order by id`, string(record.OutboxKindNotice), issue, string(kind))
	if err != nil {
		t.Fatalf("read the %s notices of %s in %s: %v", kind, issue, table, err)
	}
	defer rows.Close()
	var notices []record.Notice
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("scan a %s notice of %s in %s: %v", kind, issue, table, err)
		}
		var notice record.Notice
		if err := json.Unmarshal(payload, &notice); err != nil {
			t.Fatalf("decode a %s notice of %s in %s: %v", kind, issue, table, err)
		}
		notices = append(notices, notice)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the %s notices of %s in %s: %v", kind, issue, table, err)
	}
	return notices
}

// moveRecord stands key's record in phase to (seedIssueAt), once every write the daemon queued
// on key has run and every admission pass it owes has been paid: a phase the rig runs no agent
// to reach. Its task and its runs move with it.
func (r *personHandoverRig) moveRecord(key string, to phase.Phase) {
	t := r.t
	t.Helper()
	r.dispatchRowsDone(key)
	r.quiet(key)
	passes := r.owedPasses
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		passes.mu.Lock()
		defer passes.mu.Unlock()
		return passes.owed <= passes.paid
	}) {
		t.Fatalf("the daemon still owes an admission pass before moving %s to %s", key, to)
	}
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return fmt.Errorf("read the record of %s: %v", key, err)
		}
		_, err = seedIssueAt(ctx, tx, records, *issue, to)
		return err
	}); err != nil {
		t.Fatalf("record %s in %s: %v", key, to, err)
	}
}
