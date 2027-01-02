package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
)

const (
	pendingAfterMergeCheck        = "protected-revision"
	pendingAfterMergeRepositoryID = int64(7001)
)

func TestLinePendingAfterMerge(t *testing.T) {
	if os.Getenv("LINE_POSTGRES") == "" {
		t.Skip("the retained-store test target supplies PostgreSQL and the release programs")
	}
	ctx := t.Context()
	const donor, row = "verifyowner", "pendingaftermerge"
	inputs := os.Getenv("RT_INPUTS")
	if inputs == "" {
		inputs = "/work/in"
	}
	sum, _, _ := strings.Cut(*lineArchiveSHA256, ",")
	if sum == "" {
		t.Fatal("-line.archive must bind the first retained-store archive")
	}
	left, programs := t.TempDir(), t.TempDir()
	if stores := unpackStores(t, filepath.Join(inputs, lineArchiveNames[0]), sum, left); !slices.Contains(stores, donor) {
		t.Fatalf("the signed input does not contain the %s donor", donor)
	}
	for _, suffix := range []string{".identity.json", ".json"} {
		if err := os.Link(filepath.Join(left, donor+suffix), filepath.Join(left, row+suffix)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("UPGRADE_OUT", left)
	unpackDispatchPrograms(t, filepath.Join(inputs, linePrograms), programs)
	dsn := restoreStore(t, left, row)
	if err := climbDispatch(ctx, programs, t.TempDir(), row, dsn, io.Discard); err != nil {
		t.Fatal(err)
	}
	github := newDoneByChecksGitHubWith(t, doneByChecksGitHubOptions{
		base: doneByChecksBaseCommit, pullTitle: doneByChecksTitle, repositoryID: doneByChecksRepoNodeID,
		numericRepositoryID: pendingAfterMergeRepositoryID,
		pullLabels:          []any{map[string]any{"name": "non-task"}},
	})
	const writerRelease = "102.0.0"
	writerProgram := filepath.Join(programs, writerRelease)
	writer := startScratchDispatchOn(t, scratchDispatchOptions{binary: filepath.Join(writerProgram, "envoy-dispatch"), database: dsn,
		github: github.url, env: []string{"DISPATCH_WEB_DIST=" + filepath.Join(writerProgram, "dispatch-web")}})
	var facts struct {
		upgradeFacts
		Runs []lineRun
	}
	bytes, err := os.ReadFile(filepath.Join(left, row+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(bytes, &facts); err != nil {
		t.Fatal(err)
	}
	if len(facts.Heads) == 0 || facts.Heads[len(facts.Heads)-1] == "" || facts.Number <= 0 {
		t.Fatal("the signed donor does not name its original pull and end commit")
	}
	head := facts.Heads[len(facts.Heads)-1]
	completions := pendingAfterMergeCompletions(t, writer, facts.Issue, facts.Number, head, facts.Runs)
	pendingAfterMergeRegisterRepository(t, writer, facts.Project)
	before := &personHandoverRig{t: t, baseURL: writer.base}
	verification := before.uploadDocument(facts.Issue, "verification.md", `:::check{#`+pendingAfterMergeCheck+` when="after_merge" surface="api" run="Read the pull request and the main ref through the repository API. Require a merged pull request whose merge SHA equals the main head under test." negative_control="Use the unmerged pull head as the revision under test. The comparison must fail."}
The protected main ref matches the recorded merge.
:::
`)
	review := before.approve(verification)
	var checks struct {
		Issue      string `json:"issue"`
		ArtifactID string `json:"verification_artifact_id"`
		Items      []struct {
			ID      string            `json:"block_id"`
			When    string            `json:"when"`
			Results []json.RawMessage `json:"results"`
		} `json:"items"`
	}
	dispatchCallAs(t, writer.base, http.MethodGet, "/api/v2/issues/"+facts.Issue+"/checks?check="+pendingAfterMergeCheck, nil, &checks, asPerson)
	if checks.Issue != facts.Issue || checks.ArtifactID != verification || len(checks.Items) != 1 ||
		checks.Items[0].ID != pendingAfterMergeCheck || checks.Items[0].When != "after_merge" || len(checks.Items[0].Results) != 0 {
		t.Fatal("the released Dispatch did not read back the approved after-merge check without a result on the restored issue")
	}
	t.Logf("After the complete Dispatch release ladder, Dispatch %s recorded approval by %s %s at verification version %d and read back %s without a result, before daemon boot.",
		writerRelease, review.Actor.Kind, review.Actor.ID, review.Version, pendingAfterMergeCheck)
	if !writer.stop() {
		t.Fatal("the released Dispatch did not stop cleanly before daemon boot")
	}

	var architect liveWorker
	for _, worker := range facts.Live {
		if worker.Issue == facts.Issue && worker.Role == string(claim.RoleArchitect) {
			architect = worker
			break
		}
	}
	if architect.Token == "" || architect.Session == "" {
		t.Fatal("the retained issue has no live original architect")
	}
	bus := testnats.InProcessURL(t)
	listener := startIdleRigListener(t, bus, "pending-after-merge")
	consumer, err := nats.Connect(bus)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consumer.Close)
	ownerInbox := pendingAfterMergeInbox(t, listener, consumer, architect.Token, architect.Session)
	project, err := claim.ProjectToken(facts.Project)
	if err != nil {
		t.Fatal(err)
	}
	controllerInbox := pendingAfterMergeInbox(t, listener, consumer, string(claim.ControllerToken(project)), "ses_pending_check_controller")

	k := &lineTake{retroRun: &retroRun{live: true, keys: map[string]string{}, roles: map[string]string{},
		takeRun: &takeRun{t: t, id: row, row: takeRow{name: "the retained merge still requires its approved after-merge check", store: row},
			processes: map[claim.Token]string{}, gone: map[string]bool{}, turns: map[claim.Token]*takeTurn{}, others: map[claim.Role]int{},
			bus: bus, board: filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("LEGION_TEST_BUILD_DISPATCH")),
			boardEnv: []string{"DISPATCH_GITHUB_API_BASE=" + github.url, "DISPATCH_APP_CLIENT_ID=Iv1.scratch",
				"DISPATCH_APP_PEM_B64=" + scratchAppKey(t)}}}, stands: "verify", runs: facts.Runs, mute: true}
	k.every = func(_ *stepClaimant, prompt takePrompt) {
		if strings.Contains(prompt.text, "Production check of ") {
			k.looks = append(k.looks, prompt.delivery)
		}
	}
	k.stored = func(dsn string) {
		conn, err := pgx.Connect(ctx, withoutPool(t, dsn))
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(context.Background())
		for _, step := range completions {
			var matched bool
			err := conn.QueryRow(ctx, `select exists (select 1 from phases
				where issue = $1 and role = $2 and handoff_record::text = $3 and handoff_session = $4 and handoff_commit = $5)`,
				facts.Issue, step.Role, *step.Report, step.Session, head).Scan(&matched)
			if err != nil || !matched {
				t.Fatalf("the original daemon's %s handoff does not match its published step: %v", step.Role, err)
			}
		}
		t.Logf("The original implementer and tester reports match their old daemon handoffs for %s, %s#%d at %s.", facts.Issue, liveRepo, facts.Number, head)
	}
	var replayMerge func()
	k.before = func() {
		k.r.cfg.EnvoyURL = listener.url
		k.r.tune = func(o *overrides) { o.githubAPI = github.url }
		var err error
		k.conn, err = pgx.Connect(ctx, withoutPool(t, k.r.dispatch.database))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = k.conn.Close(context.Background()) })
		var storedMerge string
		var look int
		if err := k.r.st.Pool().QueryRow(ctx, `select merge_sha, looks from production_checks where issue = $1 and closed_at is null`, k.r.key).Scan(&storedMerge, &look); err != nil || storedMerge != retroMergeCommit || look != 1 {
			t.Fatalf("the original daemon left merge %s, look %d: %v", storedMerge, look, err)
		}
		var opened time.Time
		if err := k.conn.QueryRow(ctx, `select created_at from issues where key = $1`, k.r.key).Scan(&opened); err != nil {
			t.Fatal(err)
		}
		if _, err := k.conn.Exec(ctx, `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
			values ($1, 'main', $2, '{}', now()) on conflict do nothing`, liveRepo, storedMerge); err != nil {
			t.Fatal(err)
		}
		github.open(k.r.number, claim.IssueBranch(k.r.key), k.head())
		github.merge(k.r.number, storedMerge)
		k.r.github.merged(k.r.number)
		signed := k.signedPulls()
		signed("opened", opened)
		mergedAt := time.Now().UTC()
		replayMerge = func() { signed("closed", mergedAt) }
		replayMerge()
	}
	k.boot()
	k.connectLive()
	if !k.watch(45*time.Second, func() bool {
		var imported bool
		if err := k.conn.QueryRow(ctx, `select exists (select 1 from workflow_task_imports where issue_key = $1)`, facts.Issue).Scan(&imported); err != nil {
			t.Fatal(err)
		}
		return imported
	}) {
		t.Fatal("the retained issue did not reach task import")
	}

	noticeReason := fmt.Sprintf("%s#%d at %s still needs a passing result for %s.", liveRepo, facts.Number, retroMergeCommit, pendingAfterMergeCheck)
	var notices int
	collect := func() bool {
		for {
			select {
			case message := <-ownerInbox:
				if message.Kind != record.ProductionVerificationEndedNotice {
					continue
				}
				if message.Role != claim.RoleArchitect || message.Reason != noticeReason {
					t.Fatalf("the architect received the wrong verification notice: %+v", message)
				}
				notices++
			case message := <-controllerInbox:
				if strings.Contains(message.Reason, pendingAfterMergeCheck) {
					t.Fatalf("the controller received the pending check instead of its architect: %+v", message)
				}
			default:
				return notices > 0
			}
		}
	}
	if !k.watch(45*time.Second, collect) || notices != 1 {
		t.Fatalf("the original architect received %d notices for the recorded merge before the tester asked for Close; want one", notices)
	}
	t.Logf("the original architect received the pending check instruction for %s#%d at %s", liveRepo, facts.Number, retroMergeCommit)

	state := func() dispatch.CloseState {
		t.Helper()
		view, err := k.client.ReadVerificationCloseState(ctx, facts.Issue, "")
		if err != nil {
			t.Fatal(err)
		}
		return view
	}
	pending := func() {
		t.Helper()
		view := state()
		if view.State != "open" || view.Verification == nil || len(view.Verification.Deliveries) != 1 {
			t.Fatalf("the retained, delivered issue is not awaiting its check: %+v", view)
		}
		delivery := view.Verification.Deliveries[0]
		if len(delivery.Checks) != 1 || delivery.Checks[0].Check != pendingAfterMergeCheck || delivery.Repository != liveRepo || delivery.PullRequest != facts.Number || delivery.MergeCommit != retroMergeCommit {
			t.Fatalf("outstanding check is not on the recorded delivery: %+v", delivery)
		}
		if answer := k.ask("with the required check pending"); !strings.HasPrefix(answer, "409 CLOSE_CHECK_PENDING") || !strings.Contains(answer, pendingAfterMergeCheck) {
			t.Fatalf("the issue did not refuse verified close for the required check: %s", answer)
		}
	}
	pending()
	k.restart("while the approved check is still pending")
	pending()

	var pull struct {
		Merged bool   `json:"merged"`
		Merge  string `json:"merge_commit_sha"`
	}
	var main struct{ Object struct{ SHA string } }
	readGitHub := func(path string, answer any) {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, github.url+"/repos/"+liveRepo+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("read %s: %s", path, response.Status)
		}
		if err := json.NewDecoder(response.Body).Decode(answer); err != nil {
			t.Fatal(err)
		}
	}
	readGitHub(fmt.Sprintf("/pulls/%d", facts.Number), &pull)
	readGitHub("/git/ref/heads/main", &main)
	passes := func(commit string) bool { return pull.Merged && pull.Merge == commit && main.Object.SHA == commit }
	if passes(k.head()) || !passes(retroMergeCommit) {
		t.Fatalf("the required procedure did not distinguish pull head %s from the protected merge at %s (main %s)", k.head(), pull.Merge, main.Object.SHA)
	}

	signer := &provenSessionsRun{stepRecordsRig: &stepRecordsRig{liveProof: k.r.liveProof, dispatch: k.r.dispatch}}
	recordPass := func(commit, observation string) {
		t.Helper()
		status, body := signer.provenAs(architect.Session, http.MethodPost, "/api/v2/issues/"+facts.Issue+"/results",
			map[string]any{"check": pendingAfterMergeCheck, "verdict": "pass", "commit": commit, "observed": observation,
				"negative_control": "The unmerged pull head differs from the protected merge and main ref."})
		var recorded struct{ Result struct{ ID, Role string } }
		if status != http.StatusCreated || json.Unmarshal(body, &recorded) != nil || recorded.Result.ID == "" || recorded.Result.Role != "architect" {
			t.Fatalf("the architect's result was not recorded with its attributable role: status %d, role %s", status, recorded.Result.Role)
		}
	}
	recordPass(k.head(), "Planted fault: claim a pass at the unmerged pull head.")
	pending()
	recordPass(retroMergeCommit, "The repository API returned a merged pull, and its merge SHA equals the observed main ref.")
	if !k.watch(60*time.Second, func() bool { return state().State == "closed" }) || state().Disposition != "verified" {
		t.Fatalf("the matching result did not permit verified close: %+v", state())
	}

	closed := state().Request
	if closed == nil || closed.Outcome != "closed" || closed.RequestID == "" {
		t.Fatalf("verified close has no successful request to replay: %+v", closed)
	}
	request := dispatch.CloseRequest{RequestID: closed.RequestID, ExpectedRevision: closed.ExpectedRevision}
	k.restart("after verified close")
	replayMerge()
	if again, err := k.client.RequestClose(ctx, facts.Issue, request); err != nil || again != *closed {
		t.Fatalf("Close replay changed its receipt: %+v, %v", again, err)
	}
	collect()
	if notices != 1 {
		t.Fatalf("the architect received %d verification notices, want one after boot, restart and merge replay", notices)
	}
	var closeEvents int
	if err := k.conn.QueryRow(ctx, `select count(*) from events where issue_key = $1 and type = 'issue.closed'`, facts.Issue).Scan(&closeEvents); err != nil || closeEvents != 1 {
		t.Fatalf("the issue has %d close events after replay: %v", closeEvents, err)
	}
	if k.readCalls(); len(k.merging) > 0 || len(k.again) > 0 || len(k.looks) > 0 {
		t.Fatalf("the joined daemon repeated completed work or a legacy look: mergers=%d work=%d looks=%d", len(k.merging), len(k.again), len(k.looks))
	}
	for _, launch := range k.launches {
		if launch.method == "Spawn" && launch.spec.Role != claim.RoleArchitect {
			t.Fatalf("the already delivered issue spawned a new %s", launch.spec.Role)
		}
	}
	if got := k.view().PullRequests; len(got) != 1 || got[0].Merge != retroMergeCommit || got[0].Number != facts.Number {
		t.Fatalf("the closed issue changed the recorded delivery: %+v", got)
	}
}

func pendingAfterMergeRegisterRepository(t *testing.T, writer *scratchDispatch, project string) {
	t.Helper()
	path := "/api/v1/projects/" + project + "/default-repository"
	// An unchanged default does not make Dispatch read the repository from GitHub.
	dispatchCallAs(t, writer.base, http.MethodPut, path, map[string]any{"repo": nil}, nil, asPerson)
	dispatchCallAs(t, writer.base, http.MethodPut, path, map[string]string{"repo": liveRepo}, nil, asPerson)
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, withoutPool(t, writer.database))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var id int64
	if err := conn.QueryRow(ctx, `select coalesce(repository_id, 0) from project_repository_ids where project = $1 and repo = $2`,
		project, liveRepo).Scan(&id); err != nil || id != pendingAfterMergeRepositoryID {
		t.Fatalf("released Dispatch did not register GitHub repository ID %d for %s and %s: got %d, %v", pendingAfterMergeRepositoryID, project, liveRepo, id, err)
	}
	t.Logf("Released Dispatch registered GitHub repository ID %d for %s and %s before signed pull replay and task import.", id, project, liveRepo)
}

func pendingAfterMergeCompletions(t *testing.T, writer *scratchDispatch, issue string, pull int, head string, runs []lineRun) [2]report.StepRecord {
	t.Helper()
	client := dispatch.New(writer.base, api.DaemonAPIVersion(), dispatch.BearerTransport(writer.token, nil))
	steps, err := client.ReadTaskImportSteps(t.Context(), issue)
	if err != nil {
		t.Fatalf("read the steps published by the old writer for %s: %v", issue, err)
	}
	var completions [2]report.StepRecord
	for i, role := range []string{"implementer", "tester"} {
		runAt := slices.IndexFunc(runs, func(run lineRun) bool {
			return run.Task == "a" && run.Kind == "step" && run.Role == role && run.Run == "ended" &&
				run.Result == "passed" && run.Forgotten == ""
		})
		if runAt < 0 {
			t.Fatalf("the signed donor does not name a completed %s step of task a", role)
		}
		run := runs[runAt]
		stepAt := slices.IndexFunc(steps, func(step report.StepRecord) bool { return step.ID == run.ID })
		if stepAt < 0 {
			t.Fatalf("released Dispatch did not read the old writer's %s step %s", role, run.ID)
		}
		step := steps[stepAt]
		if step.Issue != issue || step.Kind != run.Kind || step.Task != run.Task || step.Role != role ||
			step.Result != "passed" || step.EndedAt == nil || step.Session == "" || step.Session != run.Session {
			t.Fatalf("the old writer's %s step does not record the donor's completed session on %s", role, issue)
		}
		if step.Repo == nil || *step.Repo != liveRepo || step.PullRequest == nil || *step.PullRequest != pull ||
			step.EndCommit == nil || *step.EndCommit != head {
			t.Fatalf("the old writer's %s step does not bind %s to %s#%d at %s", role, issue, liveRepo, pull, head)
		}
		if step.Report == nil || *step.Report == "" {
			t.Fatalf("the old writer's %s step has no published handoff", role)
		}
		completions[i] = step
	}
	return completions
}

func pendingAfterMergeInbox(t *testing.T, listener *idleRigListener, bus *nats.Conn, role, session string) <-chan record.Notice {
	t.Helper()
	inbox := make(chan record.Notice, 32)
	sub, err := bus.Subscribe(idleRigDeliverSubjectPrefix+session, func(msg *nats.Msg) {
		defer func() { _ = msg.Respond([]byte(idleRigRelayDone)) }()
		if msg.Header.Get(idleRigProbeHeader) == "1" {
			return
		}
		var envelope idleRigEnvelope
		var notice record.Notice
		if json.Unmarshal(msg.Data, &envelope) == nil && json.Unmarshal([]byte(envelope.Payload), &notice) == nil && notice.Kind != "" {
			inbox <- notice
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := bus.Flush(); err != nil {
		t.Fatal(err)
	}
	for _, call := range []struct {
		path string
		body map[string]any
	}{
		{"/v1/interests/subscribe", map[string]any{"session_id": session, "topics": []string{}, "self_subscribed": true,
			"delivery": map[string]any{"consumer": true, "epoch": "1"}}},
		{"/v1/roles/set", map[string]any{"session_id": session, "role": role}},
	} {
		if status, _ := listener.call(call.path, call.body); status != http.StatusOK {
			t.Fatalf("register %s for the retained role: status %d", call.path, status)
		}
	}
	return inbox
}
