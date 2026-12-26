package admit

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// Admission gives an ancestor its own work even while another root runs on its approval.
func TestAnAncestorsStartTaskAtAdmissionDoesNotWaitForASeparateRoot(t *testing.T) {
	t.Parallel()
	const (
		ancestor = "LEGION-ROOT"
		resting  = "LEGION-RESTS"
		left     = "LEGION-LEFT"
	)
	for _, tc := range []struct {
		name  string
		seed  func(*testing.T, *pgxpool.Pool)
		admit func(*testing.T, *pgxpool.Pool, *Admission)
	}{
		{"an ancestor the daemon does not record", func(*testing.T, *pgxpool.Pool) {}, func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			apply(t, pool, admission, "ancestor-todo", intake.DispatchIssue{Key: ancestor, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated",
				Status: "todo", Title: "ancestor", Rank: "B", HandedOver: handed}, admission.engine)
		}},
		{"an ancestor on the backlog", parkedRoot, readmitRoot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 3, slog.New(slog.NewTextHandler(io.Discard, nil)))
			tc.seed(t, pool)
			basis := record.GateBasis{Issue: ancestor, ArtifactID: "artifact-root", Version: 3, Approval: record.EventMark{Seq: 40, At: fixedNow},
				Approver: "user:alice", Serves: []string{"dispatch://LEGION-ROOT/spec#b-p2@v3"}, RegisteredAt: fixedNow}
			for _, key := range []string{resting, left} {
				seedSlotted(t, pool, key, "A")
				root := issue(t, pool, key)
				root.Phase = phase.Implementing
				if key == left {
					root.Phase, root.Status = phase.Done, "done"
				}
				putIssue(t, pool, root)
				inTx(t, pool, func(tx pgx.Tx) {
					gate := record.OpenOnBasis(record.DesignGate{Issue: key, ArtifactID: "artifact-" + key, LatestVersion: 2}, basis)
					if err := record.NewStore().PutGate(context.Background(), tx, gate); err != nil {
						t.Fatalf("put the gate of %s: %v", key, err)
					}
				})
			}

			tc.admit(t, pool, admission)

			var started []record.SuperviseRequest
			for _, start := range architectStartRows(t, pool) {
				if start.Tree == ancestor {
					started = append(started, start)
				}
			}
			if len(started) != 1 || started[0].Kept != nil {
				t.Fatalf("the ancestor's architect starts = %#v, want one, which names no decision", started)
			}
			task := started[0].Task
			if want := architectStart(t, pool, admission, ancestor, ""); task != want {
				t.Fatalf("the ancestor's start task = %q, want %q", task, want)
			}
			if !strings.Contains(task, workflow.ArchitectFreshTreeLabel) || strings.Contains(task, left) || strings.Contains(task, resting) {
				t.Fatalf("the ancestor's start task = %q, want the first act of its own tree, with no separate roots", task)
			}
			inTx(t, pool, func(tx pgx.Tx) {
				gates, err := record.NewStore().GatesOf(t.Context(), tx, resting)
				if err != nil {
					t.Fatal(err)
				}
				gate := gates[record.DesignStepSpec]
				if !gate.OnBasis() || !record.GateOpen(gate) || gate.Basis.Issue != ancestor ||
					gate.Basis.Approval.Seq != basis.Approval.Seq || !gate.Basis.Approval.At.Equal(basis.Approval.At) {
					t.Fatalf("the separate root's gate = %+v, want it still open on the same approval", gate)
				}
			})
		})
	}
}
