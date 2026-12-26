package admit

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestNativeVerifyingRootKeepsVerifiedAndManualCloseDistinct(t *testing.T) {
	for _, verified := range []bool{false, true} {
		name := "manual"
		if verified {
			name = "verified"
		}
		t.Run(name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			admission.engine.UseTaskSynchronize()
			const root = "LEGION-CLOSE-KIND"
			putIssue(t, pool, record.Issue{
				Key: root, Tree: root, Project: testProject, Title: name, Rank: "A", HandedOver: true,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Phase: phase.Verifying, OwnState: record.IssueVerifying, Generation: 3,
				Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: 15,
			})
			var requestID int64
			inTx(t, pool, func(tx pgx.Tx) {
				var err error
				requestID, err = record.NewStore().PutDefect(t.Context(), tx, record.Defect{
					Issue: root, Generation: 3, Kind: record.DefectKindRequest,
					Text: "A separately kept request", Role: record.RequesterPerson, Person: "alice", ReportedAt: fixedNow,
				})
				if err != nil {
					t.Fatal(err)
				}
			})
			fact := intake.DispatchIssue{
				Key: root, Type: "issue.closed", Seq: 16, Status: "done", StatusChanged: true, Title: name, Rank: "A",
				HandedOver: true, ResolvedRepo: "acme/widgets", PersonActor: "alice",
			}
			if verified {
				fact.VerifiedCloseAt = new(fixedNow)
			}
			apply(t, pool, admission, "dispatch-16", fact, admission.engine)
			if got := issue(t, pool, root); got.Status != "done" || (got.ClosedOnChecksAt != nil) != verified {
				t.Fatalf("close status or disposition was lost: %+v", got)
			}
			var manualNotice bool
			for _, effect := range effects(t, pool) {
				post, ok := effect.payload.(record.MessagePost)
				manualNotice = manualNotice || ok && strings.Contains(post.Body, "A person closed "+root)
			}
			var open bool
			inTx(t, pool, func(tx pgx.Tx) {
				defect, err := record.NewStore().Defect(context.Background(), tx, root, requestID)
				if err != nil || defect == nil {
					t.Fatalf("read the existing request: %+v, %v", defect, err)
				}
				open = defect.Open()
			})
			if manualNotice == verified || open != verified {
				t.Fatalf("%s close produced a manual notice=%t and left the request open=%t", name, manualNotice, open)
			}
		})
	}
}
