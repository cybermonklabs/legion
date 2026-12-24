package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestAdmissionUsesIssueRowAuthorityBeforeEngineReplay(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"a1", "a2"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			const key, project = "LEGION-208", "LEGION"
			ctx := t.Context()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues/"+key || r.URL.Query().Get("exclude") != "artifacts" ||
					r.Header.Get("Authorization") != "Bearer issue-mode-reader" {
					t.Errorf("unexpected Dispatch read: %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"key": key, "project": project, "status": "todo", "title": "Admit the issue",
					"rank": "U", "labels": []string{"legion"}, "parent": nil, "blocked_by": []string{}, "claim": nil, "external_links": []struct{}{},
					"resolved_repo": "acme/widgets", "last_seq": 5, "mode": mode, "mode_epoch": 1, "run_epoch": 1})
			}))
			t.Cleanup(server.Close)
			client := dispatch.New(server.URL, 1, dispatch.BearerTransport("issue-mode-reader", nil))
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			log := quietLogger()
			repos := newRepositories(project, ghrepo.Renames{})
			repo := ghrepo.MustParse("acme/widgets")
			repos.fill(repo)
			branches := newDefaultBranches(roleTokens{}, repos, "", defaultBranchTTL, time.Now)
			branches.read[repo.String()] = defaultBranchRead{repository: ghbranch.Repository{Name: repo, DefaultBranch: "main"}, at: time.Now()}
			engine := workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories, Steps: config.DesignGateOff.Steps()}, log, workflowtest.Core)
			admission := admit.New(records, engine, 2, project, log)
			w := &workflowRuntime{pool: pool, records: records, engine: engine, admission: admission, dispatch: client, dispatchProject: project,
				repositories: repos, defaultBranches: branches, installs: &installations{}, log: log,
				handlers: admit.Handlers(records, project, engine, admission)}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := admission.Reconcile(ctx, tx, nil, 0, intake.DispatchConsumerPosition{})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if _, found, err := record.ReadEngineIssue(ctx, pool, key); found || err != nil {
				t.Fatalf("the admission fixture begins with an engine issue row: found %t, error %v", found, err)
			}
			fact, err := w.prepareRepository(ctx, intake.DispatchIssue{Key: key, Seq: 5, Type: "issue.updated", Status: "todo", HandedOver: true})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := intake.ApplyFact(ctx, pool, "dispatch", "legion-208-todo", fact, w.handlers...); err != nil {
				t.Fatal(err)
			}
			rank := &droppingDispatch{listed: []dispatch.IssueSummary{{Key: key, Status: "todo", Rank: "U", HandedOver: true, LastSeq: 5}}}
			drainFixtureRank(t, pool, admission, rank, w.handlers...)
			starts := roleStartRows(t, pool, key, claim.RoleArchitect)
			if len(starts) != 1 {
				t.Fatalf("%s admission queued %d architect starts; want one", mode, len(starts))
			}
			start := starts[0].request
			if hasTask := start.Task != "" && start.Entry > 0; hasTask != (mode == "a1") || mode == "a2" && (start.Task != "" || start.Entry != 0) {
				t.Fatalf("%s admission queued an architect task %q at entry %d; want a legacy task/entry only in A1", mode, start.Task, start.Entry)
			}
			var branchRows, workspaceBranches int
			if err := pool.QueryRow(ctx, `select count(*), count(*) filter (where payload->>'workspaceOnly' = 'true')
				from outbox where issue = $1 and kind = 'issue_branch'`, key).Scan(&branchRows, &workspaceBranches); err != nil {
				t.Fatal(err)
			}
			if branchRows == 0 || mode == "a2" && (branchRows != 1 || workspaceBranches != 1) || mode == "a1" && workspaceBranches != 0 {
				t.Fatalf("%s admission queued %d branch rows, %d workspace-only; want legacy in A1 and one workspace-only in A2", mode, branchRows, workspaceBranches)
			}
			w.engineFacts = sessionFactWriter(func(context.Context, string, engineevent.EngineSessionFactRequest) (engineevent.EngineHTTPAnswer, error) {
				return engineevent.EngineHTTPAnswer{Answer: "committed"}, nil
			})
			launch, err := w.prepareEngineLaunch(ctx, supervise.Claim{Issue: key, Tree: key, Project: "legion", Role: claim.RoleArchitect,
				Token: mustClaimToken(t, key, claim.RoleArchitect), Generation: 1})
			if err != nil || (launch.Mode == "a2" && launch.AttemptID != "" && launch.Architect) != (mode == "a2") {
				t.Fatalf("%s architect launch = %+v, error %v; only A2 can reserve a typed attempt", mode, launch, err)
			}
			if mode == "a2" {
				issue, found, err := record.ReadEngineIssue(ctx, pool, key)
				if err != nil || !found || issue.Mode != "a2" || issue.ModeEpoch != 1 || issue.RunEpoch != 1 || issue.Revision != 5 ||
					issue.Status != "todo" || !issue.Legion || issue.AppliedEventSeq != 0 {
					t.Fatalf("the A2 issue before journal replay = %+v, found %t, error %v", issue, found, err)
				}
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					older := record.EngineIssue{IssueKey: key, Project: project, Status: "backlog", Revision: 4,
						RunEpoch: 1, Mode: "a1", ModeEpoch: 1, AppliedEventSeq: 50}
					_, err := record.ApplyEngineIssueStatus(ctx, tx, older)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				if got, found, err := record.ReadEngineIssue(ctx, pool, key); err != nil || !found || got != issue {
					t.Fatalf("an older journal event replaced the newer issue row: got %+v, found %t, error %v; want %+v", got, found, err, issue)
				}
				var steps int
				if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and (kind = 'step_record' or
					(kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' <> 'architect'))`, key).Scan(&steps); err != nil || steps != 0 {
					t.Fatalf("A2 admission wrote %d default steps, error %v", steps, err)
				}
			}
		})
	}
}

type issueModeCloseWaitBoard struct {
	*closeWaitBoard
	authority *dispatch.HTTPClient
}

func (b issueModeCloseWaitBoard) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	return b.authority.IssueRow(ctx, key)
}

func TestLeasedLegacyPublishRequiresIssueAuthority(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		mode    string
		uploads int
		waiting bool
	}{{"A1", "a1", 1, false}, {"A2", "a2", 0, false}, {"unknown", "", 0, true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			now := time.Now().UTC()
			issue := waitingIssue(t, now, record.StoredWait{Entered: now})
			putOutboxIssue(t, pool, records, issue)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues/"+issue.Key {
					t.Errorf("unexpected Dispatch read: %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"key": issue.Key, "project": issue.Project, "status": "testing",
					"labels": []string{"legion"}, "mode": tc.mode, "mode_epoch": 1, "run_epoch": 1, "last_seq": 7})
			}))
			t.Cleanup(server.Close)
			board := issueModeCloseWaitBoard{closeWaitBoard: &closeWaitBoard{outboxDispatch: &outboxDispatch{}}, authority: dispatch.New(server.URL, 1, nil)}
			runner := newOutbox(pool, records, board, nil, nil, nil, nil, nil, tellCoreNothing, refuseCorePoint, time.Now, nil,
				"legion", issue.Project, "", "", nil, nil, false, quietLogger())
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, issue.Key, record.CloseWaitPublish{Generation: issue.Generation}, now))
			err := runner.execute(ctx, row)
			runner.settle(ctx, row, err)
			if got := len(board.uploads); got != tc.uploads || errors.Is(err, wait.ErrWaiting) != tc.waiting || err != nil && !tc.waiting {
				t.Fatalf("authority %q: %d uploads, error %v; want %d uploads and waiting = %t", tc.mode, got, err, tc.uploads, tc.waiting)
			}
			wantRows := 0
			if tc.waiting {
				wantRows = 1
			}
			if got := outboxRowsOfKind(t, pool, issue.Key, record.OutboxKindCloseWaitPublish); got != wantRows {
				t.Fatalf("authority %q left %d leased publication rows; want %d", tc.mode, got, wantRows)
			}
		})
	}
}
