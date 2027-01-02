package daemon

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const nativeRetroFindingPrefix = "Finding from the generated retrospective: "
const nativeRetroCloseCheck = "protected-change"

type nativeRetroPublication struct {
	Key, Target, Text      string
	Broker, MachineSubject string
}

type nativeRetroReply struct {
	Dispatch, Broker, MachineSubject, Issue, Thread string
}

func (p *idleRigRoleProcess) publishRetroFinding(work nativeRetroPublication) error {
	if p.role != string(claim.RoleRetro) || !strings.HasPrefix(work.Text, nativeRetroFindingPrefix) {
		return fmt.Errorf("finding command did not address the retrospective process")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	transport, err := nativeRetroSessionTransport(p.session, work.Broker, work.MachineSubject)
	if err != nil {
		return err
	}
	var answer listenerwire.PublishResponse
	if err := idleRigPostUnder(ctx, &http.Client{Transport: transport}, p.envoy+"/v1/publish", map[string]any{
		"topic": work.Target, "message": work.Text, "source": "agent", "source_session": p.session,
		"idempotency_key": work.Key,
	}, &answer); err != nil {
		return err
	}
	if !answer.Kept || answer.EventID == "" {
		return fmt.Errorf("listener did not retain the retrospective's finding")
	}
	return p.post(p.rig+"/agent/record", map[string]string{
		"pod": p.pod, "role": p.role, "kind": "message", "id": answer.EventID, "text": work.Text, "session": p.session,
	}, nil)
}

func (p *idleRigRoleProcess) replyToRetroFinding(item idleRigEnvelope) error {
	if p.role != string(claim.RoleArchitect) || !strings.HasPrefix(item.text(), nativeRetroFindingPrefix) {
		return nil
	}
	plan, err := p.plan()
	if err != nil {
		return err
	}
	if plan.RetroReply == nil {
		return fmt.Errorf("the architect has no original thread for this finding")
	}
	cfg := *plan.RetroReply
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	transport, err := nativeRetroSessionTransport(p.session, cfg.Broker, cfg.MachineSubject)
	if err != nil {
		return err
	}
	client := dispatch.New(cfg.Dispatch, api.DaemonAPIVersion(), transport, dispatch.WritesAs(p.session))
	return client.ReplyInThread(ctx, cfg.Issue, cfg.Thread, p.session, nativeRetroReplyBody(item.EventID, item.text()))
}

func nativeRetroSessionTransport(session, broker, machineSubject string) (http.RoundTripper, error) {
	getenv := getenvOf(map[string]string{
		cipherclient.IdentityVar: cipherclient.IdentityKubernetes, cipherclient.MachineTokenFileVar: machineSubject,
	})
	subject, err := cipherclient.MachineIdentity(getenv)
	if err != nil {
		return nil, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	login, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(broker), Key: key, Subject: subject, Session: session,
		NoLauncherCredential: true, HTTP: cipherclient.HTTPClient(), Log: quietLogger(),
	})
	if err != nil {
		return nil, err
	}
	return cipherclient.NewTokenTransport(login, http.DefaultTransport), nil
}

func nativeRetroReplyBody(event, text string) string {
	return fmt.Sprintf("Received retained finding %s: %s", event, text)
}

type nativeRetroProtectedFlow struct {
	driver             *tasksRig
	client             *dispatch.HTTPClient
	rosterFirst        *nativeRetroRosterFirst
	legacyExit         bool
	base, branch, head string
	pull               int
	merge              string
	finalization       int64
	close              dispatch.CloseRecord
	conversation       string
	acceptedCloses     int
}

type nativeRetroRosterFirst struct {
	queue   *taskIssueQueue
	closing chan struct{}
	proceed chan struct{}
}

func (f *nativeRetroProtectedFlow) prepare(r *idleWakeRig, st *store.Store, issue string) {
	t := r.t
	t.Helper()
	proof := liveProof{t: t, cfg: r.cfg, js: r.js, st: st, records: r.records, project: r.project}
	f.driver = newTasksPodRig(t, &proof, false)
	configureAttestationProvider(t, f.driver, nil)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: r.natsURL, github: f.driver.githubURL, env: createsStaged})
	r.cfg.DispatchURL, r.cfg.DispatchTokenBroker, r.cfg.DispatchTokenFile = board.base, true, ""
	proof.cfg = r.cfg
	f.driver.ownerStepsRig = &ownerStepsRig{stepRecordsRig: &stepRecordsRig{liveProof: proof, dispatch: board}, specs: map[string]string{}}
	f.client = typedPlanDispatchClient(t, r.cfg)
	r.agents.mu.Lock()
	r.agents.taskSlot = func(ctx context.Context, issue string, role claim.Role) (string, error) {
		launch, found, err := nativeRetroTaskLaunch(ctx, f.client, st, issue, role)
		if err != nil {
			return "", err
		}
		slot, ok := launch.Claim.Slot()
		if !found || !ok {
			return "", fmt.Errorf("the %s task has no bound launcher slot", role)
		}
		return string(slot), nil
	}
	r.agents.mu.Unlock()
	f.driver.person(http.MethodPost, "/api/v2/projects", map[string]string{"key": r.cfg.Project, "name": "Retrospective delivery"}, http.StatusCreated, nil)
	f.driver.person(http.MethodPatch, "/api/v2/projects/"+r.cfg.Project, map[string]any{"default_repository": liveRepo}, http.StatusOK, nil)
	var created scratchIssue
	f.driver.person(http.MethodPost, "/api/v1/issues", map[string]string{
		"project": r.cfg.Project, "title": "Deliver the change and reply to the finding", "spec": "Deliver the fixture change.\n",
	}, http.StatusCreated, &created)
	if created.Key != issue || created.PrimaryArtifactID == "" {
		t.Fatalf("Dispatch did not create the root %s with its own primary document", issue)
	}
	f.driver.specs[issue] = created.PrimaryArtifactID
	f.driver.issues = []walkIssue{{key: issue, title: "Deliver the change and reply to the finding"}}
	f.driver.on(issue)
	f.driver.person(http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, http.StatusOK, nil)
	verification := f.driver.document("verification.md", ":::check{#"+nativeRetroCloseCheck+" when=\"after_merge\"}\nVerify the change on the protected merge.\n:::\n")
	f.driver.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	f.branch, f.base = claim.IssueBranch(issue), f.driver.repo.Head(t, "main")
	f.head = f.driver.repo.Commit(t, f.branch, map[string]string{"change.txt": "protected change\n"}, "Implement the change")
	provider, number := attestationPull(f.driver, f.branch, f.head, f.base)
	f.pull = number
	if _, err := provider.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, liveRepo, f.base); err != nil {
		t.Fatalf("prepare the provider's protected branch: %v", err)
	}
}

func (f *nativeRetroProtectedFlow) start(r *nativeRetroFindingRig) {
	t, issue := r.t, r.issue.key
	t.Helper()
	r.architect = r.startArchitect(r.issue)
	r.original = r.agents.role(issue, string(claim.RoleArchitect))
	f.driver.d = r.api
	var thread dispatch.Comment
	f.driver.person(http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]string{
		"body": "Reply here with the exact retained finding once you have read it.",
	}, http.StatusCreated, &thread)
	if thread.ID == "" {
		t.Fatal("Dispatch gave the original conversation no thread id")
	}
	f.conversation = thread.ID
	broker := sharedScratchBroker()
	broker.sessionProjects.Store(r.original.Session, r.cfg.Project)
	t.Cleanup(func() { broker.sessionProjects.Delete(r.original.Session) })
	r.agents.setPlan(issue, string(claim.RoleArchitect), idleRigPlan{RetroReply: &nativeRetroReply{
		Dispatch: f.driver.dispatch.base, Broker: broker.url, MachineSubject: broker.machineTokenFile, Issue: issue, Thread: thread.ID,
	}})
	form := fmt.Sprintf(`:::plan_task{#work steps="implementer acceptance:owner" merges="true"}
Implement the change.
:::

:::plan_task{#review role="reviewer" needs=%[1]q attests=%[1]q pull_request=%[2]q}
Review the change.
:::
`, "dispatch://"+issue+"/artifact/plan-md#b-work", fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, f.pull))
	artifact := f.driver.document("plan.md", form)
	status, raw := r.api.request(http.MethodPost, "/legion/v1/grants", api.GrantRequest{
		SessionID: r.original.Session, Secret: r.original.Secret, Tree: issue, Issue: issue,
	}, false)
	var grant api.GrantResponse
	if err := json.Unmarshal(raw, &grant); status != http.StatusOK || err != nil || grant.GrantID == "" {
		t.Fatalf("request the original architect's plan grant: HTTP %d (%v)", status, err)
	}
	if status, body := r.api.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: grant.GrantID, Issue: issue, ArtifactID: artifact, Version: 1,
	}, false); status != http.StatusOK {
		t.Fatalf("register protected delivery plan: HTTP %d %s", status, body)
	}
	approveTypedPlan(f.driver)
	work := f.task(r, claim.RoleImplementer)
	f.report(r, work, report.Facts{Summary: "Implemented the change.", Commit: f.head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: f.pull}})
	owner := f.task(r, claim.RoleArchitect)
	if string(owner.Token) != r.original.Claim || owner.Session != r.original.Session {
		t.Fatal("the plan's acceptance step did not use the original architect's session")
	}
	f.report(r, owner, report.Facts{Summary: "Accepted the change.", Commit: f.head, Verdict: "pass", Body: "{}"})
	review := f.task(r, claim.RoleReviewer)
	f.report(r, review, report.Facts{Summary: "Reviewed the change.", Commit: f.head, Verdict: "pass", Body: "{}"})
	merger := f.task(r, claim.RoleMerger)
	r.retro = f.task(r, claim.RoleRetro)
	broker.sessionProjects.Store(r.retro.Session, r.cfg.Project)
	t.Cleanup(func() { broker.sessionProjects.Delete(r.retro.Session) })
	if before := r.api.claim(merger.Token); before.Locator == nil || before.Session != merger.Session || merger.Pending == nil {
		t.Fatal("the generated retrospective did not run beside the merger")
	}
	f.merge, f.finalization = observeFindingMerge(f.driver, r.listener, f.branch, f.head, f.pull)
	f.report(r, merger, report.Facts{Summary: "Merged the change.", Commit: f.head,
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: f.pull, MergeCommit: f.merge}})
	f.waitForCheck(r)
	f.driver.person(http.MethodPost, "/api/v1/issues/"+issue+"/results", map[string]string{
		"check": nativeRetroCloseCheck, "verdict": "pass", "commit": f.head,
		"observed":         "The check passed on the pull head, not on the protected merge.",
		"negative_control": "Do not supply a pass at the merge; Close must still refuse.",
	}, http.StatusCreated, nil)
	f.waitForCheck(r)
}

func (f *nativeRetroProtectedFlow) task(r *nativeRetroFindingRig, role claim.Role) supervise.Claim {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), 20*time.Second)
	defer cancel()
	var worker supervise.Claim
	testwait.WithinPolling(r.t, 20*time.Second, testwait.Poll, "the real launcher to register the bound "+string(role)+" turn", func() bool {
		launch, found, err := nativeRetroTaskLaunch(ctx, r.client, r.st, r.issue.key, role)
		if !found || err != nil {
			if err != nil && ctx.Err() == nil {
				r.t.Fatal(err)
			}
			return false
		}
		worker, found, err = r.st.ClaimOfProject(ctx, r.project, launch.Claim)
		if err != nil && ctx.Err() == nil {
			r.t.Fatal(err)
		}
		return found && worker.State == supervise.StateWorking && worker.Session != "" && worker.Pending != nil && worker.Pending.TaskLaunch != nil
	})
	if observed := r.agents.role(r.issue.key, string(role)); observed.Session != worker.Session || len(observed.Registrations) != 1 {
		r.t.Fatalf("%s claim and original process disagree on the task session", role)
	}
	return worker
}

func nativeRetroTaskLaunch(ctx context.Context, client *dispatch.HTTPClient, st *store.Store, issue string, role claim.Role) (store.SavedTaskLaunch, bool, error) {
	snapshot, err := client.WorkflowSnapshot(ctx, issue)
	if err != nil {
		return store.SavedTaskLaunch{}, false, err
	}
	taskRole := string(role)
	if role == claim.RoleArchitect {
		taskRole = "acceptance"
	}
	for _, slot := range snapshot.Tasks {
		if slot.Role == taskRole && slot.Attempt != "" {
			return st.LatestTaskLaunch(ctx, issue, slot.Key, slot.Attempt)
		}
	}
	return store.SavedTaskLaunch{}, false, nil
}

func (f *nativeRetroProtectedFlow) report(r *nativeRetroFindingRig, worker supervise.Claim, facts report.Facts) report.Receipt {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), 8*time.Second)
	defer cancel()
	launch := worker.Pending.TaskLaunch
	answer, err := r.client.SubmitRunReport(ctx, launch.Issue, launch.Attempt, report.Submission{
		Launch: launch.Launch, BindingID: worker.Pending.TaskLaunchProof.BindingID, Session: worker.Session, Facts: facts,
	})
	if err != nil || !answer.ForLaunch(launch.Issue, launch.Attempt, launch.Launch, worker.Session) {
		r.t.Fatalf("Dispatch did not accept the %s report for its exact launch: %+v (%v)", worker.Role, answer, err)
	}
	plan := r.agents.planOf(r.issue.key, string(worker.Role))
	plan.StayInTurn = false
	r.agents.setPlan(r.issue.key, string(worker.Role), plan)
	return answer
}

func (f *nativeRetroProtectedFlow) waitForCheck(r *nativeRetroFindingRig) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), 15*time.Second)
	defer cancel()
	testwait.WithinPolling(r.t, 15*time.Second, testwait.Poll, "Close to wait only for the check on the protected merge", func() bool {
		state, err := r.client.ReadCloseState(ctx, r.issue.key)
		if err != nil {
			return false
		}
		if state.State != "open" || state.Disposition != "" {
			r.t.Fatalf("Dispatch closed the issue before the required check: %+v", state)
		}
		if len(state.Blockers) != 1 || state.Blockers[0].Rule != "CLOSE_CHECK_PENDING" || len(state.Blockers[0].Checks) != 1 {
			return false
		}
		check := state.Blockers[0].Checks[0]
		return check.Check == nativeRetroCloseCheck && check.Repository == liveRepo && check.PullRequest == f.pull && check.MergeCommit == f.merge
	})
}

func (f *nativeRetroProtectedFlow) finishClose(r *nativeRetroFindingRig) {
	r.t.Helper()
	roster := f.rosterFirst
	var release func()
	if roster != nil {
		release = func() { close(roster.proceed) }
		defer func() {
			if release != nil {
				release()
			}
		}()
	}
	f.driver.person(http.MethodPost, "/api/v1/issues/"+r.issue.key+"/results", map[string]string{
		"check": nativeRetroCloseCheck, "verdict": "pass", "commit": f.merge,
		"observed":         "The report's head is included in the protected merge.",
		"negative_control": "Leave the protected result pending; Close must refuse.",
	}, http.StatusCreated, nil)
	ctx, cancel := context.WithTimeout(r.t.Context(), 30*time.Second)
	defer cancel()
	if roster != nil {
		testwait.ReceiveWithin(r.t, 15*time.Second, "the verified Close request", "pause its notification before Dispatch closes", roster.closing)
		r.setDaemonConsumerPaused(consumernames.DaemonDispatch, true)
		defer r.setDaemonConsumerPaused(consumernames.DaemonDispatch, false)
		release()
		release = nil
	}
	testwait.WithinPolling(r.t, 30*time.Second, testwait.Poll, "the real verified Close receipt and canonical event to reach the daemon", func() bool {
		closed, err := r.client.ReadCloseState(ctx, r.issue.key)
		if err != nil || closed.State != "closed" || closed.Disposition != "verified" || closed.Request == nil {
			return false
		}
		if closed.Request.Issue != r.issue.key || closed.Request.RequestID == "" || closed.Request.Outcome != "closed" || closed.Request.Code != "" {
			r.t.Fatalf("wrong Close receipt: %+v", closed.Request)
		}
		event, at := f.readCloseEvent(r, ctx, closed.Request.RequestID)
		if event.ID == 0 {
			return false
		}
		if roster != nil {
			if root := recordOf(r.t, r.pool, r.records, r.issue.key); root.VerifiedClosedRoot() {
				r.t.Fatal("the daemon already knew the verified Close before reading the roster")
			}
			listed, err := f.client.ListIssues(ctx, r.cfg.Project, nil)
			if err != nil {
				r.t.Fatalf("read the real Done roster: %v", err)
			}
			if !slices.ContainsFunc(listed, func(summary dispatch.IssueSummary) bool {
				return summary.Key == r.issue.key && summary.Status == "done" && summary.LastSeq >= event.Seq
			}) {
				r.t.Fatal("Dispatch did not list the closed issue on its Done roster")
			}
			if err := roster.queue.work.reconcileTaskAdmission(ctx, listed, false); err != nil {
				r.t.Fatalf("reconcile the real Done roster with the Close notification paused: %v", err)
			}
			if root := recordOf(r.t, r.pool, r.records, r.issue.key); !root.VerifiedClosedRoot() || !root.ClosedOnChecksAt.Equal(at) {
				r.t.Fatalf("the roster did not apply canonical Close %d at %s before the notification", event.ID, at)
			}
			roster = nil
		}
		root := recordOf(r.t, r.pool, r.records, r.issue.key)
		if event.Seq <= f.finalization || !root.VerifiedClosedRoot() || !root.ClosedOnChecksAt.Equal(at) || !r.architectStopped() {
			return false
		}
		f.close, r.closedAt = *closed.Request, at
		return true
	})
	view := readTypedPlan(r.t, r.client, r.issue.key)
	for _, pull := range view.PullRequests {
		if pull.Repository == liveRepo && pull.Number == f.pull && pull.Protected && pull.Merge == f.merge && pull.Head == f.head {
			r.closedPull = pull
			break
		}
	}
	if r.closedPull.Number == 0 {
		r.t.Fatal("verified Close did not retain the original protected merge")
	}
	f.acceptedCloses = f.closeCount(r)
	r.t.Logf("Dispatch verified Close %s on protected merge %s after provider event sequence %d", f.close.RequestID, f.merge, f.finalization)
}

func (f *nativeRetroProtectedFlow) readCloseEvent(r *nativeRetroFindingRig, ctx context.Context, requestID string) (result scratchEvent, closedAt time.Time) {
	r.t.Helper()
	events, err := r.client.EventsAfter(ctx, r.issue.key, f.finalization)
	if err != nil {
		return result, closedAt
	}
	for _, raw := range events {
		var event scratchEvent
		if err := json.Unmarshal(raw, &event); err != nil {
			r.t.Fatal(err)
		}
		if result.ID != 0 && event.Seq > result.Seq {
			status := event.status()
			if event.Type == "issue.reopened" || event.Type == "issue.updated" && status != "" && status != "done" {
				r.t.Fatalf("event %d reopened the verified Close %s", event.ID, requestID)
			}
		}
		if event.Type != "issue.closed" {
			continue
		}
		var payload struct {
			ClosedAt time.Time `json:"closed_at"`
			Close    struct {
				Disposition string `json:"disposition"`
				RequestID   string `json:"request_id"`
			} `json:"close"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			r.t.Fatal(err)
		}
		if result.ID != 0 || event.Actor != (scratchActor{Kind: "session", ID: dispatch.DaemonSession(r.cfg.Project)}) ||
			payload.Close.Disposition != "verified" || payload.Close.RequestID != requestID || payload.ClosedAt.IsZero() {
			r.t.Fatalf("unexpected or duplicate canonical Close: event %d, request %s", event.ID, payload.Close.RequestID)
		}
		result, closedAt = event, payload.ClosedAt
	}
	return result, closedAt
}

func (f *nativeRetroProtectedFlow) closeCount(r *nativeRetroFindingRig) int {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), 5*time.Second)
	defer cancel()
	provider, err := pgx.Connect(ctx, f.driver.dispatch.database)
	if err != nil {
		r.t.Fatal(err)
	}
	defer provider.Close(ctx)
	var count int
	if err := provider.QueryRow(ctx, `select count(*) from issue_close_requests where issue_key = $1`, r.issue.key).Scan(&count); err != nil {
		r.t.Fatal(err)
	}
	return count
}

func (r *nativeRetroFindingRig) setFindingWakePaused(pause bool) {
	r.t.Helper()
	r.setDaemonConsumerPaused(consumernames.DaemonWake, pause)
}

func (r *nativeRetroFindingRig) setDaemonConsumerPaused(kind consumernames.DaemonConsumerKind, pause bool) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), 4*time.Second)
	defer cancel()
	name := consumernames.DaemonConsumerName(r.cfg.Project, kind)
	if !pause {
		answer, err := r.js.ResumeConsumer(ctx, "ENVOY_NOTIFICATIONS", name)
		if err != nil || answer.Paused {
			r.t.Fatalf("resume the isolated daemon's wake durable: %v", err)
		}
		return
	}
	answer, err := r.js.PauseConsumer(ctx, "ENVOY_NOTIFICATIONS", name, time.Now().Add(2*time.Minute))
	if err != nil || !answer.Paused {
		r.t.Fatalf("pause the isolated daemon's wake durable: %v", err)
	}
}

func (f *nativeRetroProtectedFlow) publish(r *nativeRetroFindingRig, detail string) nativeRetroFinding {
	r.t.Helper()
	r.requireLiveRetro()
	role := string(r.token(r.architect))
	r.awaitNoLiveRoleHolder(role)
	text := nativeRetroFindingPrefix + detail
	plan := r.agents.planOf(r.issue.key, string(claim.RoleRetro))
	broker := sharedScratchBroker()
	plan.RetroPublish = &nativeRetroPublication{Key: uuid.NewString(), Target: notify.RoleTopicPrefix + role, Text: text,
		Broker: broker.url, MachineSubject: broker.machineTokenFile}
	return r.captureFinding(text, role, func() string {
		r.agents.setPlan(r.issue.key, string(claim.RoleRetro), plan)
		var id string
		testwait.WithinPolling(r.t, 8*time.Second, testwait.Poll, "the original live retrospective to publish the kept finding", func() bool {
			for _, sent := range r.agents.messages(r.issue.key, string(claim.RoleRetro)) {
				if sent.Text == text && sent.Session == r.retro.Session {
					id = sent.ID
					return id != ""
				}
			}
			return false
		})
		plan.RetroPublish = nil
		r.agents.setPlan(r.issue.key, string(claim.RoleRetro), plan)
		return id
	})
}

func (f *nativeRetroProtectedFlow) replyCount(r *nativeRetroFindingRig, finding nativeRetroFinding) int {
	n, _ := f.findingReplies(r, finding)
	return n
}

func (f *nativeRetroProtectedFlow) findingReplies(r *nativeRetroFindingRig, finding nativeRetroFinding) (int, string) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), 4*time.Second)
	defer cancel()
	thread, err := r.client.Thread(ctx, f.conversation)
	if err != nil || thread.Root.ID != f.conversation {
		r.t.Fatalf("read the original Dispatch thread %s: %v", f.conversation, err)
	}
	var n int
	var id string
	for _, reply := range thread.Replies {
		if reply.Body != nativeRetroReplyBody(finding.id, finding.text) {
			continue
		}
		if reply.ID == "" || reply.Author.Kind != "session" || reply.Author.ID != r.original.Session {
			r.t.Fatalf("reply to finding %s came from %s, not original architect %s", finding.id, reply.Author.ID, r.original.Session)
		}
		n++
		id = reply.ID
	}
	return n, id
}

func (f *nativeRetroProtectedFlow) awaitReply(r *nativeRetroFindingRig, finding nativeRetroFinding) {
	r.t.Helper()
	testwait.WithinPolling(r.t, 15*time.Second, testwait.Poll, "Dispatch to record one authenticated reply in the original thread", func() bool {
		return f.replyCount(r, finding) == 1
	})
	resumed := r.api.claim(r.token(r.architect))
	observed := r.agents.role(r.architect.key, string(r.architect.role))
	if resumed.Session != r.original.Session || !slices.Equal(observed.Resumes, []string{"", r.original.SessionFile}) {
		r.t.Fatalf("the reply's live process did not resume the original architect conversation %s", r.original.Session)
	}
	r.t.Logf("one authenticated reply to finding %s from original session %s in Dispatch thread %s", finding.id, r.original.Session, f.conversation)
}

func (f *nativeRetroProtectedFlow) assertReplay(r *nativeRetroFindingRig, finding nativeRetroFinding) {
	r.t.Helper()
	r.awaitListenerAck(r.replay(finding.kept))
	r.awaitWakeAck(finding, r.replay(finding.wake))
	r.requireFindingOnce(finding)
	if got := f.replyCount(r, finding); got != 1 {
		r.t.Fatalf("replayed finding %s has %d authenticated replies, want one", finding.id, got)
	}
	ctx, cancel := context.WithTimeout(r.t.Context(), 5*time.Second)
	defer cancel()
	state, err := r.client.ReadCloseState(ctx, r.issue.key)
	event, _ := f.readCloseEvent(r, ctx, f.close.RequestID)
	if err != nil || state.Request == nil || *state.Request != f.close || event.ID == 0 || f.closeCount(r) != f.acceptedCloses {
		r.t.Fatalf("finding replay changed the original verified Close %s or requested another Close: %v", f.close.RequestID, err)
	}
	launch := r.readRetroLaunch()
	launches, err := r.st.TaskLaunches(ctx, r.issue.key, launch.Task)
	if err != nil || len(launches) != 1 || launches[0].Session != r.retro.Session {
		r.t.Fatalf("finding replay changed the original retrospective launch: %v", err)
	}
}

func (f *nativeRetroProtectedFlow) replayReplyAcrossRestart(r *nativeRetroFindingRig, finding nativeRetroFinding) {
	r.t.Helper()
	count, replyID := f.findingReplies(r, finding)
	if count != 1 {
		r.t.Fatalf("capture the original reply before restart: got %d, want one", count)
	}
	subject := "notifications.dispatch.issue." + r.cfg.Project + "." + r.issue.key + ".comment.created"
	original := r.storedAfter(subject, finding.wake.Sequence+1, func(data []byte) bool {
		var item idleRigEnvelope
		var event scratchEvent
		var payload struct {
			ID string `json:"id"`
		}
		return json.Unmarshal(data, &item) == nil && json.Unmarshal([]byte(item.Payload), &event) == nil &&
			event.Type == "comment.created" && event.Actor == (scratchActor{Kind: "session", ID: r.original.Session}) &&
			json.Unmarshal(event.Payload, &payload) == nil && payload.ID == replyID
	})
	ctx := r.t.Context()
	await := func(seq uint64) {
		r.t.Helper()
		name := consumernames.DaemonConsumerName(r.cfg.Project, consumernames.DaemonDispatch)
		testwait.WithinPolling(r.t, 15*time.Second, testwait.Poll, "daemon to acknowledge the authenticated reply", func() bool {
			durable, err := r.js.Consumer(ctx, "ENVOY_NOTIFICATIONS", name)
			return err == nil && durable.CachedInfo().AckFloor.Stream >= seq
		})
	}
	await(original.Sequence)
	r.restart()
	await(r.replay(original))
	if got, id := f.findingReplies(r, finding); got != 1 || id != replyID {
		r.t.Fatalf("restart and reply replay changed the original reply: count %d, reply %q, want exactly %q", got, id, replyID)
	}
}

func runProtectedRetroFinding(t *testing.T, exitBeforeClose, keepWorking bool, rosterFirst *nativeRetroRosterFirst) {
	t.Helper()
	runProtectedRetroFindingWith(t, exitBeforeClose, keepWorking, rosterFirst, nil)
}

func runProtectedRetroFindingWith(t *testing.T, exitBeforeClose, keepWorking bool, rosterFirst *nativeRetroRosterFirst, afterReplay func(*nativeRetroFindingRig, nativeRetroFinding)) {
	t.Helper()
	flow := &nativeRetroProtectedFlow{rosterFirst: rosterFirst}
	r := makeNativeRetroFindingRig(t, flow)
	original := r.api.claim(r.token(r.architect))
	if original.Locator == nil || original.Session != r.original.Session {
		t.Fatal("the original architect has no live process before Close")
	}
	if exitBeforeClose {
		r.stopArchitect()
	} else {
		flow.finishClose(r)
		r.requireLiveRetro()
	}
	r.awaitProcessGone("original architect", *original.Locator)
	r.setFindingWakePaused(true)
	finding := flow.publish(r, "the empty input needs its own example.")
	if wakeAcked(t.Context(), r.js, r.cfg.Project, finding.wake.Sequence) {
		t.Fatal("the project took the retained finding before the gated restart")
	}
	var endedAt time.Time
	if !keepWorking {
		endedAt = r.reportAndExitRetro()
		if !finding.kept.Time.Before(endedAt) {
			t.Fatal("the retained finding was not originally sent by the still-live retrospective")
		}
	}
	if exitBeforeClose {
		flow.finishClose(r)
		var scheduled int
		err := r.pool.QueryRow(t.Context(), `select count(*) from outbox
			where kind = 'linger_close' and issue = $1 and (payload->>'retroCloseAt')::timestamptz = $2 and next_at = $3`,
			r.issue.key, r.closedAt, endedAt.Add(time.Hour)).Scan(&scheduled)
		if err != nil || scheduled != 1 {
			t.Fatalf("verified Close after the retrospective exited queued %d expiries before the finding was taken, want 1: %v", scheduled, err)
		}
	}
	if !keepWorking {
		if endedAt.Before(r.closedAt) != exitBeforeClose {
			t.Fatalf("unexpected ordering: exact exit %s, verified Close %s", endedAt, r.closedAt)
		}
		r.requireWakeWindow(endedAt)
	}
	r.stopDaemon()
	r.holdFindingStarts()
	r.boot()
	r.setFindingWakePaused(false)
	r.awaitWakeAck(finding, finding.wake.Sequence)
	r.requireQueuedFindingStarts(1)
	if afterReplay != nil {
		queued, generation := queuedNativeRetroStartAtClose(t, r, r.closedAt)
		if flow.replyCount(r, finding) != 0 || !r.architectStopped() {
			t.Fatal("the architect observed the finding before the queued start crossed restart")
		}
		r.restart()
		restored, restoredGeneration := queuedNativeRetroStartAtClose(t, r, r.closedAt)
		if restored != queued || restoredGeneration != generation {
			t.Fatalf("restart changed retained start row %d generation %d to %d generation %d", queued, generation, restored, restoredGeneration)
		}
		t.Logf("restart retained queued architect start %d at generation %d", restored, restoredGeneration)
	}
	findings := []nativeRetroFinding{finding}
	coalesce := func(detail string) {
		if !keepWorking {
			return
		}
		next := flow.publish(r, detail)
		r.awaitWakeAck(next, next.wake.Sequence)
		r.requireQueuedFindingStarts(1)
		findings = append(findings, next)
	}
	coalesce("the fallback also needs an example.")
	gate := &nativeRetroStartGate{entered: make(chan int64), release: make(chan struct{})}
	r.startGate.Store(gate)
	defer r.startGate.Store(nil)
	start := r.releaseFindingStarts()
	select {
	case row := <-gate.entered:
		if row != start {
			t.Fatalf("wrong retained finding start: got %d, want %d", row, start)
		}
	case <-time.After(15 * time.Second):
		r.failFindingStart(finding, start)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	var leased bool
	if err := r.pool.QueryRow(ctx, `select lease_until > next_at from outbox where issue = $1 and id = $2`, r.issue.key, start).Scan(&leased); err != nil || !leased {
		t.Fatalf("the exact architect start %d is not leased: %v", start, err)
	}
	coalesce("the replay should not produce a second reply.")
	close(gate.release)
	for _, finding := range findings {
		flow.awaitReply(r, finding)
	}
	if !exitBeforeClose && !keepWorking {
		flow.replayReplyAcrossRestart(r, finding)
	}
	for _, finding := range findings {
		flow.assertReplay(r, finding)
	}
	if !exitBeforeClose && !keepWorking {
		r.requireProcessStarts(2)
	}
	if afterReplay != nil {
		afterReplay(r, finding)
		return
	}
	if keepWorking {
		r.requireLiveRetro()
	} else {
		r.requireExpiryEndsArchitect(endedAt)
	}
}
