package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const startedAgainRepo = "acme/widgets"

const startedAgainSeq = 5

const productionLookWait = 30 * time.Second

func startedAgainDispatch(t *testing.T, project string, events *liveDispatch) string {
	t.Helper()
	return startedAgainBoard(t, project, &shownApprovals{}, events)
}

func startedAgainDispatchShowing(t *testing.T, project string, shown *shownApprovals) string {
	t.Helper()
	return startedAgainBoard(t, project, shown, nil)
}

func startedAgainBoard(t *testing.T, project string, shown *shownApprovals, events *liveDispatch) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := issueOfDispatchPath(r.URL.Path)
		switch {
		case shown.serve(w, r):
		case servedBootCall(t, w, r, project):
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/issues":
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode([]any{}); err != nil {
				t.Errorf("write Dispatch issues: %v", err)
			}
		case events != nil && r.Method == http.MethodGet && key != "" && r.URL.Path == "/api/v1/issues/"+key+"/events" && r.URL.Query().Has("ids"):
			w.Header().Set("Content-Type", "application/json")
			events.readEvent(key, r, w)
		default:
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func startedAgainGitHub(t *testing.T) string {
	t.Helper()
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		rest, isRepository := strings.CutPrefix(r.URL.Path, "/repos/")
		parts := strings.Split(rest, "/")
		switch {
		case !isRepository || len(parts) < 2:
		case r.Method == http.MethodGet && len(parts) == 2:
			_, _ = io.WriteString(w, `{"full_name":"`+parts[0]+"/"+parts[1]+`","default_branch":"main"}`)
			return
		case r.Method == http.MethodGet && r.URL.Path == "/repos/"+parts[0]+"/"+parts[1]+"/git/ref/heads/main":
			_, _ = io.WriteString(w, `{"ref":"refs/heads/main","object":{"sha":"`+branchBaseCommit+`","type":"commit"}}`)
			return
		case r.Method == http.MethodPost && r.URL.Path == "/repos/"+parts[0]+"/"+parts[1]+"/git/refs":
			status, answer := branchExists()
			w.WriteHeader(status)
			_, _ = io.WriteString(w, answer)
			return
		case r.Method == http.MethodGet && r.URL.Path == "/repos/"+parts[0]+"/"+parts[1]+"/pulls":
			_, _ = io.WriteString(w, `[]`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}})
}

func startedAgainDaemon(t *testing.T) (*store.Pool, config.Config, overrides, *fake.Runtime) {
	t.Helper()
	pool, cfg, o, rt, _ := startedAgainDaemonWithEvents(t)
	return pool, cfg, o, rt
}

func startedAgainDaemonWithEvents(t *testing.T) (*store.Pool, config.Config, overrides, *fake.Runtime, *liveDispatch) {
	t.Helper()
	pool, cfg, o, rt := stoppedWorkerDaemon(t)
	events := &liveDispatch{t: t}
	cfg.DispatchURL = startedAgainDispatch(t, cfg.Project, events)
	cfg.Linger = time.Hour
	cfg.ProductionCheckBound = 336 * time.Hour
	o.githubAPI = startedAgainGitHub(t)
	o.catchUpRetry = time.Millisecond
	o.outboxSweep = time.Second
	return pool, cfg, o, rt, events
}

func startedAgainEngine(cfg config.Config) *workflow.Engine {
	engineCfg := engineConfig(cfg, "", nil)
	engineCfg.Repositories = testRepositories
	return workflow.New(record.NewStore(), engineCfg, quietLogger(), workflowtest.Core)
}

func startedAgainIssue(cfg config.Config, key, tree string, stands phase.Phase) record.Issue {
	status := workflow.PhaseStatus(stands)
	if status == "" {
		status = "in_progress"
	}
	issue := record.Issue{Key: key, Repo: startedAgainRepo, DefaultBranch: "main", GitHubRepo: startedAgainRepo,
		Project: cfg.Project, Tree: tree, Title: key, Phase: stands, Generation: 1,
		Status: status, DispatchStatus: status,
		HandedOver: true, Rank: key, LastDispatchSeq: startedAgainSeq}
	if key != tree {
		parent := tree
		issue.Parent = &parent
	}
	return issue
}

func stoppableWorker(cfg config.Config, project string, token claim.Token, tree, issue string, role claim.Role, stands phase.Phase) supervise.Claim {
	now := time.Now().UTC()
	return supervise.Claim{Token: token, Project: project, Tree: tree, Issue: issue, Role: role, Generation: 1,
		State: supervise.StateWorking, Session: "ses_" + string(role), SessionFile: filepath.Join(cfg.StateDir, string(role)+".jsonl"),
		PluginContract: api.DaemonAPIVersion(), Locator: workingPane(token),
		Budgets: supervise.Budgets{LaunchFailures: 2, Deaths: 1, PromptFailures: 2, PromptRetires: 1},
		Pending: &supervise.Delivery{ID: "outbox:11", Task: "Carry on.", Generation: 1, Phase: stands,
			QueuedAt: now, DeliveredAt: now, ConfirmedAt: now}}
}

func seedSlottedMember(t *testing.T, dsn string, member record.Issue, worker supervise.Claim) {
	t.Helper()
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	records := record.NewStore()
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, member, member.Phase); err != nil {
			return err
		}
		taken, err := records.Slots(ctx, tx)
		if err != nil {
			return err
		}
		index := 0
		for _, slot := range taken {
			if slot.Index >= index {
				index = slot.Index + 1
			}
		}
		return records.PutSlot(ctx, tx, record.Slot{Issue: member.Key, Index: index, AdmittedAt: time.Now()})
	}); err != nil {
		t.Fatalf("record %s and its slot: %v", member.Key, err)
	}
	if _, err := st.AdmitClaim(ctx, worker); err != nil {
		t.Fatalf("put %s: %v", worker.Token, err)
	}
	if worker.Pending != nil {
		if err := st.PutDelivery(ctx, worker.Token, *worker.Pending); err != nil {
			t.Fatalf("put the pending delivery of %s: %v", worker.Token, err)
		}
	}
}

func lingerTree(t *testing.T, pool *store.Pool, records record.Store, key string) {
	t.Helper()
	ctx := context.Background()
	until := time.Now().Add(time.Hour)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		issue.Status, issue.DispatchStatus, issue.LingerUntil = "done", "done", &until
		_, err = seedIssueAt(ctx, tx, records, *issue, phase.Done)
		return err
	}); err != nil {
		t.Fatalf("linger the tree of %s: %v", key, err)
	}
}

func startedAgain(t *testing.T, cfg config.Config, rt *fake.Runtime, kept supervise.Claim, before int, start string) {
	t.Helper()
	token := kept.Token
	testwait.Eventually(t, start+" to start "+string(token)+" again", func() bool {
		return len(launchesOf(rt, token)) > before
	})
	if launches := launchesOf(rt, token); len(launches) != before+1 {
		t.Fatalf("after %s the runtime was asked for %d launches of %s, want the %d before it and one more: a start brings the stopped worker back once",
			start, len(launches), token, before)
	}
	resumes := resumesOf(rt, token)
	if len(resumes) != before+1 {
		t.Fatalf("after %s %s was launched %d times of which %d were resumes, want its launch a resume: a retired claim is relaunched on the session it kept",
			start, token, before+1, len(resumes))
	}
	resume := resumes[before]
	if resume.Spec.ResumeSessionFile != kept.SessionFile {
		t.Fatalf("after %s %s resumed %q, want the session file the claim recorded, %q", start, token, resume.Spec.ResumeSessionFile, kept.SessionFile)
	}
	if got := resume.Spec.Repository.String(); got != startedAgainRepo || resume.Spec.DefaultBranch != "main" {
		t.Fatalf("after %s %s was launched on %s at %q, want %s at main: the launch carries the repository its pod provisions the workspace from",
			start, token, got, resume.Spec.DefaultBranch, startedAgainRepo)
	}
	stored := storedClaim(t, cfg, token)
	if stored.Session != kept.Session || stored.SessionFile != kept.SessionFile {
		t.Fatalf("after %s %s holds session %q in %q, want the session it kept, %q in %q: the start relaunches that session rather than opening another",
			start, token, stored.Session, stored.SessionFile, kept.Session, kept.SessionFile)
	}
	if stored.Budgets != (supervise.Budgets{}) {
		t.Fatalf("after %s %s holds the budgets %+v, want them all back at zero: the retry gives the role a fresh run, and the budgets it had spent were %+v",
			start, token, stored.Budgets, kept.Budgets)
	}
}

// A start of the workflow's own starts a worker the operator stopped. The repair of a slotted
// worker passes over a retired claim, and the repair of a start that can no longer act ends the
// row that would have started it (admit's resumeSlottedWorkers and finishFencedStarts), so what
// holds the stop could hold the issue's role shut for good. It does not: every start the workflow
// makes of its own reaches the stopped worker, in the session the claim kept, its workspace
// provisioned again and its budgets fresh.
//
// There are four such starts, and each is a subtest with a daemon and a fixture of its own, since
// the four need the issue in four different states. Each stops its worker over the operator's own
// route, reads that the stop holds over the daemon's passes (stopTheWorker), makes its start, and
// reads the way back (startedAgain): the relaunch is a resume of the recorded session, the
// recorded session is unchanged, and the budgets the earlier run spent are zero again.
//
// In the third, admission's promotion of a re-admitted root writes the member's start as one
// row, which carries the task and waits for the issue's slot (workflow.StartOrOwe), and the claim
// it writes it for is still retired. The passes that subtest makes after the promotion therefore
// meet the repair of a fenced start with that row owed and its claim retired, which is the state
// the repair must leave alone: the workflow is starting this worker again, and the row is the
// whole of that start. That subtest makes those passes and reads the row still there, and then
// reads it delivered.
func TestAWorkflowStartStartsAStoppedWorkerAgain(t *testing.T) {
	t.Parallel()
	t.Run("a backward move into the worker's phase", func(t *testing.T) {
		pool, cfg, o, rt := startedAgainDaemon(t)
		project, err := claim.ProjectToken(cfg.Project)
		if err != nil {
			t.Fatal(err)
		}
		root := cfg.Project + "-1"
		implementer, err := claim.NewToken(project, root, claim.RoleImplementer)
		if err != nil {
			t.Fatal(err)
		}
		kept := stoppableWorker(cfg, project, implementer, root, root, claim.RoleImplementer, phase.Retro)
		seedWorkflowTree(t, cfg.PostgresDSN, project, startedAgainIssue(cfg, root, root, phase.Retro), kept)
		writePrompt(t, cfg, implementer)
		d := startDaemon(t, cfg, o)

		before := stopTheWorker(t, pool, rt, d, root, implementer)

		applyFact(t, pool, "api", "backward:"+root, intake.BackwardMove{Issue: root, Requester: claim.RoleImplementer,
			To: phase.Implementing, Reason: "the retro found work the change still needs"}, startedAgainEngine(cfg))
		if stands := d.state().Issues[root].Phase; stands != phase.Implementing {
			t.Fatalf("%s stands at %s after the move back, want %s: the move is what starts the phase again", root, stands, phase.Implementing)
		}
		startedAgain(t, cfg, rt, kept, before, "the backward move into the worker's phase")
	})

	t.Run("the operator's retry of the phase's worker", func(t *testing.T) {
		pool, cfg, o, rt := startedAgainDaemon(t)
		project, err := claim.ProjectToken(cfg.Project)
		if err != nil {
			t.Fatal(err)
		}
		root := cfg.Project + "-1"
		implementer, err := claim.NewToken(project, root, claim.RoleImplementer)
		if err != nil {
			t.Fatal(err)
		}
		kept := stoppableWorker(cfg, project, implementer, root, root, claim.RoleImplementer, phase.Implementing)
		seedWorkflowTree(t, cfg.PostgresDSN, project, startedAgainIssue(cfg, root, root, phase.Implementing), kept)
		writePrompt(t, cfg, implementer)
		d := startDaemon(t, cfg, o)

		before := stopTheWorker(t, pool, rt, d, root, implementer)

		retriedByTheOperator(t, pool, d, startedAgainEngine(cfg), root, claim.RoleImplementer)
		if stands := d.state().Issues[root].Phase; stands != phase.Implementing {
			t.Fatalf("%s stands at %s after the retry, want %s: the retry starts the worker of the phase it was stopped in", root, stands, phase.Implementing)
		}
		startedAgain(t, cfg, rt, kept, before, "the operator's retry of the phase's worker")
	})

	t.Run("the promotion of a re-admitted root", func(t *testing.T) {
		pool, cfg, o, rt, events := startedAgainDaemonWithEvents(t)
		cfg.AdmissionCap = 2
		project, err := claim.ProjectToken(cfg.Project)
		if err != nil {
			t.Fatal(err)
		}
		root, member, other := cfg.Project+"-1", cfg.Project+"-2", cfg.Project+"-3"
		implementer, err := claim.NewToken(project, member, claim.RoleImplementer)
		if err != nil {
			t.Fatal(err)
		}
		seedWorkflowTree(t, cfg.PostgresDSN, project, startedAgainIssue(cfg, root, root, phase.Admitted))
		seedWorkflowTree(t, cfg.PostgresDSN, project, startedAgainIssue(cfg, other, other, phase.Admitted))
		kept := stoppableWorker(cfg, project, implementer, root, member, claim.RoleImplementer, phase.Implementing)
		seedSlottedMember(t, cfg.PostgresDSN, startedAgainIssue(cfg, member, root, phase.Implementing), kept)
		writePrompt(t, cfg, implementer)
		d := startDaemon(t, cfg, o)

		before := stopTheWorker(t, pool, rt, d, member, implementer)

		lingerTree(t, pool, record.NewStore(), root)
		confirmOutboxNeverMerged(t, pool, root)
		passed(t, pool, "after the tree closed")
		if held := slotHolders(t, pool); !slices.Equal(held, []string{other}) {
			t.Fatalf("the admission slots are held by %v after the tree closed, want %s alone: a lingering tree's members give their slots back", held, other)
		}

		stored, eventID := events.storeNext(map[string]any{
			"issue_key": root, "seq": startedAgainSeq + 1, "type": "issue.updated", "notify": true,
			"payload": map[string]any{"key": root, "status": "todo", "title": root, "rank": root,
				"parent": nil, "labels": []string{dispatch.LegionLabel}, "resolved_repo": startedAgainRepo},
		})
		js := workflowJetStream(t, cfg.NatsURLs[0])
		publishDaemonGrantEnvelope(t, js, "notifications.dispatch.issue."+cfg.Project+"."+root+".issue.updated",
			"dispatch", eventID, string(stored))
		const owed = "implementer implementing needsSlot=true"
		testwait.Eventually(t, "the live daemon to promote "+root+" and owe "+member+"'s start", func() bool {
			return slices.Contains(slotHolders(t, pool), root) && slices.Contains(startRowsOf(t, pool, member), owed)
		})
		if rows := startRowsOf(t, pool, member); !slices.Contains(rows, owed) {
			t.Fatalf("after the re-admission %s owes the start rows %v, want %q among them: the promotion writes the member's start as the row that carries its task",
				member, rows, owed)
		}

		passed(t, pool, "after the re-admission")
		if rows := startRowsOf(t, pool, member); !slices.Contains(rows, owed) {
			t.Fatalf("three passes after the re-admission %s owes the start rows %v, want %q still among them: the start the promotion wrote is the way back, not a start the stop outlived",
				member, rows, owed)
		}

		finish(t, pool, record.NewStore(), other)

		startedAgain(t, cfg, rt, kept, before, "the promotion of the re-admitted root")

		testwait.Eventually(t, "the task the promotion owed "+string(implementer)+" to be delivered", func() bool {
			pending := storedClaim(t, cfg, implementer).Pending
			return pending != nil && pending.Phase == phase.Implementing && pending.Generation == 1
		})
	})

	t.Run("a production check's look after the issue's merge", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			ran  bool
		}{
			{name: "stored confirmation without a recorded result", ran: false},
			{name: "stored confirmation with a recorded result", ran: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				pool, cfg, o, rt := startedAgainDaemon(t)
				cfg.Projects = map[string]config.Project{cfg.Project: {ProductionCheck: claim.RoleTester}}
				project, err := claim.ProjectToken(cfg.Project)
				if err != nil {
					t.Fatal(err)
				}
				root := cfg.Project + "-1"
				tester, err := claim.NewToken(project, root, claim.RoleTester)
				if err != nil {
					t.Fatal(err)
				}
				kept := stoppableWorker(cfg, project, tester, root, root, claim.RoleTester, phase.Testing)
				kept.Pending.Ran = tc.ran
				seedWorkflowTree(t, cfg.PostgresDSN, project, startedAgainIssue(cfg, root, root, phase.Testing), kept)
				writePrompt(t, cfg, tester)
				seedMergeablePullRequest(t, pool, root)
				d := startDaemon(t, cfg, o)

				before := stopTheWorker(t, pool, rt, d, root, tester)
				stoppedPending := storedClaim(t, cfg, tester).Pending
				if tc.ran {
					if stoppedPending != nil {
						t.Fatalf("after the stop %s still holds %+v, want a confirmed task backed by Ran retired at the stop", tester, stoppedPending)
					}
				} else if stoppedPending == nil || !stoppedPending.ConfirmedAt.IsZero() || stoppedPending.Phase != phase.Testing {
					t.Fatalf("after the stop %s holds %+v, want the doubtful testing task kept unconfirmed on the retired claim", tester, stoppedPending)
				}

				mergingPhase(t, pool, root)
				engine := startedAgainEngine(cfg)
				applyFact(t, pool, "api", "merged:"+root, intake.PullRequestMerged{Repo: startedAgainRepo, Number: 42,
					MergeSHA: "0bada55e0bada55e0bada55e0bada55e0bada55e"}, engine)
				applyFact(t, pool, "outbox", "read:"+root, intake.CloseChecksRead{Issue: root, Generation: 1, ReadAt: time.Now().Add(time.Second),
					Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: root}}}, engine)
				testwait.WithinPolling(t, productionLookWait, testwait.Poll, "the first read after the merge to open "+root+"'s production check", func() bool {
					var open bool
					if err := pool.QueryRow(context.Background(),
						`select exists (select 1 from production_checks where issue = $1)`, root).Scan(&open); err != nil {
						t.Fatalf("read whether %s has a production check: %v", root, err)
					}
					return open
				})
				if check := readProductionCheck(t, pool, record.NewStore(), root); check.Role != claim.RoleTester || check.Looks != 1 || !check.LookOpen {
					t.Fatalf("the check the merge opened is %+v, want look 1 open for the %s, the role the project checks production with", check, claim.RoleTester)
				}

				testwait.WithinPolling(t, productionLookWait, testwait.Poll, "the first look of "+root+"'s production check to launch "+string(tester)+" again", func() bool {
					return len(launchesOf(rt, kept.Token)) > before
				})
				startedAgain(t, cfg, rt, kept, before, "the first look of the production check the merge opened")

				testwait.WithinPolling(t, productionLookWait, testwait.Poll, "the look's task to reach "+string(tester), func() bool {
					pending := storedClaim(t, cfg, tester).Pending
					return pending != nil && pending.CheckLook.Look == 1
				})
			})
		}
	})
}

func seedMergeablePullRequest(t *testing.T, pool *store.Pool, issue string) {
	t.Helper()
	ctx := context.Background()
	records := record.NewStore()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: issue,
			Repo: startedAgainRepo, Number: 42, Branch: "legion/" + issue, HeadSHA: "head", Failing: []string{}})
	}); err != nil {
		t.Fatalf("record the pull request of %s: %v", issue, err)
	}
}

func mergingPhase(t *testing.T, pool *store.Pool, key string) {
	t.Helper()
	ctx := context.Background()
	records := record.NewStore()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		issue.Status, issue.DispatchStatus = "retro", "retro"
		_, err = seedIssueAt(ctx, tx, records, *issue, phase.Merging)
		return err
	}); err != nil {
		t.Fatalf("put %s in merging: %v", key, err)
	}
}
