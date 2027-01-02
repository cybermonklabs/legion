package admit

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestNativeReopenCarriesItsRequestIndependentlyOfTheLateFailure(t *testing.T) {
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	const root, result = "LEGION-REOPEN-SCOPE", "a45df778-7cbd-44bf-88a8-904d3f019d26"
	const older = "46b9281f-d609-45a2-b310-a6c77ed36863"
	const scope = "Change only the published handover instructions."
	putIssue(t, pool, record.Issue{
		Key: root, Tree: root, Project: testProject, Title: "reopen", Rank: "A", HandedOver: true,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Done,
		Generation: 3, Status: "done", DispatchStatus: "done", LastDispatchSeq: 15, ClosedOnChecksAt: new(fixedNow),
	})
	if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		records := record.NewStore()
		olderID, err := records.PutDefect(ctx, tx, record.Defect{
			Issue: root, Generation: 2, Kind: record.DefectKindCheck, Text: "Failed result " + older,
			Check: "document", Result: older, ReportedAt: fixedNow.Add(-time.Minute),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := records.CarryDefects(ctx, tx, root, 3, "", []int64{olderID}); err != nil {
			t.Fatal(err)
		}
		_, err = records.PutDefect(ctx, tx, record.Defect{
			Issue: root, Generation: 3, Kind: record.DefectKindCheck, Text: "Failed result " + result,
			Check: "document", Result: result, ReportedAt: fixedNow,
		})
		if err != nil {
			t.Fatal(err)
		}
		started, err := admission.engine.StartRequestedChange(ctx, tx, root, workflow.Request{
			Requester: record.RequesterPerson, Person: "alice", Text: scope,
		}, workflow.ChangePlace{Tree: root})
		if err != nil || started == nil {
			t.Fatalf("start the authorized change: %+v, %v", started, err)
		}
		kept, err := record.NewStore().OpenDefects(ctx, tx, root)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(kept, func(d record.Defect) bool {
			return d.Kind == record.DefectKindRequest && d.Text == scope && d.Person == "alice" && d.CarriedBy == started.Generation
		}) || !slices.ContainsFunc(kept, func(d record.Defect) bool {
			return d.Kind == record.DefectKindCheck && d.Result == result && d.CarriedBy == started.Generation
		}) {
			t.Fatalf("the new change lost the distinct request or recorded failure: %+v", kept)
		}
		if prior, err := records.Defect(ctx, tx, root, olderID); err != nil || prior == nil || !prior.Open() || prior.CarriedBy != 3 {
			t.Fatalf("prior check result = %+v, %v; want it still open and carried only by generation 3", prior, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	brief := architectStart(t, pool, admission, root, "")
	if !strings.Contains(brief, scope) || !strings.Contains(brief, result) || strings.Contains(brief, older) ||
		strings.Contains(brief, "reopened for the following check failures") {
		t.Fatalf("the first brief did not keep the request and prior result distinct: %s", brief)
	}
}

func TestNativeVerifiedReopenKeepsReadmissionWithoutALateFailure(t *testing.T) {
	pool := migratedPool(t)
	admission := quiet(t, 1)
	const root = "LEGION-897"
	const reopenSeq = 16
	putIssue(t, pool, record.Issue{
		Key: root, Tree: root, Project: testProject, Title: "reopen without a retained failure", Rank: "A", HandedOver: true,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Done,
		Generation: 3, Status: "todo", DispatchStatus: "todo", LastDispatchSeq: reopenSeq, TodoMoveSeq: reopenSeq, ClosedOnChecksAt: new(fixedNow),
	})
	ctx := intake.WithTaskRootReopen(pg.InClass(t.Context(), pg.ClassFacts), root, reopenSeq)
	if err := store.Transact(ctx, testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		started, err := admission.engine.StartRequestedChange(ctx, tx, root, workflow.Request{
			Requester: record.RequesterPerson, Person: "alice", Text: "Update the handover text.",
		}, workflow.ChangePlace{Tree: root})
		if err != nil || started == nil {
			t.Fatalf("start the authorized change: %+v, %v", started, err)
		}
		if got := started.Readmitted(); got == nil || got.Issue != root || got.Seq != reopenSeq || started.Generation != 4 {
			t.Fatalf("verified reopen without a retained failure has generation %d and readmission %+v, want 4 and %s/%d",
				started.Generation, got, root, reopenSeq)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestVerifiedReopenRecordsUncertainPriorMerge(t *testing.T) {
	const priorSeq, reopenSeq = 15, 16
	incomplete := record.Merge{Repo: "acme/widgets", Number: 42, Base: "main", SHA: "evidence-commit"}
	for _, tc := range []struct {
		name      string
		merge     record.Merge
		confirmed bool
		want      int
	}{
		{name: "saved merge with missing head", merge: incomplete, want: 1},
		{name: "complete saved merge", merge: record.Merge{Repo: "acme/widgets", Number: 42, Base: "main", Head: "complete-head", SHA: "evidence-commit"}},
		{name: "person confirmed non-merge", merge: incomplete, confirmed: true},
		{name: "no evidence that the document-only close used a merge"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 1)
			const root = "LEGION-898"
			const request = "person alice set LEGION-898 to todo (issue.updated, Dispatch sequence 16)"
			putIssue(t, pool, record.Issue{
				Key: root, Tree: root, Project: testProject, Title: "export follow-up", Rank: "A", HandedOver: true,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Done,
				Generation: 3, Status: "done", DispatchStatus: "done", LastDispatchSeq: priorSeq, ClosedOnChecksAt: new(fixedNow),
			})
			ctx := pg.InClass(t.Context(), pg.ClassFacts)
			if err := store.Transact(ctx, testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
				if err := testpg.TakeExclusive(ctx, tx); err != nil {
					return err
				}
				records := record.NewStore()
				if tc.merge.Merged() {
					if saved, err := records.PutMergeSnapshot(ctx, tx, root, tc.merge); err != nil || !saved {
						t.Fatalf("seed the previous merge: saved %t, %v", saved, err)
					}
				}
				if tc.confirmed {
					if err := records.ConfirmNeverMerged(ctx, tx, root); err != nil {
						return err
					}
					if history, err := records.MergeHistoryOf(ctx, tx, root); err != nil || !history.MissingMetadata {
						t.Fatalf("the confirmed non-merge fixture must also have incomplete prior merge evidence: %+v, %v", history, err)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			reopen := intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: reopenSeq, Type: "issue.updated", Status: "todo",
				Title: "export follow-up", Rank: "A", HandedOver: true, PersonActor: "alice", StatusChanged: true}
			reopened := intake.WithTaskRootReopen(t.Context(), root, reopenSeq)
			if _, err := applyRankedFact(t, reopened, pool, "dispatch", "verified-reopen", reopen, admission.engine, admission); err != nil {
				t.Fatalf("apply the verified reopen: %v", err)
			}
			if got := issue(t, pool, root); got.Generation != 4 || got.LastDispatchSeq != reopenSeq || got.ReadmittedSeq != reopenSeq {
				t.Fatalf("the verified reopen did not readmit at generation 4 and sequence %d: %+v", reopenSeq, got)
			}
			var count, controller int
			var body []byte
			if err := pool.QueryRow(ctx, `select count(*) filter (where kind = 'merge_uncertain'),
				count(*) filter (where kind = 'controller_notice' and payload->>'kind' = 'merge-unread'),
				coalesce(max(payload::text) filter (where kind = 'merge_uncertain'), '')
				from outbox where issue = $1`, root).Scan(&count, &controller, &body); err != nil {
				t.Fatal(err)
			}
			if count != tc.want || controller != 0 {
				t.Fatalf("the reopen kept %d uncertain merges and %d controller copies, want %d and zero", count, controller, tc.want)
			}
			if tc.want == 1 {
				var kept record.MergeUncertain
				if err := json.Unmarshal(body, &kept); err != nil {
					t.Fatal(err)
				}
				if kept.ReopenSeq != reopenSeq || kept.Request != request || kept.Person != "alice" ||
					kept.Requester != record.RequesterPerson || kept.Repo != "acme/widgets" ||
					!slices.Equal(kept.Missing, []string{"head"}) || kept.Evidence.Merge != incomplete {
					t.Fatalf("the reopen did not preserve the authorized request and incomplete merge: %+v", kept)
				}
			}
		})
	}
}
