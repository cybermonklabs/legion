package admit

//ci:reads packages/daemon/internal/workflow/prfoldmodel/** TestPullRequestFoldModelAdmissionAgreesWithTheCode drives mirror, engine and admission

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/modelreplay"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestPullRequestFoldModelAdmissionAgreesWithTheCode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, module string
		steps        int
		logs         bool
	}{
		{"blockers", "fold_replay_blockers", 3, false},
		{"wait_log", "fold_replay_wait_log", 5, true},
		{"no_write", "fold_replay_no_write", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const root, other, child, x, y = "LEGION-ROOT", "LEGION-208", "LEGION-209", "LEGION-X", "LEGION-Y"
			pool := migratedPool(t)
			var logged bytes.Buffer
			admission := newAdmission(t, 3, slog.New(slog.NewTextHandler(&logged, nil)))
			// The daemon's real pass sequence, incremented where its state block is read, is observed
			// directly. This is not a replay-owned counter of the calls the adapter made.
			admission.store.(*record.Postgres).PublishState("model-replay", nil)
			admission.UseLingerWake(func(uint64, time.Time) {})
			seedSlottedInPhase(t, pool, testProject, other, "A", phase.Planning, nil)
			seedWaiting(t, pool, root, "B")
			seedMirror(t, pool, other, "in_progress")
			seedMirror(t, pool, root, "todo", x, y)
			seedMirror(t, pool, x, "in_progress")
			seedMirror(t, pool, y, "in_progress")
			q := modelreplay.Quint(t)
			for _, trace := range q.Run(t, modelreplay.RunOptions{Main: "packages/daemon/internal/workflow/prfoldmodel/replay.qnt", Module: tc.module, Seed: "0x626604", Traces: 1, Samples: 1, Steps: tc.steps}) {
				modelreplay.Replay(t, trace, func(st modelreplay.State) error {
					s := foldAdmissionVar(st.Vars, "s").(modelreplay.Record)
					want := s["a"].(modelreplay.Record)
					e := foldAdmissionVar(st.Vars, "last").(modelreplay.Record)
					var fact intake.Fact
					switch e["k"] {
					case "child-held":
						parent := other
						putIssue(t, pool, record.Issue{Key: child, Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Project: testProject, Title: child, Tree: other, Parent: &parent, Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "C", HandedOver: true})
						seedMirror(t, pool, child, "todo", root)
						fact = intake.ControllerTick{}
					case "x-done", "y-done":
						key := x
						if e["k"] == "y-done" {
							key = y
						}
						fact = intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "done", Title: key, Rank: "Z"}
					case "tick":
						fact = intake.ControllerTick{}
					case "fact-noop":
						fact = intake.PullRequestChecks{Repo: "acme/widgets", Number: 999, HeadSHA: "h1", Generation: 1, Snapshot: "unrecorded"}
					}
					if fact != nil {
						applyAsTheDaemon(t, pool, admission, "model-replay", fmt.Sprintf("%s-%d", tc.name, st.Index), fact, admission.engine)
					}
					var started bool
					if err := pool.QueryRow(t.Context(), "select exists(select 1 from slots where issue=$1)", root).Scan(&started); err != nil {
						return err
					}
					var blocked bool
					inTx(t, pool, func(tx pgx.Tx) {
						_, rows, _, err := admission.tickRows(context.Background(), tx, func() (*passJudgement, error) { return admission.finalJudgement(context.Background(), tx) })
						if err != nil {
							t.Fatal(err)
						}
						for _, r := range rows {
							if r.Issue == root {
								blocked = true
							}
						}
					})
					if started != want["started"].(bool) || blocked != want["blocked"].(bool) {
						return fmt.Errorf("root: durable slot=%v blocked=%v; model started=%v blocked=%v", started, blocked, want["started"], want["blocked"])
					}
					if got, expected := admission.passes.Load(), want["passes"].(*big.Int).Uint64(); got != expected {
						return fmt.Errorf("production admission pass sequence=%d model=%d", got, expected)
					}
					if tc.logs {
						count := 0
						for _, line := range strings.Split(logged.String(), "\n") {
							if strings.Contains(line, "admission waits for what this issue waits on") && strings.Contains(line, "issue="+root) {
								count++
							}
						}
						if expected := int(want["logs"].(*big.Int).Int64()); count != expected {
							return fmt.Errorf("real wait log lines=%d model=%d\n%s", count, expected, logged.String())
						}
					}
					return nil
				})
			}
		})
	}
}
func foldAdmissionVar(values modelreplay.Record, name string) modelreplay.Value {
	var found modelreplay.Value
	n := 0
	for k, v := range values {
		if k == name || strings.HasSuffix(k, "::"+name) {
			found = v
			n++
		}
	}
	if n != 1 {
		panic(fmt.Sprintf("expected one %s, found %d", name, n))
	}
	return found
}
