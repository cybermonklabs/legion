package daemon

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// countedEventLogs is tickDispatch counting every read of an issue's event log, whole or a page.
type countedEventLogs struct {
	*tickDispatch
	logs atomic.Int64
}

func (d *countedEventLogs) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	d.logs.Add(1)
	return d.tickDispatch.EventsAfter(ctx, key, after)
}

func (d *countedEventLogs) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	d.logs.Add(1)
	return d.tickDispatch.EventsPage(ctx, key, after)
}

// ruledTickRuntime is tickRuntime as the daemon builds its runtime for blocker_merge_ends_wait set
// to on: the records every reader takes go through blockers.WithMergeRule, and the runtime's own
// reads for merges follow the same setting (workflowRuntime.blockerMerge).
func ruledTickRuntime(t *testing.T, pool *store.Pool, client dispatch.Client, github string, on bool) *workflowRuntime {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	records := record.Store(projectRecords{Store: blockers.WithMergeRule(record.NewStore(), on, ghrepo.Renames{}), project: "CAPTURE"})
	engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log)
	admission := admit.New(records, engine, 2, "CAPTURE", log)
	w := &workflowRuntime{
		pool: pool, records: records, admission: admission,
		handlers: []intake.Handler{blockers.NewMirror(records, "CAPTURE"), engine, admission},
		dispatch: client, dispatchProject: "CAPTURE", bootID: "test-boot", log: log,
		blockerMerge: on, tokens: roleTokens{}, githubAPI: github,
	}
	w.defaultBranches = newDefaultBranches(roleTokens{}, nil, github, defaultBranchTTL, time.Now)
	return w
}

// With blocker_merge_ends_wait off, a turn makes no read for a blocker's merge: none of GitHub, and
// none of an issue's event log in Dispatch, and no read of a done blocker of another project for
// its reopen. A root whose blocker merged its work but is not done waits, as before the rule. The
// control is the same turn with the setting on, which reads the merge from GitHub and the
// blocker's history from Dispatch, reads the done blocker, and starts the root.
func TestWithTheMergeRuleOffTheTurnMakesNoReadForAMerge(t *testing.T) {
	t.Parallel()
	const root, started, doneBlocker = "CAPTURE-50", "CAPTURE-51", "OTHER-12"
	for _, on := range []bool{false, true} {
		t.Run(map[bool]string{false: "off", true: "on"}[on], func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			var gets atomic.Int64
			pulls := mergeGitHub(t, map[int]string{4: blockerMergedPull(4, "trunk")})
			github := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
				gets.Add(1)
				pulls.Config.Handler.ServeHTTP(rw, req)
			}))
			t.Cleanup(github.Close)
			client := &countedEventLogs{tickDispatch: &tickDispatch{
				issues: map[string]dispatch.Issue{
					foreignBlocker: {Key: foreignBlocker, Project: foreignProject, Status: "verifying", LastSeq: 5, LinksKnown: true, PullRequestsKnown: true,
						PullRequests: []dispatch.IssuePullRequest{{Repo: "other/repo", Number: 4, State: "merged", URL: "https://github.com/other/repo/pull/4"}}},
					doneBlocker: {Key: doneBlocker, Project: foreignProject, Status: "done", LastSeq: 3},
				},
				logs: map[string][]json.RawMessage{foreignBlocker: {
					json.RawMessage(`{"seq":1,"type":"issue.created","created_at":"2026-12-13T09:00:00Z","payload":{"status":"todo"}}`),
					json.RawMessage(`{"seq":5,"type":"issue.updated","created_at":"2026-12-13T12:30:00Z","payload":{"status":"verifying","changed":["status"]}}`),
				}},
			}}
			w := ruledTickRuntime(t, pool, client, github.URL, on)
			seedWaitingRoot(t, pool, root, "A")
			seedTickMirror(t, pool, root, "todo", 1, foreignBlocker)
			seedForeignMirror(t, pool, foreignBlocker, "in_progress", 4)
			seedStartedWaiter(t, pool, started, doneBlocker)
			seedForeignMirror(t, pool, doneBlocker, "done", 3)
			seedFixtureRank(t, pool, "CAPTURE", nil, []string{root}, nil)

			w.applyControllerTick(context.Background(), time.Now())
			drainFixtureRank(t, pool, w.admission, client, w.handlers...)

			doneReads := readsOf(client.asked(), doneBlocker)
			if on {
				if gets.Load() == 0 || client.logs.Load() == 0 || doneReads == 0 || !slices.Contains(tickSlotted(t, pool), root) {
					t.Fatalf("with the rule on the turn made %d GitHub reads, %d event-log reads and %d reads of %s, and slotted %v; want each read and %s started",
						gets.Load(), client.logs.Load(), doneReads, doneBlocker, tickSlotted(t, pool), root)
				}
				return
			}
			if gets.Load() != 0 || client.logs.Load() != 0 || doneReads != 0 {
				t.Fatalf("with the rule off the turn made %d GitHub reads, %d event-log reads and %d reads of %s; want none", gets.Load(), client.logs.Load(), doneReads, doneBlocker)
			}
			if slices.Contains(tickSlotted(t, pool), root) {
				t.Fatalf("with the rule off %s started on a blocker that merged but is not done", root)
			}
		})
	}
}
