package daemon

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAPersonsFirstReviewIsKeptDuringALabelStop(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		state    string
		event    string
		decision record.DecisionKind
	}{
		{"approval", "approved", "artifact.approved", record.DecisionDesignApproved},
		{"changes request", "changes_requested", "artifact.changes_requested", record.DecisionDesignChangesRequested},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			r := newPersonHandoverRig(t, 1)
			recordOutboxWrites(t, r.pool)
			r.boot()
			root := r.create(asSession, "Reconcile the depot inventory", map[string]any{"labels": []string{dispatch.LegionLabel}})
			r.admit(root.Key)
			initial := r.record(root.Key)
			records := record.NewStore()
			kept := func() []record.ParkedDecision {
				t.Helper()
				rows, err := store.ReadOnly(ctx, r.pool, "read the decisions kept for the label-stopped root", func(ctx context.Context, tx pgx.Tx) ([]record.ParkedDecision, error) {
					return records.ParkedDecisions(ctx, tx, root.Key)
				})
				if err != nil {
					t.Fatal(err)
				}
				return rows
			}
			gates, err := store.ReadOnly(ctx, r.pool, "read the root's design gates", func(ctx context.Context, tx pgx.Tx) (map[record.DesignStep]record.DesignGate, error) {
				return records.GatesOf(ctx, tx, root.Key)
			})
			if err != nil || len(gates) != 0 || len(kept()) != 0 || len(coldBootRootStarts(t, r, root.Key)) != 1 {
				t.Fatalf("premise: the root must have one start, no design gate and no kept review, gates=%+v, error=%v", gates, err)
			}

			stopped := r.addLabel(root.Key, asPerson, "inventory")
			stop := r.newestEvent(root.Key, "issue.updated", func(event scratchEvent) bool { return event.Seq == stopped.LastSeq })
			r.applied(stop)
			testwait.Eventually(t, "the daemon to record the root's label stop", func() bool {
				local := r.record(root.Key)
				return local.StoppedBy == root.Key && local.StopSeq == stop.Seq
			})
			if slices.Contains(stopped.Labels, dispatch.LegionLabel) {
				t.Fatalf("premise: the root still has the Legion label: %+v", stopped)
			}
			statusRows := func() int {
				t.Helper()
				var count int
				if err := r.pool.QueryRow(ctx, `select count(*) from outbox_written where issue = $1 and kind = 'dispatch_status'`, root.Key).Scan(&count); err != nil {
					t.Fatal(err)
				}
				return count
			}
			writesBefore := statusRows()
			held := func(step string) {
				t.Helper()
				row := r.record(root.Key)
				if row.StoppedBy != root.Key || row.StopSeq != stop.Seq || row.Generation != initial.Generation ||
					len(coldBootRootStarts(t, r, root.Key)) != 1 || statusRows() != writesBefore || r.issue(root.Key).Status != stopped.Status {
					t.Fatalf("%s advanced the stopped root before the person's Todo: %+v", step, row)
				}
			}

			var review scratchReview
			dispatchCallAs(t, r.baseURL, http.MethodPost, "/api/v2/artifacts/"+root.PrimaryArtifactID+"/reviews",
				map[string]any{"state": tc.state, "reason": "Identify who checks the depot records."}, &review, asPerson)
			if review.State != tc.state || review.Actor != (scratchActor{Kind: "user", ID: "smoke"}) || review.Version <= 0 || review.CreatedAt.IsZero() {
				t.Fatalf("premise: Dispatch did not record the direct review: %+v", review)
			}
			reviewed := r.newestEvent(root.Key, tc.event, nil)
			r.applied(reviewed)
			held("the direct review")
			matches := func(got record.DecisionMark) bool {
				return got.Issue == root.Key && got.Ref == dispatch.DocumentRef(root.Key, true, "") && got.Decision == tc.decision &&
					got.Actor == "user:smoke" && got.At.Equal(review.CreatedAt) && got.Seq == reviewed.Seq &&
					got.Artifact == root.PrimaryArtifactID && got.Version == review.Version
			}
			if rows := kept(); len(rows) != 1 || !matches(rows[0].Mark()) {
				t.Fatalf("the unlabelled root kept %+v, want the original %s at sequence %d", rows, tc.decision, reviewed.Seq)
			}

			restored := r.addLabel(root.Key, asPerson, dispatch.LegionLabel)
			relabelled := r.newestEvent(root.Key, "issue.updated", func(event scratchEvent) bool { return event.Seq == restored.LastSeq })
			basisDispatchEventHandled(t, r.scratch.natsURL, r.cfg.Project, root.Key, relabelled)
			held("restoring the label")
			todo := r.setStatus(root.Key, "todo")
			testwait.Eventually(t, "the person's Todo to queue the next architect", func() bool {
				return len(coldBootRootStarts(t, r, root.Key)) >= 2
			})
			starts := coldBootRootStarts(t, r, root.Key)
			if local := r.record(root.Key); local.StoppedBy != "" || local.ReadmittedSeq != todo.LastSeq || len(starts) != 2 ||
				starts[1].Generation != initial.Generation+1 || starts[1].Kept == nil || len(starts[1].Kept.Decisions) != 1 ||
				!matches(starts[1].Kept.Decisions[0]) {
				t.Fatalf("the person's Todo at %d left %+v and starts %+v, want one new architect carrying the review at %d", todo.LastSeq, local, starts, reviewed.Seq)
			}
		})
	}
}
