package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type closeAsks struct {
	ask     func(context.Context, string, dispatch.CloseRequest) (dispatch.CloseRecord, error)
	answers []string
}

func (c *closeAsks) request(ctx context.Context, issue string, request dispatch.CloseRequest) (dispatch.CloseRecord, error) {
	answer, err := c.ask(ctx, issue, request)
	var refusal *dispatch.Error
	switch {
	case errors.As(err, &refusal):
		c.answers = append(c.answers, refusal.Code)
	case err != nil:
		c.answers = append(c.answers, err.Error())
	default:
		c.answers = append(c.answers, answer.Outcome)
	}
	return answer, err
}

func scratchCloses(t *testing.T, baseURL string) *closeAsks {
	t.Helper()
	cfg := config.Config{Project: "LEGION", DispatchURL: baseURL, DispatchTokenBroker: true}
	environ := sharedScratchBroker().withDaemonIdentity(nil)
	transport, err := settledDispatch(t.Context(), cfg, func(name string) string {
		value, _ := envValue(environ, name)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatalf("authenticate the daemon to scratch Dispatch: %v", err)
	}
	return &closeAsks{ask: daemonDispatchClient(cfg, transport, "").RequestClose}
}

func TestSettledCloseRefusalReachesTheArchitectSession(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const project, repository = "LEGION", "acme/widgets"
	const pending = "CLOSE_CHECK_PENDING"

	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	issue := createScratchDispatchIssue(t, board.base, "legion")
	setDispatchStatus(t, board.base, issue, "in_progress")
	recordScratchProtectedMerges(t, board.database, scratchProtectedMerge{issue: issue})
	fixture := &personHandoverRig{t: t, baseURL: board.base}
	checkBlock := func(id string) string {
		return ":::check{#" + id + " when=\"after_merge\"}\nVerify " + id + " on the protected merge.\n:::\n"
	}
	const firstCheck = "merge-smoke"
	verification := fixture.uploadDocument(issue, "verification.md", checkBlock(firstCheck))
	fixture.approve(verification)
	addCheck := func(id string) {
		t.Helper()
		fixture.editDocument(verification, map[string]string{"op": "insert", "after": "end", "markdown": checkBlock(id)})
		fixture.approve(verification)
	}

	token := mustClaimToken(t, issue, claim.RoleArchitect)
	live := newRealServiceRigFor(t, project, nil, string(token))
	session, epoch := live.claims(t, string(token))
	conn := live.daemon(t, tokenAccount, true)
	service, err := notify.NewRoleService(project, func() *nats.Conn { return conn })
	if err != nil {
		t.Fatal(err)
	}
	publisher := notify.BySide(service, notify.New(live.listener.url, live.listener.bearer))
	if holder, err := publisher.RoleHolder(ctx, string(token)); err != nil || holder.Session != session || holder.State != notify.StateLive || holder.Epoch != epoch {
		t.Fatalf("the architect's live role holder = %+v, %v, want %s with epoch %d", holder, err, session, epoch)
	}

	st := openOutboxStore(t, isolatedOutboxPool(t))
	pool, records := st.Pool(), record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{
		Key: issue, Project: project, Tree: issue, Title: issue, Repo: repository, GitHubRepo: repository, DefaultBranch: "main",
		Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Phase: phase.Implementing, Rank: "U",
	})
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, issue, supervise.StateWorking, session)
	client := dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, project, nil))
	closes := scratchCloses(t, board.base)
	runner := &outbox{
		pool: pool, records: records, project: "legion", dispatchProject: project, supervisor: sup, notices: publisher,
		log: quietLogger(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	work := &workflowRuntime{
		pool: pool, bootStore: st, records: records, dispatch: client, projectID: "legion", dispatchProject: project,
		log: quietLogger(), requestClose: closes.request,
	}
	work.outboxWake.Store(runner)
	held := native.HeldRole{Role: string(token), Project: project, HolderEpoch: epoch}
	var after uint64

	receive := func(t *testing.T, label string) []record.Notice {
		t.Helper()
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("deliver %s: %v", label, err)
		}
		barrier := "after " + label
		if sent, err := publisher.Publish(ctx, notify.RoleTopicPrefix+string(token), barrier, nil, "close-notice-"+label); err != nil || sent.Holder != session {
			t.Fatalf("send barrier to %s after %s: %+v, %v", session, label, sent, err)
		}
		request, err := native.EncodeRoleCatchupRequest(native.RoleCatchupRequest{HeldRole: held, After: after})
		if err != nil {
			t.Fatal(err)
		}
		page, err := native.DecodeRoleCatchupAnswer(live.calls(t, session, native.RoleCallVerbCatchup, request))
		if err != nil || page.Result != native.RoleCatchupResultPage || page.More || page.GapAt != 0 {
			t.Fatalf("read %s's role mailbox after %s: %+v, %v", session, label, page, err)
		}
		var notices []record.Notice
		for i, copy := range page.Copies {
			var envelope idleRigEnvelope
			if err := json.Unmarshal([]byte(copy.Body), &envelope); err != nil {
				t.Fatalf("decode a message to %s: %v", session, err)
			}
			if envelope.PayloadSummary == barrier {
				if i != len(page.Copies)-1 {
					t.Fatalf("session %s received messages after the barrier for %s: %+v", session, label, page.Copies[i+1:])
				}
				after = page.Next
				return notices
			}
			var notice record.Notice
			if err := json.Unmarshal([]byte(envelope.Payload), &notice); err != nil || notice.Kind != "close-refused" {
				t.Fatalf("session %s received payload %s, want a close-refused notice: %v", session, envelope.Payload, err)
			}
			notices = append(notices, notice)
		}
		t.Fatalf("session %s did not receive the barrier after %s: %+v", session, label, page)
		return nil
	}

	var revision int64
	var checks []dispatch.WorkflowCheck
	for _, tc := range []struct {
		name, check, snapshotState string
		add, edit, wantsNotice     bool
	}{
		{name: "first-close", check: firstCheck, snapshotState: "unknown", wantsNotice: true},
		{name: "repeat-cause", check: firstCheck, snapshotState: "unknown", edit: true},
		{name: "changed-cause", check: "merge-api", snapshotState: "unknown", add: true, wantsNotice: true},
		{name: "snapshot-passed", check: "merge-storage", snapshotState: "yes", add: true, wantsNotice: true},
		{name: "snapshot-absent", check: "merge-metrics", add: true, wantsNotice: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.add {
				addCheck(tc.check)
			}
			if tc.edit {
				fixture.comment(issue, "An unrelated comment changes the issue revision.")
			}
			before, err := client.ReadCloseState(ctx, issue)
			if err != nil || before.State != "open" || before.Revision <= revision {
				t.Fatalf("before %s: Dispatch close state %+v, %v, want open at a revision after %d", tc.name, before, err, revision)
			}
			revision = before.Revision
			snapshot := settledTaskSnapshot(project, issue)
			snapshot.Revision = revision
			if tc.snapshotState != "" {
				if tc.wantsNotice {
					checks = append(checks, dispatch.WorkflowCheck{ID: tc.check})
				}
				for i := range checks {
					checks[i].State = tc.snapshotState
				}
				snapshot.Checks = []dispatch.WorkflowCheckSet{{Repository: repository, Current: true, Checks: checks}}
			}
			beforeRequests := len(closes.answers)
			if err := work.applyTaskSnapshot(ctx, snapshot, client, nil); err != nil {
				t.Fatalf("reconcile the settled task snapshot: %v", err)
			}
			if got := closes.answers[beforeRequests:]; !slices.Equal(got, []string{pending}) {
				t.Fatalf("Dispatch close answers = %q, want one %s", got, pending)
			}
			after, err := client.ReadCloseState(ctx, issue)
			if err != nil || after.State != "open" {
				t.Fatalf("after %s: Dispatch close state %+v, %v, want open", tc.name, after, err)
			}
			notices := receive(t, tc.name)
			if !tc.wantsNotice {
				if len(notices) != 0 {
					t.Fatalf("session %s received %d repeat notices, want zero: %+v", session, len(notices), notices)
				}
				return
			}
			if len(notices) != 1 {
				t.Fatalf("session %s received %d close-refused notices, want one: %+v", session, len(notices), notices)
			}
			notice := notices[0]
			if notice.Role != claim.RoleArchitect || !strings.Contains(notice.Reason, pending) || !strings.Contains(notice.Reason, tc.check) {
				t.Fatalf("session %s received %+v, want the architect's refusal naming %s", session, notice, tc.check)
			}
			if !strings.Contains(notice.Reason, "run the check and record its result yourself") ||
				!strings.Contains(notice.Reason, "add a task with role design that waits for delivery, runs the check and records its result") {
				t.Errorf("session %s received %q, want both remedies: the architect runs and records the check or assigns a design task to do both", session, notice.Reason)
			}
		})
	}
}

func TestSignedDirectCheckTellsTheOriginalArchitectWhatStillLacksAPass(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const project, repo, first, second = "LEGION", "acme/widgets", "merge-smoke", "merge-storage"
	merge := fmt.Sprintf("%040x", 1000)
	laterMerge := fmt.Sprintf("%040x", 1001)
	unmerged := fmt.Sprintf("%040x", 42)
	github := newDoneByChecksGitHub(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{github: github.url})
	issue := createScratchDispatchIssue(t, board.base, "legion")
	dispatchCall(t, board.base, http.MethodPatch, "/api/v2/projects/"+project, map[string]any{"default_repository": repo}, nil)
	setDispatchStatus(t, board.base, issue, "in_progress")
	github.open(42, claim.IssueBranch(issue), unmerged)
	github.merge(42, merge)
	failedBuild := github.commitOnMain(fmt.Sprintf("%040x", 1044))
	repairedBuild := github.commitOnMain(fmt.Sprintf("%040x", 1045))
	repeatedFailureBuild := github.commitOnMain(fmt.Sprintf("%040x", 1047))
	secondRepairBuild := github.commitOnMain(fmt.Sprintf("%040x", 1048))
	github.open(43, claim.IssueBranch(issue), fmt.Sprintf("%040x", 43))
	github.merge(43, laterMerge)
	retainedBuild := github.commitOnMain(fmt.Sprintf("%040x", 1046))
	priorRepairBuild := github.commitOnMain(fmt.Sprintf("%040x", 1049))
	thirdMerge := fmt.Sprintf("%040x", 1002)
	fourthMerge := fmt.Sprintf("%040x", 1003)
	github.open(44, claim.IssueBranch(issue), fmt.Sprintf("%040x", 44))
	github.merge(44, thirdMerge)
	github.open(45, claim.IssueBranch(issue), fmt.Sprintf("%040x", 45))
	github.merge(45, fourthMerge)
	recordScratchProtectedMerges(t, board.database,
		scratchProtectedMerge{issue: issue}, scratchProtectedMerge{issue: issue},
		scratchProtectedMerge{issue: issue}, scratchProtectedMerge{issue: issue})
	setMergeVisible := func(visible bool, pulls ...int) {
		t.Helper()
		conn, err := pgx.Connect(ctx, board.database)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(ctx)
		tag, err := conn.Exec(ctx, `update pull_request_heads set attribution_complete = $1
			where issue_key = $2 and number = any($3)`, visible, issue, pulls)
		if err != nil || tag.RowsAffected() != int64(len(pulls)) {
			t.Fatalf("set merge visibility of %v to %v: %v, %v", pulls, visible, tag, err)
		}
	}
	setMergeVisible(false, 44, 45)
	token := mustClaimToken(t, issue, claim.RoleArchitect)
	mail := newRealServiceRigFor(t, project, nil, string(token))
	session, epoch := mail.claims(t, string(token))
	conn := mail.daemon(t, tokenAccount, true)
	service, err := notify.NewRoleService(project, func() *nats.Conn { return conn })
	if err != nil {
		t.Fatal(err)
	}
	publisher := notify.BySide(service, notify.New(mail.listener.url, mail.listener.bearer))
	st := openOutboxStore(t, isolatedOutboxPool(t))
	pool, records := st.Pool(), record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{
		Key: issue, Project: project, Tree: issue, Title: issue, Repo: repo, GitHubRepo: repo, DefaultBranch: "main",
		Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Phase: phase.Verifying, Rank: "U",
	})
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, issue, supervise.StateWorking, session)
	client := dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, project, nil))
	if err := client.PutRoleHolders(ctx, issue, []dispatch.RoleHolder{{Role: string(claim.RoleArchitect), Session: session, Claim: string(token)}}); err != nil {
		t.Fatalf("publish the architect's role: %v", err)
	}
	signed := &provenSessionsRun{stepRecordsRig: &stepRecordsRig{liveProof: liveProof{t: t, cfg: config.Config{Project: project}}, dispatch: board}}
	engine := func() *workflow.Engine {
		return workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	}
	var outboxClockAdvance time.Duration
	runner := func() *outbox {
		return &outbox{pool: pool, records: records, project: "legion", dispatchProject: project, supervisor: sup,
			notices: publisher, dispatch: client, closeState: client.ReadCloseState, log: quietLogger(),
			now:           func() time.Time { return time.Now().Add(outboxClockAdvance) },
			owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	}
	recordResult := func(check, verdict, commit string) intake.IssueHint {
		t.Helper()
		before, err := client.ReadCloseState(ctx, issue)
		if err != nil {
			t.Fatal(err)
		}
		status, answer := signed.provenAs(session, http.MethodPost, "/api/v2/issues/"+issue+"/results",
			map[string]any{"check": check, "verdict": verdict, "commit": commit, "observed": "The approved procedure ran on the named build.",
				"negative_control": "Remove the storage round-trip and verify that the build no longer returns the stored widgets."})
		var recorded struct {
			Result struct{ ID, Role string }
		}
		if status != http.StatusCreated || json.Unmarshal(answer, &recorded) != nil || recorded.Result.ID == "" || recorded.Result.Role != "architect" {
			t.Fatalf("the signed %s of %s by %s at %s answered %d %s", verdict, check, session, commit, status, answer)
		}
		events, err := client.EventsAfter(ctx, issue, before.Revision)
		if err != nil {
			t.Fatal(err)
		}
		for _, raw := range events {
			var event dispatch.Event
			var payload struct {
				Result string `json:"result_id"`
			}
			if json.Unmarshal(raw, &event) != nil || event.Type != "result.recorded" ||
				json.Unmarshal(event.Payload, &payload) != nil || payload.Result != recorded.Result.ID {
				continue
			}
			if event.Actor.ID != session || !event.Actor.Proven {
				t.Fatalf("stored result %s has actor %+v, want the proved architect %s", payload.Result, event.Actor, session)
			}
			return intake.IssueHint{Issue: issue, Event: event.ID, Revision: event.Seq, Kind: event.Type}
		}
		t.Fatalf("Dispatch recorded result %s without publishing its fact", recorded.Result.ID)
		return intake.IssueHint{}
	}
	apply := func(fact intake.Fact, id string) {
		t.Helper()
		if result, err := intake.ApplyFact(ctx, pool, "dispatch", id, fact, engine()); err != nil || result.Refusal != nil {
			t.Fatalf("apply %s: %+v, %v", id, result, err)
		}
	}
	applyResult := func(hint intake.IssueHint) {
		t.Helper()
		fact, err := intake.ReadTaskIssueFact(ctx, client.IssueEvent, hint)
		if err != nil {
			t.Fatalf("decode stored result event %d: %v", hint.Event, err)
		}
		if result, err := intake.ApplyFact(ctx, pool, "direct-verification-result", intake.DispatchEventID(hint.Event), fact, engine()); err != nil || result.Refusal != nil {
			t.Fatalf("apply stored result event %d: %+v, %v", hint.Event, result, err)
		}
	}
	retained := func(label string, pull int, commit string, boot int64) {
		t.Helper()
		opened := time.Now().UTC().Add(-time.Hour)
		putProductionCheck(t, pool, records, record.ProductionCheck{
			Issue: issue, Project: project, Tree: issue, Repo: repo, Number: pull, MergeSHA: commit,
			Role: claim.RoleTester, OpenedAt: opened, BoundAt: opened.Add(2 * time.Hour), Looks: 1, Generation: 1, OpenedGeneration: 1,
		})
		apply(intake.DaemonBooted{Boot: boot}, label)
		if check := readProductionCheck(t, pool, records, issue); check.Open() || check.Outcome != record.CheckNotRun {
			t.Fatalf("the boot did not finish retained production for %s#%d: %+v", repo, pull, check)
		}
	}
	reason := func(pull int, commit, check string) string {
		return fmt.Sprintf("%s#%d at %s still needs a passing result for %s.", repo, pull, commit, check)
	}
	var after uint64
	await := func(label string, expected ...string) {
		t.Helper()
		r := runner()
		for range 2 {
			if err := r.RunOnce(ctx); err != nil {
				t.Fatalf("deliver notices after %s: %v", label, err)
			}
		}
		barrier := "after " + label
		if sent, err := publisher.Publish(ctx, notify.RoleTopicPrefix+string(token), barrier, nil, "check-notice-"+label); err != nil || sent.Holder != session {
			t.Fatalf("send barrier to %s: %+v, %v", session, sent, err)
		}
		request, err := native.EncodeRoleCatchupRequest(native.RoleCatchupRequest{
			HeldRole: native.HeldRole{Role: string(token), Project: project, HolderEpoch: epoch}, After: after})
		if err != nil {
			t.Fatal(err)
		}
		page, err := native.DecodeRoleCatchupAnswer(mail.calls(t, session, native.RoleCallVerbCatchup, request))
		if err != nil || page.Result != native.RoleCatchupResultPage || page.More || page.GapAt != 0 || len(page.Copies) == 0 {
			t.Fatalf("read %s's mailbox after %s: %+v, %v", session, label, page, err)
		}
		var reasons []string
		barrierSeen := false
		for i, copy := range page.Copies {
			var envelope idleRigEnvelope
			if err := json.Unmarshal([]byte(copy.Body), &envelope); err != nil {
				t.Fatal(err)
			}
			if i == len(page.Copies)-1 && envelope.PayloadSummary == barrier {
				barrierSeen = true
				break
			}
			var notice record.Notice
			if err := json.Unmarshal([]byte(envelope.Payload), &notice); err != nil || notice.Kind != "production-verification-ended" {
				t.Fatalf("unexpected notice in %s's mailbox after %s: %v %s", session, label, err, copy.Body)
			}
			reasons = append(reasons, notice.Reason)
		}
		if !barrierSeen {
			t.Fatalf("%s's mailbox did not contain the barrier after %s", session, label)
		}
		after = page.Next
		if !slices.Equal(reasons, expected) {
			close, err := client.ReadVerificationCloseState(ctx, issue, "")
			_, results := signed.provenAs(session, http.MethodGet, "/api/v2/issues/"+issue+"/checks", nil)
			t.Fatalf("%s's mailbox after %s has %d notices %q, want %d notices %q. Dispatch's deliveries: %+v (%v). Results: %s",
				session, label, len(reasons), reasons, len(expected), expected, close.Verification, err, results)
		}
		t.Logf("%s after %s received %d notices %q", session, label, len(reasons), reasons)
	}

	retained("boot-without-required-checks", 42, merge, 1)
	await("no-required-checks")
	fixture := &personHandoverRig{t: t, baseURL: board.base}
	document := fixture.uploadDocument(issue, "verification.md", fmt.Sprintf(
		":::check{#%s when=\"after_merge\"}\nVerify the smoke path on the build.\n:::\n\n:::check{#%s when=\"after_merge\"}\nVerify storage on the build.\n:::\n", first, second))
	fixture.approve(document)
	applyResult(recordResult(second, "pass", unmerged))
	await("unmerged-build")
	var waiting bool
	if err := pool.QueryRow(ctx, `select exists(select from outbox where issue = $1 and kind = $2)`,
		issue, record.OutboxKindOutstandingDeliveryCheckRead).Scan(&waiting); err != nil || waiting {
		t.Fatalf("verification reads still waiting after a known unrelated build = %v, %v", waiting, err)
	}
	setMergeVisible(false, 42, 43)
	passed := recordResult(first, "pass", merge)
	applyResult(passed)
	apply(intake.DaemonBooted{Boot: 2}, "boot-before-first-receipt")
	applyResult(passed)
	await("first-pass-before-protected-merge")
	setMergeVisible(true, 42, 43)
	outboxClockAdvance += 2 * time.Minute
	await("first-pass", reason(42, merge, second))
	applyResult(passed)
	await("replay-after-restart")
	applyResult(recordResult(first, "pass", merge))
	await("same-outstanding-list")
	applyResult(recordResult(second, "pass", merge))
	await("last-pass")
	failed := recordResult(second, "fail", failedBuild)
	applyResult(failed)
	await("failure-after-all-passed", reason(42, merge, second))
	applyResult(failed)
	await("replayed-failure")
	applyResult(recordResult(second, "pass", repairedBuild))
	applyResult(recordResult(second, "fail", repeatedFailureBuild))
	await("pass-and-failure-before-the-outbox-drains", reason(42, merge, second))
	applyResult(recordResult(second, "pass", secondRepairBuild))
	await("earlier-delivery-repaired")
	applyResult(recordResult(first, "pass", laterMerge))
	await("later-delivery", reason(43, laterMerge, second))
	applyResult(recordResult(second, "pass", laterMerge))
	await("later-delivery-complete")
	recordResult(second, "fail", retainedBuild)
	setMergeVisible(false, 43)
	retained("boot-with-retained-production", 43, laterMerge, 3)
	await("retained-production-before-protected-merge")
	setMergeVisible(true, 43)
	outboxClockAdvance += 2 * time.Minute
	await("retained-production-ended", reason(43, laterMerge, second))
	apply(intake.DaemonBooted{Boot: 4}, "boot-after-retained-production")
	await("retained-production-restart")
	applyResult(recordResult(second, "pass", priorRepairBuild))
	await("original-deliveries-complete")
	finalized := func(pull int, merge string) intake.IssueHint {
		t.Helper()
		setMergeVisible(true, pull)
		conn, err := pgx.Connect(ctx, board.database)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(ctx)
		hint := intake.IssueHint{Issue: issue, Kind: intake.PullRequestFinalizedEventType, Reload: true}
		err = conn.QueryRow(ctx, `with next as (
			update issues set last_seq = last_seq + 1 where key = $1 returning last_seq
		)
		insert into events (issue_key, seq, type, actor, payload, notify)
		select $1, last_seq, $2, '{"kind":"system","id":"pull-request-finalized"}',
			jsonb_build_object('repository', $3::text, 'number', $4::int, 'merge', $5::text,
				'base', 'main', 'state', 'merged', 'protected', true), false from next
		returning id, seq`, issue, hint.Kind, repo, pull, merge).Scan(&hint.Event, &hint.Revision)
		if err != nil {
			t.Fatalf("store the finalization of %s#%d: %v", repo, pull, err)
		}
		return hint
	}
	applyFinalized := func(hint intake.IssueHint) {
		t.Helper()
		work := &workflowRuntime{pool: pool, dispatch: client, engine: engine(), records: records,
			dispatchProject: project, log: quietLogger(), now: time.Now}
		queue, err := newTaskIssueQueue(work, client, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		work.taskIssues = queue
		done := make(chan error, 1)
		applyCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if !work.offerIssueWithVerification(applyCtx, hint, nil, func(err error) { done <- err }) {
			t.Fatalf("the issue worker refused pull finalization %d", hint.Event)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("apply stored pull finalization %d: %v", hint.Event, err)
			}
		case <-applyCtx.Done():
			t.Fatalf("apply stored pull finalization %d: %v", hint.Event, applyCtx.Err())
		}
	}
	applyFinalized(finalized(44, thirdMerge))
	await("protected-merge-without-result")
	if err := pool.QueryRow(ctx, `select exists(select from outbox where issue = $1 and kind = $2)`,
		issue, record.OutboxKindOutstandingDeliveryCheckRead).Scan(&waiting); err != nil || waiting {
		t.Fatalf("verification reads still waiting after a merge with no covering result = %v, %v", waiting, err)
	}
	applyResult(recordResult(first, "pass", fourthMerge))
	await("joint-build-with-newer-merge-hidden", reason(44, thirdMerge, second))
	later := finalized(45, fourthMerge)
	applyFinalized(later)
	firstRead := runner()
	due, err := firstRead.listDue(ctx, issue, []record.OutboxKind{record.OutboxKindOutstandingDeliveryCheckRead}, firstRead.now())
	if err != nil || len(due) != 1 {
		t.Fatalf("before the first read of the finalized delivery, got %v, %v, want one outbox row", due, err)
	}
	finalizedReads := func() (leased, waiting int, newest int64) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select count(*) filter (where lease_until is not null),
			count(*) filter (where lease_until is null), coalesce(max(id), 0)
			from outbox where issue = $1 and kind = $2 and payload->>'onlyWithResult' = 'true'`,
			issue, record.OutboxKindOutstandingDeliveryCheckRead).Scan(&leased, &waiting, &newest); err != nil {
			t.Fatal(err)
		}
		return
	}
	var successor int64
	firstRead.dispatch = dispatch.New(board.base, api.DaemonAPIVersion(), roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.Path != "/api/v2/issues/"+issue+"/close" || req.URL.Query().Get("verification") != "all" {
			t.Fatalf("first finalized read requested %s %s", req.Method, req.URL)
		}
		applyFinalized(finalized(45, fourthMerge))
		leased, waiting, newest := finalizedReads()
		if leased != 1 || waiting != 1 || newest <= due[0].ID {
			t.Fatalf("while the first read is running, found %d leased and %d waiting rows, with newest ID %d after %d", leased, waiting, newest, due[0].ID)
		}
		successor = newest
		t.Logf("first finalized read leased, successor %d waiting", successor)
		return nil, errors.New("the first finalized delivery read lost its connection")
	}))
	if err := firstRead.runRow(ctx, due[0]); err != nil {
		t.Fatal(err)
	}
	if leased, waiting, newest := finalizedReads(); successor == 0 || leased != 0 || waiting != 1 || newest != successor {
		t.Errorf("after the first finalized read failed, found %d leased and %d waiting rows, newest ID %d, want only waiting successor %d",
			leased, waiting, newest, successor)
	} else {
		t.Logf("after the first finalized read failed, only successor %d remained", successor)
	}
	await("newer-merge-now-visible", reason(45, fourthMerge, second))
	outboxClockAdvance += 2 * time.Minute
	apply(intake.DaemonBooted{Boot: 5}, "boot-after-newer-merge")
	applyFinalized(later)
	await("replayed-newer-merge")
	applyResult(recordResult(first, "pass", fourthMerge))
	await("later-result-with-the-same-list")
	recordResult(second, "fail", fourthMerge)
	pendingFinalizations := func(pull int) int {
		t.Helper()
		var count int
		if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = $2
			and payload->>'pullRequest' = $3::text and payload->>'onlyWithResult' = 'true'`,
			issue, record.OutboxKindOutstandingDeliveryCheckRead, fmt.Sprint(pull)).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	withdrawFinalized := func(label string, pull int, merge string, otherDeliveries bool) {
		t.Helper()
		hint := finalized(pull, merge)
		applyFinalized(hint)
		applyFinalized(hint)
		if count := pendingFinalizations(pull); count != 1 {
			t.Errorf("%s: replayed event left %d pending reads, want 1", label, count)
		} else {
			t.Logf("%s: replayed event left one pending read", label)
		}
		if otherDeliveries {
			applyFinalized(finalized(pull, merge))
			if count := pendingFinalizations(pull); count != 1 {
				t.Errorf("%s: another event for the same merge left %d pending reads, want 1", label, count)
			} else {
				t.Logf("%s: another event for the same merge left one pending read", label)
			}
		}
		conn, err := pgx.Connect(ctx, board.database)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(ctx)
		tag, err := conn.Exec(ctx, `update pull_request_heads set issue_key = null where issue_key = $1 and number = $2`, issue, pull)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("withdraw %s#%d's attribution: %v, %v", repo, pull, tag, err)
		}
		state, err := client.ReadVerificationCloseState(ctx, issue, "")
		if err != nil || state.State != "open" || (state.Verification != nil) != otherDeliveries {
			t.Fatalf("%s: expected open issue with other deliveries = %t, got %+v, %v", label, otherDeliveries, state, err)
		}
		if state.Verification != nil && (len(state.Verification.Deliveries) == 0 || slices.ContainsFunc(state.Verification.Deliveries,
			func(delivery dispatch.CloseVerificationDelivery) bool { return delivery.PullRequest == pull })) {
			t.Fatalf("%s: expected only other deliveries, got %+v", label, state.Verification.Deliveries)
		}
		await(label)
		if count := pendingFinalizations(pull); count != 0 {
			t.Errorf("%s: %d reads still waiting after Dispatch withdrew attribution, want 0", label, count)
		} else {
			t.Logf("%s: zero reads waiting after Dispatch withdrew attribution", label)
		}
	}
	withdrawFinalized("attribution-withdrawn-with-other-deliveries", 45, fourthMerge, true)
	setMergeVisible(false, 42, 43)
	withdrawFinalized("attribution-withdrawn-with-no-other-deliveries", 44, thirdMerge, false)
	if state, err := client.ReadCloseState(ctx, issue); err != nil || state.State != "open" || state.Request != nil {
		t.Fatalf("the architect's notices must arrive before a close request: %+v, %v", state, err)
	}
}

func TestTheDaemonsCloseRequestIsAskedAgainOnScratchDispatchAfterAnEventOvertakesItsRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		shown string
		close func(t *testing.T, pool *store.Pool, records record.Store, engine *workflow.Engine, issue, baseURL string)
	}{
		{name: "an architect's close_root", shown: "in_progress", close: architectClosesTheRoot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			baseURL, token := startScratchDispatch(t)
			issue := createScratchDispatchIssue(t, baseURL)
			setDispatchStatus(t, baseURL, issue, "in_progress")
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
			tc.close(t, pool, records, engine, issue, baseURL)

			direct := dispatch.New(baseURL, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil))
			client := &interleaving{Client: direct, act: func() {
				dispatchCall(t, baseURL, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{"body": "any news?"}, nil)
			}}
			closes := scratchCloses(t, baseURL)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, issue, supervise.StateWorking, "ses_architect")
			runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: client, requestClose: closes.request, closeState: direct.ReadCloseState, supervisor: sup,
				handlers: []intake.Handler{engine}, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the close request: %v", err)
			}

			if !client.done {
				t.Fatal("the comment was never made, so nothing overtook the row's read")
			}
			if want := []string{dispatch.CloseRevisionStale, "CLOSE_DELIVERY_MISSING"}; !slices.Equal(closes.answers, want) {
				t.Fatalf("Dispatch answered the close requests %q, want %q: the stale revision asked again at the new one, then Dispatch's own basis judged", closes.answers, want)
			}
			if got := dispatchStatusOf(t, baseURL, token, issue); got != tc.shown {
				t.Fatalf("Dispatch shows %s at %q, want %s: the daemon writes no status, and Dispatch refused the close", issue, got, tc.shown)
			}
			if rows := statusRowsOf(t, pool, issue); rows != 0 {
				t.Fatalf("status rows after the refused close = %d, want the close finished", rows)
			}
			var told int
			if err := pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = $2 and payload->>'kind' = 'close-refused'`,
				issue, string(record.OutboxKindNotice)).Scan(&told); err != nil || told != 1 {
				t.Fatalf("close-refused notices queued after the refused close = %d, %v; want the architect's one", told, err)
			}
		})
	}
}

// A close the architect's close_root queued in generation 1 is stale once a person has reopened the
// issue into generation 2: the retry asks Dispatch nothing, the person's in_progress stands, and no
// status row is left. A close the current generation asks still reaches Dispatch, and the daemon
// takes Dispatch's close of it from the issue's event.
func TestAReopenedIssueKeepsTheStatusThePersonGaveItAndTheCloseAsksNothing(t *testing.T) {
	t.Parallel()
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	baseURL, token := board.base, board.token
	issue := createScratchDispatchIssue(t, baseURL)
	setDispatchStatus(t, baseURL, issue, "in_progress")
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	architectClosesTheRoot(t, pool, records, engine, issue, baseURL)

	reopenTheIssue(t, pool, records, issue)
	setDispatchStatus(t, baseURL, issue, "in_progress")

	client := dispatch.New(baseURL, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil))
	closes := scratchCloses(t, baseURL)
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: client,
		requestClose: closes.request, closeState: client.ReadCloseState, handlers: []intake.Handler{engine}, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the close of the reopened issue: %v", err)
	}

	if len(closes.answers) != 0 {
		t.Fatalf("the close of the run before the reopen asked Dispatch %d times (%q), want none", len(closes.answers), closes.answers)
	}
	if got := dispatchStatusOf(t, baseURL, token, issue); got != "in_progress" {
		t.Fatalf("Dispatch shows %s at %q, want the in_progress the reopen left", issue, got)
	}
	if rows := statusRowsOf(t, pool, issue); rows != 0 {
		t.Fatalf("status rows after the reopen = %d, want the stale close finished having asked nothing", rows)
	}

	recordScratchProtectedMerges(t, board.database, scratchProtectedMerge{issue: issue})
	applied := recordOf(t, pool, records, issue).LastDispatchSeq
	architectClosesTheCurrentRoot(t, pool, engine, issue)
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the close of the current generation: %v", err)
	}
	if want := []string{closedOutcome}; !slices.Equal(closes.answers, want) {
		t.Fatalf("Dispatch answered the current generation's close %q, want %q", closes.answers, want)
	}
	if got := dispatchStatusOf(t, baseURL, token, issue); got != record.DoneStatus {
		t.Fatalf("Dispatch shows %s at %q after the current close, want done", issue, got)
	}
	for _, event := range loggedEventsAfter(t, client, issue, applied) {
		if event.fact == nil {
			continue
		}
		id := fmt.Sprintf("%s-%d", issue, event.seq)
		if result, err := intake.ApplyFact(context.Background(), pool, "dispatch", id, event.fact, engine); err != nil || result.Refusal != nil {
			t.Fatalf("apply %s (%T): refusal %v, error %v", id, event.fact, result.Refusal, err)
		}
	}
	if closed := recordOf(t, pool, records, issue); closed.Status != record.DoneStatus || closed.Generation != 2 {
		t.Fatalf("after Dispatch's close event %s stands at status %s in generation %d, want done in generation 2", issue, closed.Status, closed.Generation)
	}
}

// A close whose first attempt failed is retried later; once a person has reopened the issue in
// between, the retry finds the close stale and asks Dispatch nothing over the reopen.
func TestACloseWhoseAttemptFailedAsksNothingOverAReopen(t *testing.T) {
	t.Parallel()
	baseURL, token := startScratchDispatch(t)
	issue := createScratchDispatchIssue(t, baseURL)
	setDispatchStatus(t, baseURL, issue, "in_progress")
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	architectClosesTheRoot(t, pool, records, engine, issue, baseURL)

	client := dispatch.New(baseURL, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil))
	failing := &closeAsks{ask: func(context.Context, string, dispatch.CloseRequest) (dispatch.CloseRecord, error) {
		return dispatch.CloseRecord{}, &dispatch.Error{Status: http.StatusBadGateway, Code: "BAD_GATEWAY"}
	}}
	first := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: client, requestClose: failing.request, closeState: client.ReadCloseState,
		handlers: []intake.Handler{engine}, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := first.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the first attempt: %v", err)
	}
	if len(failing.answers) != 1 {
		t.Fatalf("the first attempt asked Dispatch's close %d times, want once", len(failing.answers))
	}
	if rows := statusRowsOf(t, pool, issue); rows != 1 {
		t.Fatalf("status rows after the failed attempt = %d, want the close still waiting for a fresh attempt", rows)
	}
	if got := dispatchStatusOf(t, baseURL, token, issue); got != "in_progress" {
		t.Fatalf("Dispatch shows %s at %q after the failed attempt, want in_progress: nothing was closed", issue, got)
	}

	reopenTheIssue(t, pool, records, issue)
	setDispatchStatus(t, baseURL, issue, "in_progress")
	if _, err := pool.Exec(context.Background(), "update outbox set next_at = now() where issue = $1", issue); err != nil {
		t.Fatalf("let the row's backoff go: %v", err)
	}

	closes := scratchCloses(t, baseURL)
	restarted := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: client, requestClose: closes.request, closeState: client.ReadCloseState,
		handlers: []intake.Handler{engine}, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := restarted.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the close after the restart: %v", err)
	}

	if len(closes.answers) != 0 {
		t.Fatalf("the fresh attempt of the close asked Dispatch %d times (%q) over the reopen, want none", len(closes.answers), closes.answers)
	}
	if got := dispatchStatusOf(t, baseURL, token, issue); got != "in_progress" {
		t.Fatalf("Dispatch shows %s at %q, want the in_progress the reopen left", issue, got)
	}
	if rows := statusRowsOf(t, pool, issue); rows != 0 {
		t.Fatalf("status rows after the fresh attempt = %d, want the close finished having asked nothing", rows)
	}
}

// architectClosesTheCurrentRoot applies the architect's close_root to the issue as it stands, so
// the close request it queues carries the issue's current generation.
func architectClosesTheCurrentRoot(t *testing.T, pool *store.Pool, engine *workflow.Engine, issue string) {
	t.Helper()
	result, err := intake.ApplyFact(context.Background(), pool, "api", "close-current",
		intake.CloseRoot{Issue: issue, Reason: "the reopened work is done"}, engine)
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply the architect's close of the current generation = %+v, %v", result.Refusal, err)
	}
}

type scratchProtectedMerge struct {
	issue   string
	taskKey string
	commit  string
}

// recordScratchProtectedMerges records attributed delivery and the owning task for native pulls.
func recordScratchProtectedMerges(t *testing.T, database string, merges ...scratchProtectedMerge) {
	t.Helper()
	recordScratchProtectedMergesIn(t, database, "acme/widgets", 1, merges...)
}

func recordScratchProtectedMergesIn(t *testing.T, database, repository string, repositoryID int, merges ...scratchProtectedMerge) {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, database)
	if err != nil {
		t.Fatalf("open scratch Dispatch's database: %v", err)
	}
	defer conn.Close(ctx)
	const firstPullID = 1000
	branchHead := fmt.Sprintf("%040x", firstPullID+len(merges)-1)
	if len(merges) > 0 && merges[len(merges)-1].commit != "" {
		branchHead = merges[len(merges)-1].commit
	}
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
			values ($1, 'main', $2, '{}', now())`, repository, branchHead); err != nil {
			return fmt.Errorf("record the default branch of %s: %w", repository, err)
		}
		for i, work := range merges {
			number, pullID := 42+i, firstPullID+i
			head, merge := fmt.Sprintf("%040x", number), fmt.Sprintf("%040x", pullID)
			if work.commit != "" {
				merge = work.commit
			}
			branch := claim.IssueBranch(work.issue)
			if _, err := tx.Exec(ctx, `insert into pull_request_heads
				(repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at, merge_commit_sha, merged_at,
				attribution_complete, verified_head_repository, verified_repository_head_sha, verified_repository_event_at,
				pull_repository_id, pull_request_id)
				values ($1, $2, $3, $4, 'main', 'merged', $5, now(), now(), $6, now(), true,
				        $1, $3, now(), $7, $8)`,
				repository, number, head, branch, work.issue, merge, repositoryID, pullID); err != nil {
				return fmt.Errorf("record the merge of %s: %w", work.issue, err)
			}
			if work.taskKey == "" {
				continue
			}
			if _, err := tx.Exec(ctx, `insert into workflow_task_pull_requests
				(repo, number, issue_key, task_key, original_branch, original_repository_id, original_pull_request_id)
				values ($1, $2, $3, $4, $5, $6, $7)`,
				repository, number, work.issue, work.taskKey, branch, repositoryID, pullID); err != nil {
				return fmt.Errorf("bind the merge of %s to task %s: %w", work.issue, work.taskKey, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("record the protected merges on scratch Dispatch: %v", err)
	}
}

func reopenTheIssue(t *testing.T, pool *store.Pool, records record.Store, issue string) {
	t.Helper()
	reopened := recordOf(t, pool, records, issue)
	reopened.Generation, reopened.Phase, reopened.Status = reopened.Generation+1, phase.Implementing, "in_progress"
	reopened.LingerUntil = nil
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, records, reopened, phase.Implementing)
		return err
	}); err != nil {
		t.Fatalf("reopen the issue: %v", err)
	}
}

func finishRowsOf(t *testing.T, pool *store.Pool, issue string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), "delete from outbox where issue = $1", issue); err != nil {
		t.Fatalf("finish the rows of %s: %v", issue, err)
	}
}

func architectClosesTheRoot(t *testing.T, pool *store.Pool, records record.Store, engine *workflow.Engine, issue, _ string) {
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main",
			GitHubRepo: "acme/widgets", Tree: issue, Project: "LEGION", Title: issue, Phase: phase.Admitted, Generation: 1,
			Status: "in_progress", DispatchStatus: "in_progress", HandedOver: true, Rank: "U"})

	}); err != nil {
		t.Fatalf("seed the admitted root: %v", err)
	}
	result, err := intake.ApplyFact(ctx, pool, "api", "close",
		intake.CloseRoot{Issue: issue, Reason: "the human decided no change is needed"}, engine)
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply the architect's close = %+v, %v", result.Refusal, err)
	}
	wantsOneCloseRow(t, pool, issue, "in_progress")
}

func wantsOneCloseRow(t *testing.T, pool *store.Pool, issue, observed string) {
	t.Helper()
	var kind, status, over string
	var generation int64
	if err := pool.QueryRow(context.Background(), `select payload->>'kind', payload->>'status', payload->>'observedStatus',
		coalesce((payload->>'closeGeneration')::bigint, 0) from outbox where kind = 'dispatch_status' and issue = $1`,
		issue).Scan(&kind, &status, &over, &generation); err != nil {
		t.Fatalf("read the close row of %s: %v", issue, err)
	}
	if kind != string(record.CloseStatusRow) || status != "done" || over != observed || generation != 1 {
		t.Errorf("the close row is kind %q writing %q over %q at generation %d, want a close row writing done over %s at generation 1",
			kind, status, over, generation, observed)
	}
	if rows := statusRowsOf(t, pool, issue); rows != 1 {
		t.Fatalf("status rows the close queued = %d, want one", rows)
	}
}
