package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

type goesOnBoard struct {
	*genBoard
	g     *genRig
	wrote []string
	hints []intake.IssueHint
}

func (b *goesOnBoard) SetStatusAtKeyed(ctx context.Context, issue dispatch.Issue, status, _ string) (dispatch.Issue, error) {
	return b.SetStatusAt(ctx, issue, status)
}

func (b *goesOnBoard) SetStatusAt(ctx context.Context, issue dispatch.Issue, status string) (dispatch.Issue, error) {
	if issue.LastSeq != b.revision(xpRoot) {
		return dispatch.Issue{}, &dispatch.Error{Status: 409, Code: "ISSUE_CHANGED", Message: "issue changed"}
	}
	b.wrote = append(b.wrote, status)
	state := b.g.state
	b.hints = append(b.hints, b.g.store(genMove(status, genDaemon, "")(&state))...)
	return b.IssueRow(ctx, xpRoot)
}

func (b *goesOnBoard) requestClose(_ context.Context, issue string, req dispatch.CloseRequest) (dispatch.CloseRecord, error) {
	if req.ExpectedRevision != b.revision(xpRoot) {
		return dispatch.CloseRecord{}, &dispatch.Error{Status: 409, Code: dispatch.CloseRevisionStale}
	}
	b.wrote = append(b.wrote, "verified close")
	state := b.g.state
	b.hints = append(b.hints, b.g.store(genClose("verified")(&state))...)
	return dispatch.CloseRecord{Issue: issue, RequestID: req.RequestID, ExpectedRevision: req.ExpectedRevision, Outcome: closedOutcome, Revision: b.revision(xpRoot)}, nil
}

func TestTheOldRunGoesOn(t *testing.T) {
	t.Parallel()
	for _, at := range []phase.Phase{phase.Accepting, phase.Merging} {
		for _, tc := range []struct{ start, codes string }{
			{"own", "O.Ll.T"}, {"linked", "O.Ln.T"}, {"own", "X.Ll.T"}, {"linked", "X.Ln.T"}, {"own", "O.T"}, {"own", ""},
		} {
			for _, order := range []string{"late", "listed", "restart"} {
				name := fmt.Sprintf("%s/%s %s %s", tc.start, at, tc.codes, order)
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					start := genBegins(tc.start + "/" + string(at))
					codes := strings.FieldsFunc(tc.codes, func(r rune) bool { return r == '.' })
					steps, ok := genRuns(start, codes)
					if !ok {
						t.Fatal("the history cannot happen")
					}
					g := newGenRig(t, start)
					records := record.NewStore()
					board := &goesOnBoard{genBoard: g.served, g: g}
					logs := &testlog.Buffer{}
					runner := &outbox{pool: g.pool, records: records, dispatch: board, requestClose: board.requestClose, closeState: neverAskedToClose, handlers: g.w.handlers,
						dispatchProject: "LEGION", log: slog.New(slog.NewJSONHandler(logs, nil)), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
					writes := func() {
						t.Helper()
						for range 3 {
							if drained, _ := runner.drain(t.Context(), xpRoot, []record.OutboxKind{record.OutboxKindDispatchStatus}); !drained {
								t.Logf("GOES|%s|the status lane did not drain|%s", name, logs.String())
							}
							hints := board.hints
							board.hints = nil
							if len(hints) == 0 {
								return
							}
							g.deliver(hints...)
							g.admit()
						}
					}
					show := func(what string) {
						t.Helper()
						got := g.issue()
						var starts []string
						rows, err := g.pool.Query(t.Context(), `select (payload->>'role') || ' at ' || coalesce(payload->>'phase', '') from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' order by id`, xpRoot)
						if err != nil {
							t.Fatal(err)
						}
						if starts, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
							t.Fatal(err)
						}
						t.Logf("GOES|%s|%s|phase %s generation %d record %s dispatch %s slot %t stopped %q|daemon wrote %v|starts %v|failing %v %v", name, what, got.Phase, got.Generation, got.Status,
							g.state.status, g.slotted(), got.StoppedBy, board.wrote, starts, g.failing, g.broken)
					}
					architect := mustClaimToken(t, xpRoot, claim.RoleArchitect)
					role := claim.RoleArchitect
					if at == phase.Merging {
						role = claim.RoleMerger
						if err := store.Transact(t.Context(), g.pool, func(ctx context.Context, tx pgx.Tx) error {
							return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: xpRoot, Repo: gcRepo, Number: 42, Branch: claim.IssueBranch(xpRoot), HeadSHA: "head"})
						}); err != nil {
							t.Fatal(err)
						}
					} else {
						seedAcceptanceRun(t, g.pool, xpRoot, "default", 1, architect, record.RunOpen, time.Now())
					}
					token := mustClaimToken(t, xpRoot, role)
					g.run(`insert into claims (token, project, tree, issue, role, generation, serving_generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
						values ($1, 'legion', $2, $2, $3, 1, 1, 'ses-goes-on', '/sessions/goes-on.jsonl', 'launching', 0, 0, 0, 0)`, string(token), xpRoot, string(role))
					show("at the start")
					if len(steps) > 0 {
						g.read(order, steps)
					}
					show("after the history")
					g.restart()
					genFinish(g)
					if _, err := intake.ApplyFact(t.Context(), g.pool, "controller", "tick", intake.ControllerTick{}, g.w.handlers...); err != nil {
						t.Fatal(err)
					}
					g.admit()
					writes()
					show("after a restart, a listing and a tick")

					st := openOutboxStore(t, g.pool)
					claims, err := st.LoadClaims(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					i := slices.IndexFunc(claims, func(c supervise.Claim) bool { return c.Token == token })
					if i < 0 {
						t.Fatalf("no claim of the %s among %+v", role, claims)
					}
					gate := gateLaunch(st, &projectRelease{}, g.w.checkArchitectProcessStart)
					if err := gate.CheckLaunch(t.Context(), claims[i]); err != nil {
						t.Errorf("GOES|%s|the gate refuses the %s: %v", name, role, err)
					} else {
						t.Logf("GOES|%s|the gate starts the %s", name, role)
					}

					generation := g.issue().Generation
					if at == phase.Accepting {
						var entry record.StepEntry
						if err := store.Transact(t.Context(), g.pool, func(ctx context.Context, tx pgx.Tx) error {
							var err error
							entry, err = openStepNow(ctx, tx, records, xpRoot)
							return err
						}); err != nil {
							t.Fatal(err)
						}
						result, err := intake.ApplyFact(t.Context(), g.pool, "api", "sign-off", intake.SignOff{Issue: xpRoot, By: architect, Generation: generation, Entry: entry}, g.w.handlers...)
						if err != nil || result.Refusal != nil {
							t.Fatalf("GOES|%s|the sign-off: %v, refused %+v", name, err, result.Refusal)
						}
						writes()
						show("after the sign-off")
						if g.issue().Phase == phase.Retro {
							applyCompletion(t, g.pool, "retro", intake.HandoffComplete{Generation: generation, Issue: xpRoot, Role: claim.RoleImplementer,
								Claim: mustClaimToken(t, xpRoot, claim.RoleImplementer), Summary: "retro done", Commit: "head"}, g.w.handlers...)
							writes()
							show("after the retro")
						}
						if err := store.Transact(t.Context(), g.pool, func(ctx context.Context, tx pgx.Tx) error {
							return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: xpRoot, Repo: gcRepo, Number: 42, Branch: claim.IssueBranch(xpRoot), HeadSHA: "head"})
						}); err != nil {
							t.Fatal(err)
						}
					}
					takeObservedMerge(t, g.pool, records, g.engine, xpRoot, gcRepo, 42, "merge-42", time.Now())
					writes()
					show("after the merge")
					root := g.issue()
					if root.Merge == nil {
						t.Fatalf("GOES|%s|the merge is not in the record: %+v", name, root)
					}
					merge := root.Merge
					snapshot := deliveredSnapshot(xpRoot, func(snapshot *dispatch.WorkflowSnapshot) {
						snapshot.Status, snapshot.Revision = g.state.status, g.board.revision(xpRoot)
						snapshot.PullRequests = []dispatch.WorkflowPull{{Repository: merge.Repo, Number: merge.Number, Head: merge.Head, Merge: merge.SHA, State: "merged", Base: merge.Base, Protected: true}}
						snapshot.Checks = nil
					})
					if err := g.w.closeDelivered(t.Context(), snapshot); err != nil {
						t.Fatalf("GOES|%s|the close: %v", name, err)
					}
					writes()
					show("at the end")
					end := g.issue()
					if end.Phase != phase.Done || end.Status != record.DoneStatus || g.state.status != record.DoneStatus || end.Generation != generation {
						t.Errorf("GOES|%s|ends at phase %s, status %s, Dispatch %s, generation %d", name, end.Phase, end.Status, g.state.status, end.Generation)
					}
				})
			}
		}
	}
}
