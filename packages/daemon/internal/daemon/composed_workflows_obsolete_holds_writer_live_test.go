//go:build e2e

package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const obsoleteHoldsWriter = "b1ddce75e431fa459907f78c64122907951dd86b"

// The shell stamps the compiled driver with the commit it archived, not a supplied expectation.
var obsoleteHoldsLoadedRevision string

type obsoleteHoldsFixture struct {
	Writer      string             `json:"writer"`
	Form        string             `json:"form"`
	Project     string             `json:"project"`
	Issue       string             `json:"issue"`
	Tree        string             `json:"tree"`
	Parent      string             `json:"parent"`
	Child       string             `json:"child"`
	Document    string             `json:"document"`
	Head        string             `json:"head"`
	Pull        int                `json:"pull"`
	Generation  uint64             `json:"generation"`
	Phase       string             `json:"phase"`
	Status      string             `json:"status"`
	HeldFrom    string             `json:"held_from"`
	Reason      string             `json:"hold_reason"`
	Task        string             `json:"task"`
	Kind        string             `json:"kind"`
	Place       int                `json:"place"`
	Entry       obsoleteHoldsEntry `json:"entry"`
	Architect   obsoleteHoldsEntry `json:"architect"`
	AgentWait   int64              `json:"agent_wait_effect"`
	Blocker     obsoleteHoldsEntry `json:"blocker"`
	Pause       int64              `json:"pause"`
	GivenEntry  int64              `json:"given_entry"`
	ServedEntry int64              `json:"served_entry"`
	Complete    bool               `json:"complete"`
}

type obsoleteHoldsEntry struct {
	Task            string      `json:"task"`
	Kind            string      `json:"kind"`
	Place           int         `json:"place"`
	Role            claim.Role  `json:"role"`
	Claim           claim.Token `json:"claim"`
	Entry           int64       `json:"entry"`
	Starts          int64       `json:"starts"`
	Branch          string      `json:"branch"`
	EntryTaskSHA256 string      `json:"entry_task_sha256"`
	Session         string      `json:"session"`
	Launch          uint64      `json:"launch"`
	ClaimState      string      `json:"claim_state"`
}

type obsoleteReviewHandoff struct {
	Issue           string    `json:"issue"`
	Task            string    `json:"task"`
	Repo            string    `json:"repo"`
	Head            string    `json:"head"`
	PullHead        string    `json:"pull_head"`
	Handoff         string    `json:"handoff"`
	Version         int       `json:"version"`
	Session         string    `json:"session"`
	ReportSHA256    string    `json:"report_sha256"`
	CompletedAt     time.Time `json:"completed_at"`
	Verdict         string    `json:"verdict"`
	VerdictHead     string    `json:"verdict_head"`
	PullVerdict     string    `json:"pull_verdict"`
	PullVerdictHead string    `json:"pull_verdict_head"`
}

func obsoleteHoldsReview(form string) bool {
	return form == "review-handoff-undecided" || form == "review-handoff-approved" || form == "review-handoff-stale-approval"
}

func readObsoleteReviewHandoff(t *testing.T, pool *store.Pool, f obsoleteHoldsFixture, repo string) obsoleteReviewHandoff {
	t.Helper()
	r := obsoleteReviewHandoff{Issue: f.Issue, Task: f.Task, Repo: repo}
	var report string
	if err := pool.QueryRow(t.Context(), `select p.handoff_record,p.handoff_version,p.handoff_session,p.handoff_commit,
		p.handoff_report,p.completed_at,pr.head_sha,coalesce(p.decision->>'state',''),coalesce(p.decision->>'head',''),
		coalesce(pr.review_decision->>'state',''),coalesce(pr.review_decision->>'head','')
		from phases p join pull_requests pr on pr.issue=p.issue and pr.number=$5 and lower(pr.repo)=lower($6)
		where (p.issue,p.step_task,p.step_place,p.claim)=($1,$2,$3,$4) and p.role='reviewer'`,
		f.Issue, f.Task, f.Place, f.Entry.Claim, f.Pull, repo).Scan(&r.Handoff, &r.Version, &r.Session, &r.Head,
		&report, &r.CompletedAt, &r.PullHead, &r.Verdict, &r.VerdictHead, &r.PullVerdict, &r.PullVerdictHead); err != nil {
		t.Fatalf("read the technical handoff and decisions of the saved review place: %v", err)
	}
	if report != "" {
		r.ReportSHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(report)))
	}
	r.CompletedAt = r.CompletedAt.UTC()
	return r
}

func validateObsoleteReviewHandoff(t *testing.T, f obsoleteHoldsFixture, r obsoleteReviewHandoff) {
	t.Helper()
	if r.Issue != f.Issue || r.Task != f.Task || r.Repo == "" || r.Head != f.Head || r.Handoff == "" ||
		r.Version <= 0 || r.Session != f.Entry.Session || len(r.ReportSHA256) != 64 || r.CompletedAt.IsZero() {
		t.Fatal("review hold has no accepted technical handoff of the exact saved reviewer and pull head")
	}
	switch f.Form {
	case "review-handoff-undecided":
		if r.PullHead != f.Head || r.Verdict != "" || r.VerdictHead != "" || r.PullVerdict != "" || r.PullVerdictHead != "" {
			t.Fatal("technical handoff used as the undecided control already has a verdict")
		}
	case "review-handoff-approved":
		if r.PullHead != f.Head || r.Verdict != "approved" || r.VerdictHead != f.Head || r.PullVerdict != r.Verdict || r.PullVerdictHead != f.Head {
			t.Fatal("approved review control has no persisted approval of the exact accepted head")
		}
	case "review-handoff-stale-approval":
		if r.PullHead == "" || r.PullHead == f.Head || r.Verdict != "approved" || r.VerdictHead != f.Head ||
			r.PullVerdict != "" || r.PullVerdictHead != "" {
			t.Fatal("stale review control needs a real approval of the earlier handoff head and a newer unapproved pull head")
		}
	default:
		t.Fatalf("unknown review-hold receipt %q", f.Form)
	}
}

func sameObsoleteReviewHandoff(old, now obsoleteReviewHandoff) bool {
	return old.Issue == now.Issue && old.Task == now.Task && old.Repo == now.Repo && old.Head == now.Head &&
		old.Handoff == now.Handoff && old.Version == now.Version && old.Session == now.Session &&
		old.ReportSHA256 == now.ReportSHA256 && old.CompletedAt.Equal(now.CompletedAt)
}

// TestComposedWorkflowsCaptureObsoleteHolds runs in the unchanged writer's archive. No SQL
// creates or edits a hold. The old boot, supervisor, and HTTP workflow handlers write them.
func TestComposedWorkflowsCaptureObsoleteHolds(t *testing.T) {
	// Not parallel: the proof owns a broker and the receipt names are unique only within the run.
	writer := os.Getenv("LEGION_E2E_COMPOSED_HOLDS_WRITER")
	if writer == "" {
		t.Skip("scripts/e2e/composed-workflows.sh --capture-writer supplies the archived writer")
	}
	if writer != obsoleteHoldsWriter || writer != obsoleteHoldsLoadedRevision {
		t.Fatalf("obsolete-holds writer revision: want %s, requested %q, loaded %q", obsoleteHoldsWriter, writer, obsoleteHoldsLoadedRevision)
	}
	forms := strings.Split(os.Getenv("LEGION_E2E_COMPOSED_FORMS"), ",")
	seen := make(map[string]bool, len(forms))
	for _, form := range forms {
		switch form {
		case "failed", "escalated", "paused-failed", "children-retro", "children-merge", "agent-wait",
			"textless-behind", "textless-level":
		default:
			t.Fatalf("obsolete-holds writer has no observed form %q", form)
		}
		if seen[form] {
			t.Fatalf("obsolete-holds writer got duplicate form %q", form)
		}
		seen[form] = true
	}
	for _, form := range forms {
		t.Run(form, func(t *testing.T) {
			captureObsoleteHold(t, form)
		})
	}
}

func captureObsoleteHold(t *testing.T, form string) {
	t.Helper()
	nats := os.Getenv(liveNATSURLEnv)
	if nats == "" {
		t.Fatal("obsolete-holds writer requires the live broker")
	}
	root := liveCLICheckout(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{root: root, natsURL: nats,
		binary: testbuild.EnvoyBinary(t, "./cmd/dispatch"),
		log:    evidenceFile(t, filepath.Join(composedEvidence(t), form+"-dispatch-writer.log"))})
	textless := obsoleteHoldsTextless(form)
	proof := obsoleteHoldsWriterStore(t, nats, board, !textless)
	if textless {
		captureObsoleteHoldsTextless(t, form, proof, board)
		return
	}
	var rig *stepRecordsRig
	f := obsoleteHoldsFixture{Writer: obsoleteHoldsLoadedRevision, Form: form, Task: "a"}
	if form == "agent-wait" {
		r := newLiveTasksRun(t, proof, board, 1, (*tasksRig).boot)
		r.givePlanText(r.planText(agentsPlan))
		r.openGate(phase.Implementing)
		wait := r.waitTasks("the old writer to hold y for its busy agent", func(tasks map[string]liveTask) bool {
			return tasks["y"].wait == string(record.StepWaitAgent)
		})
		if wait["x"].state != string(record.TaskRunning) || r.startsOf("y") != 0 {
			t.Fatal("obsolete-holds legitimate wait has no active blocker, or has already started")
		}
		worker, _ := r.firstStepOf("x")
		f.Task, rig = "y", r.stepRecordsRig
		f.Blocker = readObsoleteHoldsEntry(t, rig.st.Pool(), rig.key, "x")
		if f.Blocker.Claim != worker.token || f.Blocker.Entry <= 0 || f.Blocker.Session != worker.session {
			t.Fatal("obsolete-holds legitimate wait did not record the running blocker")
		}
	} else {
		proof.cfg.LaunchFailureLimit = 1
		r := seededOwnerStepsRig(t, proof, board, 1, config.Project{}, newStepRecordsGitHub(t))
		r.logTo = evidenceFile(t, filepath.Join(composedEvidence(t), form+"-writer.log"))
		r.boot()
		r.registerArchitects()
		rig = r.stepRecordsRig
		switch form {
		case "children-retro", "children-merge":
			captureChildrenRetroHold(t, r, &f)
		default:
			captureFailedClaimHold(t, r, &f)
		}
	}
	recordObsoleteHoldsWriterRead(t, board, form, rig.key)
	// Hold prerequisites and a snapshot must describe the same, stopped writer.
	rig.d.stop()
	board.stop()
	if form == "paused-failed" {
		// b1's pause service refuses an operator pause under the tmux runtime this rig runs
		// (pause.Unavailable), so the stopped project takes the operator's pause through the same
		// store writer and stop rows that service commits under the Kubernetes runtime.
		paused, _, err := rig.st.Pause(t.Context(), store.PauseRequest{Project: rig.cfg.Project,
			By: store.PauseActor{Kind: store.PauseByOperator}, At: time.Now().UTC(),
			Reason: "Hold the project across the upgrade", StopRow: pause.StopRow})
		if err != nil || paused.ID <= 0 {
			t.Fatalf("obsolete-holds old pause writer: %v", err)
		}
	}
	f.Project, f.Issue = rig.cfg.Project, rig.key
	readObsoleteHoldsFixture(t, rig.st.Pool(), &f)
	if f.Kind == "step" && form != "agent-wait" {
		f.Entry = readObsoleteHoldsEntry(t, rig.st.Pool(), rig.key, f.Task)
	}
	finishObsoleteHoldsCapture(t, f, rig.cfg.PostgresDSN, board.database)
}

func recordObsoleteHoldsWriterRead(t *testing.T, board *scratchDispatch, form, issue string) {
	t.Helper()
	reader := &personHandoverRig{t: t, baseURL: board.base, scratch: board}
	shell := cliShell{t: t, dir: t.TempDir(), session: "holds-writer", base: board.base,
		token: reader.mintPersonalToken("holds-writer", "person")}
	cli, code := shell.bun(nil, dispatchCLI(liveCLICheckout(t)), "read", "--issue", issue)
	if code != 0 || !strings.Contains(string(cli.stdout), issue) {
		t.Fatalf("obsolete-holds writer CLI did not read %s (exit %d)", issue, code)
	}
	composedCapture(t, form+"-writer-cli.json", map[string]any{"issue": issue, "exit": code})
}

func finishObsoleteHoldsCapture(t *testing.T, f obsoleteHoldsFixture, daemonDSN, dispatchDSN string) {
	t.Helper()
	validateObsoleteHoldsFixture(t, f)
	if os.Getenv("LEGION_E2E_COMPOSED_TRANSFER_DAEMON") == "" {
		composedDump(t, f.Form+"-daemon.dump", daemonDSN)
		composedDump(t, f.Form+"-dispatch.dump", dispatchDSN)
	}
	f.Complete = true
	composedCapture(t, f.Form+"-operations.json", f)
}

func obsoleteHoldsTextless(form string) bool {
	return form == "textless-behind" || form == "textless-level"
}

// Older assignments carried an identity but no task body. The shipped phase-entry migration
// derives the counters from those assignments; the b1 boot writer opens the uncounted run, and
// its terminal claim handler writes the hold. Neither the hold nor the migrated entry is seeded.
func captureObsoleteHoldsTextless(t *testing.T, form string, p liveProof, board *scratchDispatch) {
	t.Helper()
	ctx := t.Context()
	r := &stepRecordsRig{liveProof: p, dispatch: board}
	f := obsoleteHoldsFixture{Writer: obsoleteHoldsLoadedRevision, Form: form, Project: "TX" + strings.ToUpper(randomSuffix(t)[:6]),
		Task: "default", Head: stepRecordsHead, Pull: 21}
	r.person(http.MethodPost, "/api/v1/projects", map[string]string{"key": f.Project, "name": "Historical assignments"}, http.StatusCreated, nil)
	r.person(http.MethodPut, "/api/v1/projects/"+f.Project+"/default-repository", map[string]string{"repo": liveRepo}, http.StatusOK, nil)
	var issue createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": f.Project, "title": "Restore the historical tester assignment"}, http.StatusCreated, &issue)
	r.person(http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, http.StatusOK, &issue)
	if issue.Key == "" || issue.Rank == "" || issue.LastSeq <= 0 {
		t.Fatal("obsolete-holds textless writer needs the historical issue's Dispatch identity")
	}
	f.Issue, f.Tree = issue.Key, issue.Key
	project, err := claim.ProjectToken(f.Project)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, f.Issue, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	cut := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == 20261111225552 })
	if cut <= 0 {
		t.Fatal("obsolete-holds textless writer cannot find the historical assignment schema")
	}
	applyMigrationsByHand(t, p.st, all[:cut])
	assignment := "historical-testing-" + issue.Key
	serving := ""
	if form == "textless-level" {
		serving = assignment
	}
	session := "ses_textless_" + randomSuffix(t)[:6]
	pool := p.st.Pool()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status,
			dispatch_status, rank, last_dispatch_seq, handed_over, repo, default_branch, github_repo)
			values ($1,$1,$2,'Restore the historical tester assignment','testing',1,'in_progress','in_progress',$3,$4,true,$5,'main',$5)`,
			f.Issue, f.Project, issue.Rank, issue.LastSeq, liveRepo); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into tree_lifecycles (project,tree,epoch,authority)
			values ($1,$2,1,'workflow')`, project, f.Tree); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into phases (issue,role,claim,handoff_commit,rounds,verdict,assignment)
			values ($1,'tester',$2,'',0,'',$3)`, f.Issue, token, assignment); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into claims (token,project,tree,issue,role,generation,tree_epoch,
			session,session_file,state,launch_failures,prompt_failures,prompt_retires,uncertain_streak,
			capability_hash,serving_generation,serving_assignment)
			values ($1,$2,$3,$3,'tester',1,1,$4,$5,'idle',0,0,0,0,$6,1,$7)`,
			token, project, f.Issue, session, "/sessions/"+session+".jsonl", []byte("fixture-"+session), serving)
		return err
	}); err != nil {
		t.Fatalf("obsolete-holds could not record the pre-entry assignment: %v", err)
	}
	if _, err := p.st.Migrate(ctx); err != nil {
		t.Fatalf("obsolete-holds could not migrate the pre-entry assignment: %v", err)
	}
	now := time.Now().UTC()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := p.records.PutSlot(ctx, tx, record.Slot{Issue: f.Issue, Index: 0, AdmittedAt: now}); err != nil {
			return err
		}
		return p.records.PutPullRequest(ctx, tx, stepRecordsPullRequest(f.Issue, f.Pull))
	}); err != nil {
		t.Fatalf("obsolete-holds could not record the historical testing lane's slot and pull request: %v", err)
	}
	engine := workflow.New(p.records, workflow.Config{Project: f.Project, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	w := coreRuntime(t, pool, engine)
	w.dispatchProject, w.projectID = f.Project, project
	if err := w.openUncountedRuns(ctx); err != nil {
		t.Fatalf("obsolete-holds old boot could not open the uncounted testing run: %v", err)
	}
	run := roleEntryRun(t, pool, f.Issue, claim.RoleTester)
	if run.Mark != record.RunOpen || run.Claim != token || run.Entry.Entry != 1 || run.Entry.Task != "" || run.Entry.Given != "" ||
		run.Ref.Generation() != 1 || run.Ref.Task().String() != f.Task || run.Ref.Position() != 3 {
		t.Fatal("obsolete-holds historical assignment did not open a textless testing run of entry 1")
	}
	c, found, err := p.st.ClaimOfProject(ctx, project, token)
	if err != nil || !found || c.Pending != nil {
		t.Fatalf("obsolete-holds historical tester has no durable claim or already has a pending delivery: %v", err)
	}
	f.GivenEntry, f.ServedEntry = c.GivenEntry, c.ServedEntry
	w.limits = supervise.Limits{LaunchFailures: 3, PromptFailures: 3, PromptRetires: 2}
	c.State, c.Failure, c.FailureCause = supervise.StateFailed, "the launch budget ran out", supervise.CauseLaunchRefused
	c.FailedAt, c.Budgets.LaunchFailures = now, 3
	if err := p.st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := w.applyTerminal(ctx, c, supervise.StateFailed); err != nil {
		t.Fatalf("obsolete-holds could not apply the old terminal writer: %v", err)
	}
	if after := roleEntryRun(t, pool, f.Issue, claim.RoleTester); after.Ref != run.Ref || after.Mark != run.Mark || after.Entry != run.Entry {
		t.Fatal("obsolete-holds old terminal writer changed the textless run")
	}
	if rows := entryStartRows(t, pool, f.Issue); len(rows) != 0 {
		t.Fatal("obsolete-holds textless fixture already owed a queued start before candidate migration")
	}
	pause, stops, err := p.st.Pause(ctx, store.PauseRequest{
		Project: f.Project, By: store.PauseActor{Kind: store.PauseByOperator}, At: now,
		Reason: "Keep the historical tester paused across way back",
		StopRow: func(_ store.Pause, stop store.PauseStopClaim) (store.PauseRow, error) {
			return store.PauseRow{}, fmt.Errorf("textless writer unexpectedly has live claim %s", stop.Claim)
		},
	})
	if err != nil || len(stops) != 0 || pause.ID <= 0 {
		t.Fatalf("obsolete-holds could not pause the historical failed tester: %v", err)
	}
	f.Entry = readObsoleteHoldsEntry(t, pool, f.Issue, f.Task)
	readObsoleteHoldsFixture(t, pool, &f)
	recordObsoleteHoldsWriterRead(t, board, form, f.Issue)
	board.stop()
	finishObsoleteHoldsCapture(t, f, p.cfg.PostgresDSN, board.database)
}

// obsoleteHoldsWriterStore readies the writer's store after its caller started the scratch
// Dispatch, which provisions the notification stream (startScratchDispatchOn), so it never
// creates that stream again.
func obsoleteHoldsWriterStore(t *testing.T, nats string, board *scratchDispatch, migrate bool) liveProof {
	t.Helper()
	daemonDSN, dispatchDSN := os.Getenv("LEGION_E2E_COMPOSED_TRANSFER_DAEMON"), os.Getenv("LEGION_E2E_COMPOSED_TRANSFER_DISPATCH")
	if daemonDSN == "" && dispatchDSN == "" {
		return newLiveProofWith(t, nats, false, migrate)
	}
	if daemonDSN == "" || dispatchDSN == "" {
		t.Fatal("obsolete-holds writer needs both isolated transfer databases")
	}
	board.stop()
	board.database = dispatchDSN
	board.start()
	cfg := workflowConfig(t, nats)
	cfg.PostgresDSN = daemonDSN
	return newLiveProofWithConfig(t, cfg, false, migrate)
}

// This is compiled in the integrated predecessor, separately from the historical writer.
// It boots the unchanged daemon against the same paused database the candidate just migrated.
// The candidate stages it for every fixture the writer left paused (proveObsoleteHoldsForm):
// paused-failed and both textless forms, each held to its own shape below.
func TestComposedWorkflowsObsoleteHoldsWayBackBoot(t *testing.T) {
	// Not parallel: the candidate has stopped, and this process owns the shared paused database.
	revision := os.Getenv("LEGION_E2E_COMPOSED_WAY_BACK_REVISION")
	if revision == "" {
		t.Skip("the obsolete-holds case supplies the exact way-back input")
	}
	if revision != obsoleteHoldsLoadedRevision || revision == obsoleteHoldsWriter {
		t.Fatal("obsolete-holds way back must boot the exact integrated predecessor, not the historical writer")
	}
	dsn, board, bearer := os.Getenv("LEGION_E2E_COMPOSED_TRANSFER_DAEMON"), os.Getenv("LEGION_E2E_COMPOSED_WAY_BACK_DISPATCH"), os.Getenv("LEGION_E2E_COMPOSED_WAY_BACK_BEARER")
	broker, machineToken := os.Getenv("LEGION_E2E_COMPOSED_WAY_BACK_BROKER"), os.Getenv("LEGION_E2E_COMPOSED_WAY_BACK_MACHINE_TOKEN_FILE")
	if dsn == "" || board == "" || bearer == "" || broker == "" || machineToken == "" {
		t.Fatal("obsolete-holds way back needs the isolated database, Dispatch and the candidate's broker")
	}
	var f obsoleteHoldsFixture
	data, err := os.ReadFile(os.Getenv("LEGION_E2E_COMPOSED_WAY_BACK_FIXTURE"))
	if err != nil || json.Unmarshal(data, &f) != nil || f.Pause <= 0 || !f.Complete {
		t.Fatal("obsolete-holds way back needs a complete paused fixture")
	}
	validateObsoleteHoldsFixture(t, f)
	cfg := workflowConfig(t, os.Getenv(liveNATSURLEnv))
	cfg.Project, cfg.PostgresDSN, cfg.DispatchURL = f.Project, dsn, board
	cfg.Projects = map[string]config.Project{f.Project: {}}
	cfg.ControllerWakeInterval = time.Hour
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(bearer+"\n"), 0o600); err != nil {
		t.Fatal("obsolete-holds way back could not write its private Dispatch bearer")
	}
	rt := fake.NewRuntime()
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.githubAPI = newStepRecordsGitHub(t).url
	o.workflowTokens = &workflowTokenRecorder{}
	o.controllerFirstWake = time.Hour
	// The candidate's Dispatch reads the daemon's token back at the candidate's broker, not at this
	// process's own (sharedScratchBroker, which bootEnviron gives a daemon that names no
	// AGENT_SECRETS_URL), so the daemon trades its machine identity there.
	o.environ = (&scratchBroker{url: broker, machineTokenFile: machineToken}).withDaemonIdentity(tmuxBootEnviron(cfg.StateDir))
	d := startDaemon(t, cfg, o)
	visible := d.state()
	d.stop()
	launches := obsoleteHoldsIssueLaunches(rt, f.Issue)
	if visible.Issues[f.Issue].Phase == "" || visible.Issues[f.Issue].Phase == "held" || launches != 0 {
		t.Fatal("obsolete-holds way back did not load the same unheld issue with the pause preventing starts")
	}
	composedCapture(t, f.Form+"-way-back-boot.json", map[string]any{
		"revision": obsoleteHoldsLoadedRevision, "issue": f.Issue, "pause": f.Pause, "launches": launches, "complete": true,
	})
}

func obsoleteHoldsIssueLaunches(rt *fake.Runtime, issue string) int {
	n := 0
	for _, call := range rt.Calls() {
		if call.Spec.Issue == issue && (call.Method == "Spawn" || call.Method == "Resume") {
			n++
		}
	}
	return n
}

func captureFailedClaimHold(t *testing.T, r *ownerStepsRig, f *obsoleteHoldsFixture) {
	t.Helper()
	r.givePlan("implementer", "reviewer", "acceptance:owner")
	r.openGate(phase.Implementing)
	worker := r.worker(claim.RoleImplementer)
	worker.take()
	worker.endTurn()
	worker.waitState(supervise.StateIdle)
	before := readObsoleteHoldsEntry(t, r.st.Pool(), r.key, f.Task)
	if before.Entry <= 0 || before.Claim != worker.token || before.Session != worker.session {
		t.Fatal("obsolete-holds failed-claim writer never delivered the saved entry")
	}
	reject := func(_ context.Context) error { return errors.New("fixture runtime refused the worker relaunch") }
	r.resumeHold.Store(&reject)
	// The relaunch is refused and the launch budget is one, so no later generation comes:
	// stepClaimant.exit, which waits for one, cannot be used. End the pane as exit does.
	r.rt.ScriptProbeOf(worker.token, fake.ProbeResult{Kind: runtime.Gone})
	worker.closeConn()
	worker.waitState(supervise.StateFailed)
	r.waitPhase(phase.Held)
	if got := readObsoleteHoldsEntry(t, r.st.Pool(), r.key, f.Task); !sameObsoleteHoldsEntry(before, got) || got.Session != before.Session {
		t.Fatal("obsolete-holds old writer changed the entry or lost its session when it held the failed claim")
	}
	if f.Form == "escalated" {
		owner := r.worker(claim.RoleArchitect)
		owner.ownTurn()
		status, _ := r.d.request(http.MethodPost, "/legion/v1/phase/retry", map[string]any{
			"issue": r.key, "grantId": owner.grant(), "decision": "escalate", "task": f.Task,
		}, false)
		if status != http.StatusOK {
			t.Fatalf("obsolete-holds old escalation got HTTP %d, want 200", status)
		}
		owner.endTurn()
	}
}

func captureChildrenRetroHold(t *testing.T, r *ownerStepsRig, f *obsoleteHoldsFixture) {
	t.Helper()
	// This historical line passed directly out of review, rather than asking for the owner's
	// acceptance first (which would itself refuse to pass while the child is open).
	r.givePlan("implementer", "reviewer")
	if f.Form == "children-retro" {
		if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return r.records.MarkRunStarted(ctx, tx, r.key, 1, r.key, time.Now().UTC(), false)
		}); err != nil {
			t.Fatalf("record the historical retro-before-merge line: %v", err)
		}
	}
	r.openGate(phase.Implementing)
	// b1 moves a one-task parent whose unbound Dispatch child opens in reviewing to
	// awaiting_children at once, so the hold before the retro comes, as b1's own holdForChildren
	// makes it, from a child beneath the parent in its tree that is still in the workflow, which
	// holds the parent's acceptance when the review passes its last step.
	child, _ := r.seedChildInReviewing()
	r.runStep("implementer", answerPass, phase.Reviewing)
	f.Child, f.Pull, f.Head = child, r.number, stepRecordsHead
	r.runStep("reviewer", answerPass, phase.Held)
}

func readObsoleteHoldsFixture(t *testing.T, pool *store.Pool, f *obsoleteHoldsFixture) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), `select i.tree, coalesce(i.parent, ''), i.generation, i.phase, i.status,
		coalesce(to_jsonb(i)->>'held_from', ''), coalesce(to_jsonb(p)->>'hold_reason', ''), p.running_kind, p.position,
		coalesce((to_jsonb(p)->>'agent_wait_effect')::bigint, 0)
		from issues i join plan_tasks p on p.issue = i.key and p.generation = i.generation
		where i.project = $1 and i.key = $2 and p.task = $3`, f.Project, f.Issue, f.Task).
		Scan(&f.Tree, &f.Parent, &f.Generation, &f.Phase, &f.Status, &f.HeldFrom, &f.Reason, &f.Kind, &f.Place, &f.AgentWait); err != nil {
		t.Fatalf("obsolete-holds fixture is missing its current issue and task: %v", err)
	}
	if err := pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from project_pauses where project = $1 and ended_at is null`, f.Project).Scan(&f.Pause); err != nil {
		t.Fatalf("obsolete-holds fixture pause read: %v", err)
	}
}

func readObsoleteHoldsEntry(t *testing.T, pool *store.Pool, issue, task string) obsoleteHoldsEntry {
	t.Helper()
	var e obsoleteHoldsEntry
	var entryTask string
	if err := pool.QueryRow(t.Context(), `select s.task, s.kind, s.place, s.role, s.claim, s.entry, s.starts, s.branch,
		s.entry_task, c.session, c.generation, c.state
		from step_starts s join issues i on i.key = s.issue and i.generation = s.generation
		join plan_tasks p on p.issue = s.issue and p.generation = s.generation and p.task = s.task
		join claims c on c.token = s.claim
		where s.issue = $1 and s.task = $2 and s.run = 'open' and s.kind = p.running_kind and s.place = p.position`, issue, task).
		Scan(&e.Task, &e.Kind, &e.Place, &e.Role, &e.Claim, &e.Entry, &e.Starts, &e.Branch, &entryTask, &e.Session, &e.Launch, &e.ClaimState); err != nil {
		t.Fatalf("read obsolete-holds exact open entry for %s/%s: %v", issue, task, err)
	}
	if entryTask != "" {
		e.EntryTaskSHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(entryTask)))
	}
	return e
}

func sameObsoleteHoldsEntry(before, after obsoleteHoldsEntry) bool {
	return before.Task == after.Task && before.Kind == after.Kind && before.Place == after.Place && before.Role == after.Role &&
		before.Claim == after.Claim && before.Entry == after.Entry && before.Starts == after.Starts && before.Branch == after.Branch &&
		before.EntryTaskSHA256 == after.EntryTaskSHA256
}

func validateObsoleteHoldsFixture(t *testing.T, f obsoleteHoldsFixture) {
	t.Helper()
	wantWriter := obsoleteHoldsWriter
	switch f.Form {
	case "grandfathered-plan", "later-unattested":
		wantWriter = "7a5969af083f634b7d189a758c6760cabd0dbead"
	case "planner-blocks":
		wantWriter = "a1d9a8204b6e00dbafd5e29ffbadbadb6c6b7de9"
	}
	if f.Writer != wantWriter || f.Project == "" || f.Issue == "" || f.Tree == "" || f.Generation == 0 || f.Task == "" || f.Status == "" {
		t.Fatal("obsolete-holds fixture has no writer-bound current key")
	}
	switch f.Form {
	case "failed", "escalated", "paused-failed":
		var reason string
		if f.Form == "escalated" {
			reason = "escalated"
		}
		e := f.Entry
		if f.Phase != "held" || f.HeldFrom != "implementing" || f.Reason != reason || f.Kind != "step" || f.Place != 1 ||
			e.Task != f.Task || e.Kind != f.Kind || e.Place != f.Place || e.Role != claim.RoleImplementer || e.Claim == "" ||
			e.Entry <= 0 || e.Starts <= 0 || e.Branch == "" || e.EntryTaskSHA256 == "" || e.Session == "" || e.Launch == 0 || e.ClaimState != "failed" ||
			(f.Pause > 0) != (f.Form == "paused-failed") {
			t.Fatalf("obsolete-holds writer did not observe the expected %s hold and saved failed entry", f.Form)
		}
	case "textless-behind", "textless-level":
		e := f.Entry
		var want int64
		if f.Form == "textless-level" {
			want = 1
		}
		if f.Phase != "held" || f.HeldFrom != "testing" || f.Reason != "" || f.Task != "default" ||
			f.Generation != 1 || f.Kind != "step" || f.Place != 3 || f.Pause <= 0 ||
			e.Task != f.Task || e.Kind != f.Kind || e.Place != f.Place || e.Role != claim.RoleTester ||
			e.Claim == "" || e.Entry != 1 || e.EntryTaskSHA256 != "" || e.Session == "" || e.Launch != 1 ||
			e.ClaimState != "failed" || f.GivenEntry != want || f.ServedEntry != want {
			t.Fatalf("obsolete-holds did not observe %s at testing entry 1, given/served %d/%d", f.Form, want, want)
		}
	case "review-handoff-undecided", "review-handoff-approved", "review-handoff-stale-approval":
		e := f.Entry
		if f.Phase != "held" || f.HeldFrom != "reviewing" || f.Reason != "" || f.Kind != "step" || f.Place <= 0 ||
			f.Pull <= 0 || f.Head == "" || f.Pause != 0 || e.Task != f.Task || e.Kind != f.Kind || e.Place != f.Place ||
			e.Role != claim.RoleReviewer || e.Claim == "" || e.Entry <= 0 || e.Starts <= 0 || e.Branch == "" ||
			e.EntryTaskSHA256 == "" || e.Session == "" || e.Launch == 0 || e.ClaimState != "failed" ||
			f.GivenEntry != e.Entry || f.ServedEntry != e.Entry {
			t.Fatalf("obsolete-holds writer did not observe the exact held review entry for %s", f.Form)
		}
	case "children-retro", "children-merge":
		kind, from := "retro", "retro"
		if f.Form == "children-merge" {
			kind, from = "merge", "merging"
		}
		if f.Phase != "held" || f.Reason != "children" || f.HeldFrom != from || f.Kind != kind || f.Place != 0 || f.Child == "" || f.Pull <= 0 || f.Head == "" {
			t.Fatalf("obsolete-holds writer did not observe %s at %s with an open child", f.Form, from)
		}
	case "agent-wait":
		if f.Phase != "implementing" || f.Task != "y" || f.AgentWait <= 0 || f.Kind != "step" || f.Place != 1 ||
			f.Blocker.Task != "x" || f.Blocker.Entry <= 0 || f.Blocker.Claim == "" || f.Blocker.Session == "" || f.Entry.Entry != 0 {
			t.Fatal("obsolete-holds writer did not observe the unentered wait and its entered blocker")
		}
	case "grandfathered-plan", "later-unattested", "planner-blocks":
		if f.Phase != "implementing" || f.HeldFrom != "" || f.Document == "" || f.Kind != "step" ||
			f.Entry.Entry <= 0 || f.Entry.Claim == "" || f.Entry.Session == "" || f.Architect.Claim == "" || f.Architect.Session == "" {
			t.Fatalf("obsolete-holds writer did not leave %s with an observed plan, owner and entered implementer", f.Form)
		}
	default:
		t.Fatalf("obsolete-holds fixture has unobserved form %q", f.Form)
	}
}
