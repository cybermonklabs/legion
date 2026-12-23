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

	envoytestwait "github.com/sjawhar/envoy/testwait"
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

// startedAgainRepo is the repository every issue of these subtests is recorded on, which
// repositoriesGitHub answers for and testRepositories serves at main.
const startedAgainRepo = "acme/widgets"

// startedAgainSeq is the Dispatch sequence startedAgainIssue records each issue at. Admission
// passes over an event of a recorded issue at or below its record's sequence
// (admit's applyObservation), so an event a subtest sends carries a later one.
const startedAgainSeq = 5

// productionLookWait bounds each wait of the production check's subtest: the check's opening at
// the first read, the look's launch and the look's task. A look that never starts fails that
// subtest in this bound, and spends none of the test binary's own.
const productionLookWait = 30 * time.Second

// startedAgainDispatch is the Dispatch board the daemon of each subtest reads: the calls every
// boot makes (servedBootCall), no issues listed, the read-back by its id of each Dispatch event the
// subtest stores on events (liveDispatch.readEvent), and every other call unavailable, as a
// Dispatch whose dependencies are down answers.
//
// It stands in for workflowConfig's board, which fails the test on a call it does not model.
// Each start here moves its issue into a phase whose Dispatch status is another, and a status
// write is a call on the board: the outbox's status executor reads the issue first ((*outbox).
// status). Failing the test on that call would fail it on a write that is not what it is about.
// An unavailable answer leaves the row retrying in the board's own lane, which holds back none of
// the supervise rows these subtests read (record's outboxInOrder), and the status repair queues no
// second row while one stands (workflow's correctStatuses).
func startedAgainDispatch(t *testing.T, project string, events *liveDispatch) string {
	t.Helper()
	return startedAgainBoard(t, project, &shownApprovals{}, events)
}

// startedAgainDispatchShowing is startedAgainDispatch that answers the approval of each document
// shown (shownApprovals), for a test whose gate the read before a start the design gate holds
// reads.
func startedAgainDispatchShowing(t *testing.T, project string, shown *shownApprovals) string {
	t.Helper()
	return startedAgainBoard(t, project, shown, nil)
}

// startedAgainBoard is the server of startedAgainDispatch's board, closed with the test: it
// answers the approval of each document in shown ahead of the boot's calls. When events is
// non-nil, it also reads back stored Dispatch events by id; otherwise those reads stay unavailable.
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
		// The read-back of one stored event by its id, its path exactly: any other read of an
		// issue's events, an ?after= page among them, stays unavailable.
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

// startedAgainGitHub is GitHub's REST API as the daemon of these subtests calls it:
// repositoriesGitHub's answer for any repository, at main, and the two calls an issue branch's
// create makes — the base branch's ref, and the create itself, answered as GitHub answers a
// branch that is there already, which an issue that has been implementing has. A start of a
// role waits while its issue's branch row is unfinished (record's outboxInOrder), and a
// re-admitted tree's promotion writes one for every member it brings back (admit's
// startMidPhaseMembers), so without these answers the starts this test reads would wait for
// ever. Every other call is answered 404, as repositoriesGitHub answers one.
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

// startedAgainDaemon is the daemon each subtest boots: the rig the stop's own tests use
// (stoppedWorkerDaemon — its own database, a controller tick every stopTickInterval, and a
// runtime that provisions each claim's workspace in the claim's own pod), with the board and the
// GitHub above, a linger no tree of these subtests outlives, and the shipped production check
// bound.
//
// The board refuses the boot catch-up's read of each root it holds, and the catch-up reads a
// refused root three times before it skips it; at the production two seconds between reads
// (catchUpRetryDelay) that cost each boot with two roots to catch up 8 s, every run of the
// promotion subtest. The reads are a millisecond apart here: no subtest is about the catch-up,
// which skips each root as it did, and holds none.
func startedAgainDaemon(t *testing.T) (*store.Pool, config.Config, overrides, *fake.Runtime) {
	t.Helper()
	pool, cfg, o, rt, _ := startedAgainDaemonWithEvents(t)
	return pool, cfg, o, rt
}

// startedAgainDaemonWithEvents is startedAgainDaemon that also returns the liveDispatch holding
// its board's stored Dispatch events. A subtest stores each event there before sending it
// (liveDispatch.storeNext).
func startedAgainDaemonWithEvents(t *testing.T) (*store.Pool, config.Config, overrides, *fake.Runtime, *liveDispatch) {
	t.Helper()
	pool, cfg, o, rt := stoppedWorkerDaemon(t)
	events := &liveDispatch{t: t}
	cfg.DispatchURL = startedAgainDispatch(t, cfg.Project, events)
	cfg.Linger = time.Hour
	cfg.ProductionCheckBound = 336 * time.Hour
	o.githubAPI = startedAgainGitHub(t)
	o.catchUpRetry = time.Millisecond
	// A start row that waited for a slot, or for its issue's branch row, runs at the outbox's next
	// sweep once that slot or row frees, which at outboxLease is up to 30 s of the wall clock.
	o.outboxSweep = time.Second
	return pool, cfg, o, rt, events
}

// startedAgainEngine is the workflow engine the daemon of cfg runs, built from cfg as the daemon
// builds it (engineConfig, which is where the project's `production_check` becomes the role a
// merge's check is opened for), over the repositories these tests serve. A fact applied through
// it writes what the daemon's own handlers would.
func startedAgainEngine(cfg config.Config) *workflow.Engine {
	engineCfg := engineConfig(cfg, "", nil)
	engineCfg.Repositories = testRepositories
	return workflow.New(record.NewStore(), engineCfg, quietLogger(), workflowtest.Core)
}

// startedAgainIssue is a tree member of cfg's project recorded at stands, on the repository these
// subtests work, showing the Dispatch status of the phase it stands in (workflow.PhaseStatus), so
// that nothing before the start has a status to repair. A phase with no status of its own keeps
// whatever the issue shows, and an issue the daemon works shows in_progress, as a root waiting at
// admitted does (boot_slots_test's bootIssue).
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

// stoppableWorker is the claim of role on issue as the operator finds it: at work on the task of
// the phase the issue stands in, confirmed in the turn it is running, on a session of its own,
// with the process a launch left and the budgets an earlier run has spent. The confirmed task is
// what makes every pass before the stop write the claim nothing (supervise.Delivery.StillWorked),
// and the spent budgets are what the retry after the start is read against.
func stoppableWorker(cfg config.Config, project string, token claim.Token, tree, issue string, role claim.Role, stands phase.Phase) supervise.Claim {
	now := time.Now().UTC()
	return supervise.Claim{Token: token, Project: project, Tree: tree, Issue: issue, Role: role, Generation: 1,
		State: supervise.StateWorking, Session: "ses_" + string(role), SessionFile: filepath.Join(cfg.StateDir, string(role)+".jsonl"),
		PluginContract: api.DaemonAPIVersion(), Locator: workingPane(token),
		Budgets: supervise.Budgets{LaunchFailures: 2, Deaths: 1, PromptFailures: 2, PromptRetires: 1},
		Pending: &supervise.Delivery{ID: "outbox:11", Task: "Carry on.", Generation: 1, Phase: stands,
			QueuedAt: now, DeliveredAt: now, ConfirmedAt: now}}
}

// seedSlottedMember records member as an issue of a tree seedWorkflowTree has already opened,
// holding an admission slot of its own, with worker's claim and the task that claim holds. The
// tree's lifecycle is the root's, which the claim binds to (store.Store.AdmitClaim), so only the
// issue, its slot and the claim are written here.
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
		// Above every slot the store holds, as seedWorkflowTree chooses one, so a member seeded
		// after a root takes a free index whatever the root left.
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

// lingerTree lingers key's tree in the records as its close leaves it: the root done, out of the
// workflow, with a deadline an hour out. That is the state a re-admission takes a tree back from
// (admit's readmit). It is written here as finish writes the end of a phase — the record the
// close would leave, without the close's own rows, whose one worker this subtest has already
// stopped.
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

// startedAgain reads that start brought the stopped worker back on the claim it kept: one more
// launch of that claim, and that launch a resume of the session the claim recorded rather than a
// fresh pane, the recorded session and session file untouched, and the budgets its earlier run
// had spent back to zero — which is what the retry of a retired claim does and what nothing else
// of the daemon's does (supervise's RequestRetry, through the outbox's retired branch).
//
// The launch carries the issue's repository and that repository's default branch, which is what
// the claim's pod provisions its workspace from: under a runtime that provisions in the pod the
// daemon provisions nothing on its host, so the provision the retired branch makes before the
// relaunch ((*outbox).provisionWorkspace) returns at its first line and the fake records no call
// of its own for it.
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
		// The retro is the implementer's own phase, as implementing is, so the move back is one
		// between two phases of one role: the worker the move starts is the worker the operator
		// stopped (recordtest.LineRole, TestASameRoleBackwardMoveNeverStopsTheWorkerInItsNewPhase).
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
		// Two slots, and a root of another tree holds one of them from here to the end of the
		// subtest: the re-admitted root takes the other at its promotion, so the member's start row
		// waits for a slot rather than running the moment the outbox wakes. That wait is what
		// gives the passes below a state to act on.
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
		// Both roots stand where a root's own architect works and no phase worker does: at
		// admitted, before the first phase (record.AtWork), whose role is the architect
		// (record.Issue.RunWorkerAt), which no pass starts a worker for. So the only worker of this
		// fixture is the member's implementer.
		seedWorkflowTree(t, cfg.PostgresDSN, project, startedAgainIssue(cfg, root, root, phase.Admitted))
		seedWorkflowTree(t, cfg.PostgresDSN, project, startedAgainIssue(cfg, other, other, phase.Admitted))
		kept := stoppableWorker(cfg, project, implementer, root, member, claim.RoleImplementer, phase.Implementing)
		seedSlottedMember(t, cfg.PostgresDSN, startedAgainIssue(cfg, member, root, phase.Implementing), kept)
		writePrompt(t, cfg, implementer)
		d := startDaemon(t, cfg, o)

		before := stopTheWorker(t, pool, rt, d, member, implementer)

		// The tree closes and lingers, which is the state a re-admission takes a tree back from,
		// and its members give their slots back.
		lingerTree(t, pool, record.NewStore(), root)
		// The root closed with no merge in its record: a person's confirmation that its work never
		// merged (D17) is what lets the todo below take today's re-admission.
		confirmOutboxNeverMerged(t, pool, root)
		passed(t, pool, "after the tree closed")
		if held := slotHolders(t, pool); !slices.Equal(held, []string{other}) {
			t.Fatalf("the admission slots are held by %v after the tree closed, want %s alone: a lingering tree's members give their slots back", held, other)
		}

		// Dispatch takes the tree back. Its fact records the re-admission; the daemon's next
		// pass promotes the root into the free slot and writes the member's start as the one
		// row every start of a phase worker is: it carries the phase's task and waits for the
		// member's own slot (admit's startMidPhaseMembers through workflow.StartOrOwe).
		//
		// Deliver through the live daemon's intake so its admission alone re-admits the root.
		// The root is already recorded on this repository, so preparation needs no Dispatch
		// issue read. Intake still reads the event itself back by its id before it prepares
		// anything (readDispatchFact), so the board stores the event first and the envelope names
		// the id it was stored under (liveDispatch.storeNext).
		stored, eventID := events.storeNext(map[string]any{
			"issue_key": root, "seq": startedAgainSeq + 1, "type": "issue.updated", "notify": true,
			"payload": map[string]any{"key": root, "status": "todo", "title": root, "rank": root,
				"parent": nil, "labels": []string{dispatch.LegionLabel}, "resolved_repo": startedAgainRepo},
		})
		js := workflowJetStream(t, cfg.NatsURLs[0])
		publishDaemonGrantEnvelope(t, js, "notifications.dispatch.issue."+cfg.Project+"."+root+".issue.updated",
			"dispatch", eventID, string(stored))
		// The row the promotion wrote, spelled as startRowsOf spells a start row: the
		// implementer's, in the phase the member stands in, waiting for the member's own
		// admission slot.
		const owed = "implementer implementing needsSlot=true"
		testwait.Eventually(t, "the live daemon to promote "+root+" and owe "+member+"'s start", func() bool {
			return slices.Contains(slotHolders(t, pool), root) && slices.Contains(startRowsOf(t, pool, member), owed)
		})
		if rows := startRowsOf(t, pool, member); !slices.Contains(rows, owed) {
			t.Fatalf("after the re-admission %s owes the start rows %v, want %q among them: the promotion writes the member's start as the row that carries its task",
				member, rows, owed)
		}

		// Three passes over what the re-admission left, with the member's claim still retired and
		// its row still waiting for a slot: that is the state the stop rule weighs, and the row
		// must stand, because the workflow is starting this worker again. The passes read it
		// still there.
		passed(t, pool, "after the re-admission")
		if rows := startRowsOf(t, pool, member); !slices.Contains(rows, owed) {
			t.Fatalf("three passes after the re-admission %s owes the start rows %v, want %q still among them: the start the promotion wrote is the way back, not a start the stop outlived",
				member, rows, owed)
		}

		// The member's slot, which the other root's work ending frees: the row runs then, and it
		// is the whole of the start — the stopped worker comes back and its task reaches it.
		finish(t, pool, record.NewStore(), other)

		startedAgain(t, cfg, rt, kept, before, "the promotion of the re-admitted root")

		testwait.Eventually(t, "the task the promotion owed "+string(implementer)+" to be delivered", func() bool {
			pending := storedClaim(t, cfg, implementer).Pending
			return pending != nil && pending.Phase == phase.Implementing && pending.Generation == 1
		})
	})

	t.Run("a production check's look after the issue's merge", func(t *testing.T) {
		// Both rows of a stopped worker's stored confirmation:
		//
		//   - stored confirmation without a recorded result (Ran: false, when a claim holds a
		//     confirmed delivery whose prompt has no clean result recorded via MarkDeliveryRan yet;
		//     rebuilding from the store puts that confirmation in restoredDoubt): RequestStop takes
		//     the doubtful confirmation back and keeps the testing task unconfirmed on the retired
		//     claim, and once the merge leaves testing the look's start drops that left-phase task
		//     in queue and delivers the look's task.
		//   - stored confirmation with a recorded result (Ran: true): the stored result backs the
		//     confirmation, so RequestStop retires the testing task at the stop, and the look's
		//     start delivers the look's task to a claim holding none.
		for _, tc := range []struct {
			name string
			ran  bool
		}{
			{name: "stored confirmation without a recorded result", ran: false},
			{name: "stored confirmation with a recorded result", ran: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				pool, cfg, o, rt := startedAgainDaemon(t)
				// The role the project's production check is worked by is the role this subtest stops.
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

				// The issue reaches the phase a merge is taken from, as the rest of its run would leave
				// it, and GitHub reports the merge. The merge stands the issue in verifying, and the
				// first read of its checks after it, which the outbox makes and this applies as it would,
				// opens the production check (workflow's openCheckAtRead). A merge of an issue already
				// done is taken from no phase and opens no check, so this is not finish's done. Each wait
				// on the check and its look has its own bound, productionLookWait, and not only the test
				// binary's deadline: a look that never starts fails this subtest alone, and no later test
				// of the binary.
				mergingPhase(t, pool, root)
				engine := startedAgainEngine(cfg)
				applyFact(t, pool, "api", "merged:"+root, intake.PullRequestMerged{Repo: startedAgainRepo, Number: 42,
					MergeSHA: "0bada55e0bada55e0bada55e0bada55e0bada55e"}, engine)
				applyFact(t, pool, "outbox", "read:"+root, intake.CloseChecksRead{Issue: root, Generation: 1, ReadAt: time.Now().Add(time.Second),
					Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: root}}}, engine)
				envoytestwait.WithinPolling(t, productionLookWait, envoytestwait.Poll, "the first read after the merge to open "+root+"'s production check", func() bool {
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

				envoytestwait.WithinPolling(t, productionLookWait, envoytestwait.Poll, "the first look of "+root+"'s production check to launch "+string(tester)+" again", func() bool {
					return len(launchesOf(rt, kept.Token)) > before
				})
				startedAgain(t, cfg, rt, kept, before, "the first look of the production check the merge opened")

				envoytestwait.WithinPolling(t, productionLookWait, envoytestwait.Poll, "the look's task to reach "+string(tester), func() bool {
					pending := storedClaim(t, cfg, tester).Pending
					return pending != nil && pending.CheckLook.Look == 1
				})
			})
		}
	})
}

// seedMergeablePullRequest records the open pull request of issue that the merge below closes it
// on: the one GitHub reports merged (intake.PullRequestMerged names the repository and number).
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

// mergingPhase puts key where its merger holds it: the phase the daemon's own reading of the
// merged pull request closes the issue from.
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
