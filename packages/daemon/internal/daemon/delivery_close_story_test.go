package daemon

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/roundtrip"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	doneStoryProject       = "LEGION"
	doneStoryRepo          = "acme/widgets"
	doneStoryRepoID        = 1
	doneStoryWebhookSecret = "done-story-webhook"
	doneStoryStream        = "ENVOY_NOTIFICATIONS"
)

type doneStoryArchitect struct {
	issue   string
	tree    string
	token   claim.Token
	session string
	epoch   uint64
	after   uint64
}

type doneStoryClose struct {
	issue   string
	request dispatch.CloseRequest
	answer  dispatch.CloseRecord
	code    string
}

type doneStoryCloses struct {
	mu     sync.Mutex
	ask    func(context.Context, string, dispatch.CloseRequest) (dispatch.CloseRecord, error)
	before func(issue string, request dispatch.CloseRequest)
	asked  []doneStoryClose
}

func (c *doneStoryCloses) request(ctx context.Context, issue string, request dispatch.CloseRequest) (dispatch.CloseRecord, error) {
	c.mu.Lock()
	before := c.before
	c.mu.Unlock()
	if before != nil {
		before(issue, request)
	}
	answer, err := c.ask(ctx, issue, request)
	code := answer.Outcome
	var refusal *dispatch.Error
	switch {
	case errors.As(err, &refusal):
		code = refusal.Code
	case err != nil:
		code = err.Error()
	}
	c.mu.Lock()
	c.asked = append(c.asked, doneStoryClose{issue: issue, request: request, answer: answer, code: code})
	c.mu.Unlock()
	return answer, err
}

func (c *doneStoryCloses) of(issue string) []doneStoryClose {
	c.mu.Lock()
	defer c.mu.Unlock()
	var asked []doneStoryClose
	for _, close := range c.asked {
		if close.issue == issue {
			asked = append(asked, close)
		}
	}
	return asked
}

func (c *doneStoryCloses) judged(issue string) []doneStoryClose {
	var judged []doneStoryClose
	for _, close := range c.of(issue) {
		if close.code != "CLOSE_REVISION_STALE" {
			judged = append(judged, close)
		}
	}
	return judged
}

func (c *doneStoryCloses) codesOf(issue string) []string {
	var codes []string
	for _, close := range c.of(issue) {
		if close.code != "CLOSE_REVISION_STALE" {
			codes = append(codes, close.code)
		}
	}
	return codes
}

func (d *doneStory) closeNow(issue, requestID string) (dispatch.CloseRequest, dispatch.CloseRecord, error) {
	d.t.Helper()
	for range 5 {
		request := dispatch.CloseRequest{RequestID: requestID, ExpectedRevision: d.closeState(issue).Revision}
		answer, err := d.closes.request(d.ctx, issue, request)
		var refusal *dispatch.Error
		if errors.As(err, &refusal) && refusal.Code == "CLOSE_REVISION_STALE" {
			d.logEventsAfter(issue, request.ExpectedRevision, "the close "+request.RequestID+" met a moved revision")
			requestID = uuid.NewString()
			continue
		}
		return request, answer, err
	}
	d.t.Fatalf("every close of %s met a revision that had already moved", issue)
	return dispatch.CloseRequest{}, dispatch.CloseRecord{}, nil
}

type doneStoryBlocker struct {
	Rule string   `json:"rule"`
	Keys []string `json:"keys"`
}

type doneStoryCloseState struct {
	State    string `json:"state"`
	Revision int64  `json:"revision"`
	Request  *struct {
		RequestID string `json:"request_id"`
		Outcome   string `json:"outcome"`
		Code      string `json:"code"`
	} `json:"request"`
	Blockers []doneStoryBlocker `json:"blockers"`
}

func (s doneStoryCloseState) rules() []string {
	var rules []string
	for _, blocker := range s.Blockers {
		rules = append(rules, blocker.Rule)
	}
	return rules
}

func (s doneStoryCloseState) keysOf(rule string) []string {
	for _, blocker := range s.Blockers {
		if blocker.Rule == rule {
			return blocker.Keys
		}
	}
	return nil
}

type doneStory struct {
	t          *testing.T
	ctx        context.Context
	gh         *doneByChecksGitHub
	board      *scratchDispatch
	hooks      *idleRigListener
	bases      map[int]string
	client     *dispatch.HTTPClient
	raw        *dispatch.HTTPClient
	rawMu      sync.Mutex
	rawBody    []byte
	signed     *provenSessionsRun
	person     *personHandoverRig
	mail       *realServiceRig
	publisher  notify.Roles
	st         *store.Store
	pool       *store.Pool
	records    record.Store
	sup        *supervisor
	rt         *fake.Runtime
	closes     *doneStoryCloses
	clock      time.Duration
	boots      int64
	architects map[string]*doneStoryArchitect
}

func (d *doneStory) engine() *workflow.Engine {
	return workflow.New(d.records, workflow.Config{Project: doneStoryProject, Repositories: testRepositories, Linger: time.Hour},
		quietLogger(), workflowtest.Core)
}

func (d *doneStory) runner() *outbox {
	return &outbox{pool: d.pool, records: d.records, project: "legion", dispatchProject: doneStoryProject, supervisor: d.sup,
		notices: d.publisher, dispatch: d.client, closeState: d.client.ReadCloseState, requestClose: d.closes.request, log: quietLogger(),
		now:           func() time.Time { return time.Now().Add(d.clock) },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
}

func (d *doneStory) exec(what, query string, args ...any) {
	d.t.Helper()
	conn, err := pgx.Connect(d.ctx, d.board.database)
	if err != nil {
		d.t.Fatalf("connect to scratch Dispatch's database to %s: %v", what, err)
	}
	defer conn.Close(d.ctx)
	if _, err := conn.Exec(d.ctx, query, args...); err != nil {
		d.t.Fatalf("%s: %v", what, err)
	}
}

func (d *doneStory) count(query string, args ...any) int {
	d.t.Helper()
	conn, err := pgx.Connect(d.ctx, d.board.database)
	if err != nil {
		d.t.Fatal(err)
	}
	defer conn.Close(d.ctx)
	var n int
	if err := conn.QueryRow(d.ctx, query, args...).Scan(&n); err != nil {
		d.t.Fatalf("count in scratch Dispatch's database: %v", err)
	}
	return n
}

type doneStoryFinalized struct {
	Seq     int64
	Payload struct {
		Number    int    `json:"number"`
		Head      string `json:"head"`
		Merge     string `json:"merge"`
		Protected bool   `json:"protected"`
	}
}

func (d *doneStory) hook(issue string, number int) doneStoryFinalized {
	d.t.Helper()
	pull, held := d.gh.pullRequest(number)
	if !held {
		d.t.Fatalf("the GitHub stand-in holds no pull request #%d to send", number)
	}
	base, based := d.bases[number]
	if !based {
		base = d.gh.head("main")
		d.bases[number] = base
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	repo := map[string]any{"id": doneStoryRepoID, "full_name": doneStoryRepo, "name": "widgets", "default_branch": "main",
		"owner": map[string]string{"login": "acme"}}
	object := map[string]any{"id": 1000 + number, "number": number, "title": "The work of " + issue, "body": "",
		"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", doneStoryRepo, number),
		"user":     map[string]string{"login": "fixture-worker", "type": "User"}, "state": "open", "merged": false,
		"created_at": now, "updated_at": now,
		"head": map[string]any{"ref": pull.branch, "sha": pull.head, "repo": repo},
		"base": map[string]any{"ref": "main", "sha": base, "repo": repo}}
	action, state := "opened", "open"
	if pull.merged {
		action, state = "closed", "merged"
		object["state"], object["merged"], object["merge_commit_sha"], object["merged_at"], object["closed_at"] = "closed", true, pull.merge, now, now
	}
	body, err := json.Marshal(map[string]any{"action": action, "number": number, "pull_request": object, "repository": repo,
		"installation": map[string]int{"id": 77}, "sender": map[string]string{"login": "fixture-worker"}})
	if err != nil {
		d.t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(doneStoryWebhookSecret))
	mac.Write(body)
	request, err := http.NewRequestWithContext(d.ctx, http.MethodPost, d.hooks.url+"/webhook/github", bytes.NewReader(body))
	if err != nil {
		d.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Event", "pull_request")
	request.Header.Set("X-GitHub-Delivery", "done-story-"+uuid.NewString())
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		d.t.Fatalf("send the signed %s webhook of %s#%d: %v", action, doneStoryRepo, number, err)
	}
	answer, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		d.t.Fatalf("the listener answered the signed %s webhook of %s#%d with %d %s, want 200", action, doneStoryRepo, number, response.StatusCode, answer)
	}
	what := fmt.Sprintf("Dispatch to credit the signed %s webhook of %s#%d at %s to %s", action, doneStoryRepo, number, pull.head, issue)
	testwait.WithinPolling(d.t, stepRecordsWait, testwait.Poll, what, func() bool {
		return d.count(`select count(*) from pull_request_heads where repo = $1 and number = $2 and head_sha = $3 and state = $4 and issue_key = $5
			and attribution_complete and checked_at is not null and lower(verified_head_repository) = lower(repo)
			and pull_repository_id = $6 and pull_request_id = $7 and coalesce(merge_commit_sha, '') = $8`,
			doneStoryRepo, number, pull.head, state, issue, doneStoryRepoID, 1000+number, pull.merge) == 1
	})
	if !pull.merged {
		return doneStoryFinalized{}
	}
	var finalized doneStoryFinalized
	testwait.WithinPolling(d.t, stepRecordsWait, testwait.Poll, fmt.Sprintf("Dispatch to record the protected finalization of %s#%d at %s", doneStoryRepo, number, pull.merge), func() bool {
		for _, event := range scratchEventsOf(d.t, d.board.base, issue) {
			if event.Type != "pull_request.finalized" || json.Unmarshal(event.Payload, &finalized.Payload) != nil ||
				finalized.Payload.Number != number || finalized.Payload.Merge != pull.merge {
				continue
			}
			finalized.Seq = event.Seq
			return true
		}
		return false
	})
	d.t.Logf("%s: Dispatch finalized %s#%d at %s from the signed webhook: %+v", issue, doneStoryRepo, number, pull.merge, finalized)
	return finalized
}

func (d *doneStory) attempt(issue, task string, number int, commit string) string {
	d.t.Helper()
	return d.attemptAs(issue, task, "implementer", number, commit, true)
}

func (d *doneStory) attemptAs(issue, task, role string, number int, commit string, reported bool) string {
	d.t.Helper()
	attempt, receipt, key := uuid.NewString(), uuid.NewString(), "default/"+task
	pull := fmt.Sprintf(`{"repository":%q,"number":%d}`, doneStoryRepo, number)
	steps := []struct {
		what, query string
		args        []any
	}{
		{"seed the slot of " + task, `insert into workflow_task_slots (issue_key, task_key, task_id) values ($1, $2, $3) on conflict do nothing`,
			[]any{issue, key, task}},
		{"seed the attempt of " + task, `insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
			values ($1, $2, $3, $4, gen_random_uuid(), $5, 'plan', 1, jsonb_build_object('id', $4::text, 'role', $6::text))`,
			[]any{issue, attempt, key, task, doneStoryProject, role}},
		{"seed the launch of " + task, `insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
			values ($1, $2, 1, $2::uuid::text, 'task', 0, 1, 'session-' || $2::uuid::text, gen_random_uuid())`, []any{issue, attempt}},
		{"seed the report of " + task, `insert into workflow_run_reports
			(id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, result_pull_request, pull_repository_id, pull_request_id)
			values ($3, $1, $2, 1, 'The work.', 'pass', $4, '{}', $5::jsonb, $6, $7)`,
			[]any{issue, attempt, receipt, commit, pull, doneStoryRepoID, 1000 + number}},
		{"select the attempt of " + task, `update workflow_task_slots set attempt = $3 where issue_key = $1 and task_key = $2`, []any{issue, key, attempt}},
	}
	for _, step := range steps {
		if !reported && strings.HasPrefix(step.what, "seed the report") {
			continue
		}
		d.exec(step.what, step.query, step.args...)
	}
	return attempt
}

func (d *doneStory) launchOf(issue, attempt string) string {
	d.t.Helper()
	conn, err := pgx.Connect(d.ctx, d.board.database)
	if err != nil {
		d.t.Fatal(err)
	}
	defer conn.Close(d.ctx)
	var launch string
	if err := conn.QueryRow(d.ctx, `select string_agg(launch || ' ' || session || ' ' || binding_id::text, '; ' order by launch)
		from workflow_run_launches where issue_key = $1 and run_id = $2`, issue, attempt).Scan(&launch); err != nil {
		d.t.Fatalf("read the launches of attempt %s of %s: %v", attempt, issue, err)
	}
	return launch
}

func (d *doneStory) launches(issue string) int {
	d.t.Helper()
	return d.count(`select count(*) from workflow_run_launches where issue_key = $1`, issue)
}

func (d *doneStory) closedEvents(issue string) int {
	d.t.Helper()
	return d.count(`select count(*) from events where issue_key = $1 and type = 'issue.closed'`, issue)
}

func (d *doneStory) reopenedEvents(issue string) int {
	d.t.Helper()
	return d.count(`select count(*) from events where issue_key = $1 and type = 'issue.reopened'`, issue)
}

func (d *doneStory) lastSeq(issue string) int {
	d.t.Helper()
	return d.count(`select last_seq from issues where key = $1`, issue)
}

func (d *doneStory) messageTargets(issue, result string) []string {
	d.t.Helper()
	conn, err := pgx.Connect(d.ctx, d.board.database)
	if err != nil {
		d.t.Fatal(err)
	}
	defer conn.Close(d.ctx)
	rows, err := conn.Query(d.ctx, `select i.target from delivery_intents i join comments c on c.id = i.post_id
		where c.issue_key = $1 and i.post_kind = 'comment' and strpos(c.body, $2) > 0 order by i.target`, issue, result)
	if err != nil {
		d.t.Fatalf("read Dispatch's messages of %s naming %s: %v", issue, result, err)
	}
	targets, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		d.t.Fatal(err)
	}
	return targets
}

func (d *doneStory) closeState(issue string) doneStoryCloseState {
	d.t.Helper()
	d.rawMu.Lock()
	d.rawBody = nil
	d.rawMu.Unlock()
	if _, err := d.raw.ReadCloseState(d.ctx, issue); err != nil {
		d.t.Fatalf("read the close state of %s: %v", issue, err)
	}
	d.rawMu.Lock()
	body := d.rawBody
	d.rawMu.Unlock()
	var state doneStoryCloseState
	if err := json.Unmarshal(body, &state); err != nil {
		d.t.Fatalf("decode the close state of %s from %s: %v", issue, body, err)
	}
	return state
}

func (d *doneStory) snapshot(issue string) dispatch.WorkflowSnapshot {
	d.t.Helper()
	snapshot, err := d.client.WorkflowSnapshot(d.ctx, issue)
	if err != nil {
		d.t.Fatalf("read the workflow of %s: %v", issue, err)
	}
	return snapshot
}

func doneStoryPlanOf(snapshot dispatch.WorkflowSnapshot) string {
	if snapshot.Plan == nil {
		return "no plan"
	}
	var tasks []string
	for _, task := range snapshot.Plan.Tasks {
		tasks = append(tasks, task.ID+":"+task.Role)
	}
	return snapshot.Plan.ID + " [" + strings.Join(tasks, " ") + "]"
}

func doneStoryAttempt(snapshot dispatch.WorkflowSnapshot, id string) *dispatch.WorkflowAttempt {
	for i := range snapshot.Attempts {
		if snapshot.Attempts[i].ID == id {
			return &snapshot.Attempts[i]
		}
	}
	return nil
}

func doneStorySlot(snapshot dispatch.WorkflowSnapshot, id string) *dispatch.WorkflowTaskSlot {
	for i := range snapshot.Tasks {
		if snapshot.Tasks[i].ID == id {
			return &snapshot.Tasks[i]
		}
	}
	return nil
}

func (d *doneStory) verification(issue, markdown string) string {
	d.t.Helper()
	document := d.person.uploadDocument(issue, "verification.md", markdown)
	d.person.approve(document)
	return document
}

func doneStoryCheck(id, when string) string {
	return fmt.Sprintf(":::check{#%s when=%q}\nConfirm %s on the build.\n:::\n\n", id, when, id)
}

func (d *doneStory) result(a *doneStoryArchitect, check, verdict, commit string) (string, intake.IssueHint) {
	d.t.Helper()
	before, err := d.client.ReadCloseState(d.ctx, a.issue)
	if err != nil {
		d.t.Fatal(err)
	}
	status, answer := d.signed.provenAs(a.session, http.MethodPost, "/api/v2/issues/"+a.issue+"/results",
		map[string]any{"check": check, "verdict": verdict, "commit": commit, "observed": "The approved procedure ran on the named build.",
			"negative_control": "Take the change out of the build and confirm the check no longer passes."})
	var recorded struct {
		Result struct{ ID, Role string }
	}
	if status != http.StatusCreated || json.Unmarshal(answer, &recorded) != nil || recorded.Result.ID == "" || recorded.Result.Role != string(claim.RoleArchitect) {
		d.t.Fatalf("the architect %s of %s recorded a %s of %s at %s through the signed route: %d %s, want 201 as the architect",
			a.session, a.issue, verdict, check, commit, status, answer)
	}
	events, err := d.client.EventsAfter(d.ctx, a.issue, before.Revision)
	if err != nil {
		d.t.Fatal(err)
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
		if event.Actor.ID != a.session || !event.Actor.Proven {
			d.t.Fatalf("Dispatch stored result %s with actor %+v, want the proved architect %s", payload.Result, event.Actor, a.session)
		}
		d.t.Logf("%s: the architect recorded %s of %s at %s as result %s (event %d, revision %d)", a.issue, verdict, check, commit, payload.Result, event.ID, event.Seq)
		return recorded.Result.ID, intake.IssueHint{Issue: a.issue, Event: event.ID, Revision: event.Seq, Kind: event.Type}
	}
	d.t.Fatalf("Dispatch recorded result %s of %s without its event", recorded.Result.ID, a.issue)
	return "", intake.IssueHint{}
}

func (d *doneStory) applyResult(hint intake.IssueHint) {
	d.t.Helper()
	fact, err := intake.ReadTaskIssueFact(d.ctx, d.client.IssueEvent, hint)
	if err != nil {
		d.t.Fatalf("decode the stored result event %d of %s: %v", hint.Event, hint.Issue, err)
	}
	if result, err := intake.ApplyFact(d.ctx, d.pool, "direct-verification-result", intake.DispatchEventID(hint.Event), fact, d.engine()); err != nil || result.Refusal != nil {
		d.t.Fatalf("the daemon applied the stored result event %d of %s: %+v, %v", hint.Event, hint.Issue, result, err)
	}
}

func (d *doneStory) boot() {
	d.t.Helper()
	d.boots++
	if result, err := intake.ApplyFact(d.ctx, d.pool, "dispatch", fmt.Sprintf("done-story-boot-%d", d.boots), intake.DaemonBooted{Boot: d.boots}, d.engine()); err != nil || result.Refusal != nil {
		d.t.Fatalf("the daemon applied its boot %d: %+v, %v", d.boots, result, err)
	}
}

func (d *doneStory) receive(a *doneStoryArchitect, label string) []record.Notice {
	d.t.Helper()
	d.clock += 2 * time.Minute
	for range 2 {
		if err := d.runner().RunOnce(d.ctx); err != nil {
			d.t.Fatalf("the daemon's outbox ran after %s: %v", label, err)
		}
	}
	barrier := "after " + label
	if sent, err := d.publisher.Publish(d.ctx, notify.RoleTopicPrefix+string(a.token), barrier, nil, "done-story-"+a.issue+"-"+label); err != nil ||
		sent.Holder != a.session || sent.Epoch != a.epoch {
		d.t.Fatalf("send the barrier to %s after %s: %+v, %v", a.session, label, sent, err)
	}
	request, err := native.EncodeRoleCatchupRequest(native.RoleCatchupRequest{
		HeldRole: native.HeldRole{Role: string(a.token), Project: doneStoryProject, HolderEpoch: a.epoch}, After: a.after})
	if err != nil {
		d.t.Fatal(err)
	}
	page, err := native.DecodeRoleCatchupAnswer(d.mail.calls(d.t, a.session, native.RoleCallVerbCatchup, request))
	if err != nil || page.Result != native.RoleCatchupResultPage || page.More || page.GapAt != 0 || len(page.Copies) == 0 {
		d.t.Fatalf("read the mailbox of %s after %s: %+v, %v", a.session, label, page, err)
	}
	var notices []record.Notice
	for i, copy := range page.Copies {
		var envelope idleRigEnvelope
		if err := json.Unmarshal([]byte(copy.Body), &envelope); err != nil {
			d.t.Fatalf("decode a message to %s: %v", a.session, err)
		}
		if envelope.PayloadSummary == barrier {
			if i != len(page.Copies)-1 {
				d.t.Fatalf("%s received messages after the barrier of %s: %+v", a.session, label, page.Copies[i+1:])
			}
			a.after = page.Next
			d.t.Logf("%s (architect of %s) received %d messages by %s", a.session, a.issue, len(notices), label)
			return notices
		}
		var notice record.Notice
		if err := json.Unmarshal([]byte(envelope.Payload), &notice); err != nil {
			d.t.Fatalf("%s received %s after %s, want a notice: %v", a.session, envelope.Payload, label, err)
		}
		d.t.Logf("%s (architect of %s) received after %s: %s %s %q", a.session, a.issue, label, notice.Kind, notice.Role, notice.Reason)
		notices = append(notices, notice)
	}
	d.t.Fatalf("%s did not receive the barrier after %s: %+v", a.session, label, page)
	return nil
}

func doneStoryReasons(notices []record.Notice, kind record.NoticeKind) []string {
	var reasons []string
	for _, notice := range notices {
		if notice.Kind == kind {
			reasons = append(reasons, notice.Reason)
		}
	}
	return reasons
}

func doneStoryList(pull int, merge, check string) string {
	return fmt.Sprintf("%s#%d at %s still needs a passing result for %s.", doneStoryRepo, pull, merge, check)
}

func (d *doneStory) outboxKinds(issue string) []string {
	d.t.Helper()
	rows, err := d.pool.Query(d.ctx, `select kind || ' ' || coalesce(payload->>'kind', '') || ' ' || coalesce(payload->>'role', '')
		from outbox_written where issue = $1 and `+notStateRows+` order by id`, issue)
	if err != nil {
		d.t.Fatalf("read the outbox rows the daemon wrote for %s: %v", issue, err)
	}
	kinds, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		d.t.Fatal(err)
	}
	return kinds
}

func (d *doneStory) logEventsAfter(issue string, revision int64, label string) {
	d.t.Helper()
	events, err := d.client.EventsAfter(d.ctx, issue, revision)
	if err != nil {
		d.t.Logf("%s: read the events of %s after revision %d: %v", label, issue, revision, err)
		return
	}
	for _, raw := range events {
		d.t.Logf("%s: event of %s after revision %d: %.600s", label, issue, revision, raw)
	}
}

func (d *doneStory) checksField(a *doneStoryArchitect, names func(map[string]any) bool, field string) string {
	d.t.Helper()
	status, answer := d.signed.provenAs(a.session, http.MethodGet, "/api/v2/issues/"+a.issue+"/checks", nil)
	if status != http.StatusOK {
		d.t.Fatalf("the architect of %s read its checks: %d %s", a.issue, status, answer)
	}
	var found string
	var walk func(any)
	walk = func(node any) {
		switch value := node.(type) {
		case map[string]any:
			if stands, ok := value[field].(map[string]any); ok && names(value) && found == "" {
				found, _ = stands["answer"].(string)
			}
			for _, child := range value {
				walk(child)
			}
		case []any:
			for _, child := range value {
				walk(child)
			}
		}
	}
	var decoded any
	if err := json.Unmarshal(answer, &decoded); err != nil {
		d.t.Fatalf("decode the checks of %s: %v", a.issue, err)
	}
	walk(decoded)
	if found == "" {
		d.t.Logf("the checks of %s as read by its architect hold no %s: %s", a.issue, field, answer)
	}
	return found
}

func (d *doneStory) passStands(a *doneStoryArchitect, check string) string {
	d.t.Helper()
	return d.checksField(a, func(value map[string]any) bool {
		for _, field := range []string{"id", "block_id", "check", "check_block_id"} {
			if value[field] == check {
				return true
			}
		}
		return false
	}, "pass_stands")
}

func (d *doneStory) commitStands(a *doneStoryArchitect, result string) string {
	d.t.Helper()
	return d.checksField(a, func(value map[string]any) bool { return value["id"] == result || value["result_id"] == result }, "commit_stands")
}

func (d *doneStory) claim(a *doneStoryArchitect) {
	d.t.Helper()
	if _, _, err := createPinnedForTest(d.t, d.sup, context.Background(), supervise.Claim{
		Token: a.token, Project: "legion", Tree: a.tree, Issue: a.issue, Role: claim.RoleArchitect, State: supervise.StateWorking, Session: a.session,
	}); err != nil {
		d.t.Fatalf("create the architect claim of %s: %v", a.issue, err)
	}
	if err := d.client.PutRoleHolders(d.ctx, a.issue, []dispatch.RoleHolder{{Role: string(claim.RoleArchitect), Session: a.session, Claim: string(a.token)}}); err != nil {
		d.t.Fatalf("publish the architect of %s: %v", a.issue, err)
	}
}

func (d *doneStory) daemonIssue(key, tree string, parent *string, at phase.Phase, status string) {
	d.t.Helper()
	putOutboxIssue(d.t, d.pool, d.records, record.Issue{
		Key: key, Project: doneStoryProject, Tree: tree, Title: key, Repo: doneStoryRepo, GitHubRepo: doneStoryRepo, DefaultBranch: "main",
		Generation: 1, Status: status, DispatchStatus: "in_progress", Phase: at, Rank: "U", Parent: parent,
	})
}

func (d *doneStory) architectCloses(a *doneStoryArchitect, label string) {
	d.t.Helper()
	enqueueOutbox(d.t, d.pool, d.records, mustOutboxRow(d.t, a.issue, record.CloseRequest("in_progress", "The architect of "+a.issue+" asks to close: "+label, 1), time.Now().Add(d.clock)))
	if err := d.runner().RunOnce(d.ctx); err != nil {
		d.t.Fatalf("the daemon ran the close request of the architect of %s: %v", a.issue, err)
	}
}

func (d *doneStory) spawns() int {
	return len(d.rt.CallsOf("Spawn")) + len(d.rt.CallsOf("Resume"))
}

func (d *doneStory) daemonDefects(issue string) []record.Defect {
	d.t.Helper()
	var defects []record.Defect
	if err := store.Transact(d.ctx, d.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		defects, err = d.records.Defects(ctx, tx, issue)
		return err
	}); err != nil {
		d.t.Fatal(err)
	}
	return defects
}

// TestDeliveredWorkClosesOnItsChecksWhileTheArchitectIsToldWhatIsMissing follows several issues of one
// board through delivery and close on scratch Dispatch, real Envoy mailboxes, the GitHub stand-in,
// signed pull request webhooks through the Envoy listener and the daemon's own outbox and engine. The
// first issue is read and refused while its after-merge check lacks a pass, is told of a failure of
// that check, opens and merges its next change, closes only on a build that holds the second merge and
// keeps a failure recorded after the close for its next start. Copies with two after-merge checks show
// the outstanding list from a signed pass and from a retained production run, once and with no close
// request. A separate issue is refused after its pass is withdrawn and hears each cause once. The
// remaining issues close without an after-merge check, keep their review while a result is pending,
// close on a confirmed inclusion and, as a child, hear their own refusal.
func TestDeliveredWorkClosesOnItsChecksWhileTheArchitectIsToldWhatIsMissing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	started := time.Now()
	d := &doneStory{t: t, ctx: ctx, architects: map[string]*doneStoryArchitect{}, bases: map[int]string{}}
	d.gh = newDoneByChecksGitHub(t)
	bus := workflowNATS(t)
	d.board = startScratchDispatchOn(t, scratchDispatchOptions{natsURL: bus, github: d.gh.url})
	d.hooks = startIdleRigListener(t, bus, "done-story", "ENVOY_WEBHOOKS=github",
		"ENVOY_GITHUB_WEBHOOK_SECRET="+doneStoryWebhookSecret, "ENVOY_REVIEWER_APP_ID=1")
	first := createScratchDispatchIssue(t, d.board.base, "legion")
	dispatchCall(t, d.board.base, http.MethodPatch, "/api/v2/projects/"+doneStoryProject, map[string]any{"default_repository": doneStoryRepo}, nil)
	d.exec("record GitHub's id of the repository", `insert into project_repository_ids (project, repo, repository_id)
		values ($1, $2, $3) on conflict (project, repo) do update set repository_id = excluded.repository_id`, doneStoryProject, doneStoryRepo, doneStoryRepoID)
	notifications, err := testnats.Connect(t, bus).JetStream()
	if err != nil {
		t.Fatal(err)
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch's pull request intake to bind", func() bool {
		info, err := notifications.ConsumerInfo(doneStoryStream, consumernames.DispatchDeliveryDurable)
		return err == nil && info.PushBound
	})
	copyIssue := createBlockersIssue(t, d.board.base, doneStoryProject, "Two after-merge checks", "", nil)
	refused := createBlockersIssue(t, d.board.base, doneStoryProject, "A withdrawn pass", "", nil)
	second := createBlockersIssue(t, d.board.base, doneStoryProject, "No after-merge check", "", nil)
	third := createBlockersIssue(t, d.board.base, doneStoryProject, "A pending result", "", nil)
	fourth := createBlockersIssue(t, d.board.base, doneStoryProject, "A confirmed inclusion", "", nil)
	parent := createBlockersIssue(t, d.board.base, doneStoryProject, "The parent of a child", "", nil)
	fifth := createBlockersIssue(t, d.board.base, doneStoryProject, "A child issue under the parent", parent, nil)
	keys := []string{first, copyIssue, refused, second, third, fourth, parent, fifth}
	for _, key := range keys {
		setDispatchStatus(t, d.board.base, key, "in_progress")
	}
	d.exec("record the default branch", `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now()) on conflict (repo) do update set read_at = excluded.read_at`, doneStoryRepo, d.gh.head("main"))

	tokens := make([]string, 0, len(keys))
	for _, key := range keys {
		tree := key
		if key == fifth {
			tree = parent
		}
		a := &doneStoryArchitect{issue: key, tree: tree, token: mustClaimToken(t, key, claim.RoleArchitect)}
		d.architects[key] = a
		tokens = append(tokens, string(a.token))
	}
	d.mail = newRealServiceRigFor(t, doneStoryProject, nil, tokens...)
	conn := d.mail.daemon(t, tokenAccount, true)
	service, err := notify.NewRoleService(doneStoryProject, func() *nats.Conn { return conn })
	if err != nil {
		t.Fatal(err)
	}
	d.publisher = notify.BySide(service, notify.New(d.mail.listener.url, d.mail.listener.bearer))
	d.client = dispatch.New(d.board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, doneStoryProject, nil))
	rawTransport := signedScratchDaemonTransport(t, doneStoryProject, nil)
	d.raw = dispatch.New(d.board.base, api.DaemonAPIVersion(), roundtrip.Func(func(req *http.Request) (*http.Response, error) {
		response, err := rawTransport.RoundTrip(req)
		if err != nil || response.Body == nil {
			return response, err
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil {
			return nil, err
		}
		d.rawMu.Lock()
		d.rawBody = body
		d.rawMu.Unlock()
		response.Body = io.NopCloser(bytes.NewReader(body))
		return response, nil
	}))
	d.signed = &provenSessionsRun{stepRecordsRig: &stepRecordsRig{liveProof: liveProof{t: t, cfg: config.Config{Project: doneStoryProject}}, dispatch: d.board}}
	d.person = &personHandoverRig{t: t, baseURL: d.board.base}
	d.closes = &doneStoryCloses{ask: scratchCloses(t, d.board.base).ask}
	d.st = openOutboxStore(t, isolatedOutboxPool(t))
	d.pool, d.records = d.st.Pool(), record.NewStore()
	recordOutboxWrites(t, d.pool)
	d.sup, d.rt = newOutboxSupervisor(t, "legion", t.TempDir())
	parentKey := parent
	for _, key := range keys {
		a := d.architects[key]
		a.session, a.epoch = d.mail.claims(t, string(a.token))
		switch key {
		case first, copyIssue:
			d.daemonIssue(key, key, nil, phase.Verifying, "in_progress")
		case refused, parent:
			d.daemonIssue(key, key, nil, phase.Implementing, "in_progress")
		case fifth:
			d.daemonIssue(key, parent, &parentKey, phase.Done, "retro")
		default:
			d.daemonIssue(key, key, nil, phase.Done, "retro")
		}
		d.claim(a)
	}
	t.Logf("the board holds %v; the rig took %s", keys, time.Since(started))

	commit := func(n int) string { return fmt.Sprintf("%040x", n) }
	architect := d.architects[first]
	const pre, code = "tests-before-merge", "code-on-main"
	var (
		planID, workAttempt, failed, late, closeID string
		closeRevision                              int64
		m1, m2                                     = commit(1001), commit(1002)
		c2, basisPass                              string
		h1, h2                                     = commit(42), commit(43)
		plan                                       string
	)
	chain := true
	step := func(name string, body func(t *testing.T)) {
		if !chain {
			t.Errorf("%s did not run: an earlier stage of the first issue failed", name)
			return
		}
		if !t.Run(name, func(t *testing.T) { d.t = t; body(t) }) {
			chain = false
		}
		d.t = t
	}

	step("first-issue-architect-reads-the-missing-check", func(t *testing.T) {
		d.verification(first, doneStoryCheck(pre, "before_merge")+doneStoryCheck(code, "after_merge"))
		planID = uuid.NewString()
		if err := d.client.PutPlan(ctx, first, planID, report.PlanWrite{Generation: new(int64(1)), Source: new("default"),
			Tasks: []report.PlanTaskInput{{ID: "work", Role: "implementer", Merges: new(true)}}}); err != nil {
			t.Fatalf("select the first issue's plan with one merging task and no check task: %v", err)
		}
		d.gh.open(42, claim.IssueBranch(first), h1)
		d.hook(first, 42)
		workAttempt = d.attempt(first, "work", 42, h1)
		d.result(architect, pre, "pass", h1)
		d.gh.merge(42, m1)
		finalized := d.hook(first, 42)
		if !finalized.Payload.Protected || finalized.Payload.Head != h1 || finalized.Payload.Merge != m1 {
			t.Fatalf("Dispatch finalized the first delivery from the signed webhook as %+v, want the protected merge %s of head %s", finalized, m1, h1)
		}
		plan = doneStoryPlanOf(d.snapshot(first))
		delivered := d.snapshot(first)
		if a := doneStoryAttempt(delivered, workAttempt); a == nil || !a.Delivered {
			t.Fatalf("the first issue's work attempt after its protected merge %s#42 at %s = %+v, want it delivered", doneStoryRepo, m1, a)
		}
		launches := d.launches(first)

		status, answer := d.signed.provenAs(architect.session, http.MethodGet, "/api/v2/issues/"+first+"/close?verification=all", nil)
		var read dispatch.CloseState
		if status != http.StatusOK || json.Unmarshal(answer, &read) != nil {
			t.Fatalf("the architect %s read the outstanding checks of %s: %d %s, want 200", architect.session, first, status, answer)
		}
		t.Logf("the architect's read of %s before any close request: %s", first, answer)
		if read.Revision < finalized.Seq {
			t.Fatalf("the architect read %s at revision %d, before the protected finalization at revision %d", first, read.Revision, finalized.Seq)
		}
		if asked := d.closes.of(first); len(asked) != 0 || read.Request != nil {
			t.Fatalf("before the architect's read of %s the daemon asked %d closes and Dispatch holds request %+v, want none", first, len(asked), read.Request)
		}
		var outstanding []string
		if read.Verification != nil {
			for _, delivery := range read.Verification.Deliveries {
				if delivery.PullRequest != 42 || delivery.MergeCommit != m1 {
					t.Errorf("the architect's read names delivery %s#%d at %s, want only #42 at %s", delivery.Repository, delivery.PullRequest, delivery.MergeCommit, m1)
				}
				for _, check := range delivery.Checks {
					outstanding = append(outstanding, check.Check)
				}
			}
		}
		if !slices.Equal(outstanding, []string{code}) {
			t.Fatalf("the architect of %s sees outstanding checks %q on #42 at %s before any close request, want only the after-merge check %s",
				first, outstanding, m1, code)
		}

		if _, _, err := d.closeNow(first, uuid.NewString()); err == nil {
			t.Fatalf("the close of %s was taken while %s had no pass, want it refused", first, code)
		}
		state := d.closeState(first)
		if got := d.closes.codesOf(first); !slices.Equal(got, []string{"CLOSE_CHECK_PENDING"}) || !slices.Equal(state.rules(), []string{"CLOSE_CHECK_PENDING"}) ||
			!slices.Equal(state.keysOf("CLOSE_CHECK_PENDING"), []string{code}) || state.State == "closed" {
			t.Fatalf("the first close of %s answered %q with blockers %+v in state %s, want one CLOSE_CHECK_PENDING naming only %s",
				first, got, state.Blockers, state.State, code)
		}
		if got := doneStoryPlanOf(d.snapshot(first)); got != plan || d.launches(first) != launches || d.spawns() != 0 {
			t.Fatalf("the first issue's plan moved from %s to %s or its launches from %d to %d or the runtime started %d processes with no act of the architect",
				plan, got, launches, d.launches(first), d.spawns())
		}
	})

	step("first-issue-failure-reaches-the-architect-and-merged-work-stays-done", func(t *testing.T) {
		c1 := d.gh.commitOnMain(commit(1101))
		launches := d.launches(first)
		failed, _ = d.result(architect, code, "fail", c1)
		var targets []string
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			if targets = d.messageTargets(first, failed); len(targets) != 0 {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if want := []string{"session:" + architect.session}; !slices.Equal(targets, want) {
			t.Fatalf("after the failure %s of %s at %s Dispatch's messages naming it go to %q, want one to the architect %q", failed, code, c1, targets, want)
		}
		snapshot := d.snapshot(first)
		work, slot := doneStoryAttempt(snapshot, workAttempt), doneStorySlot(snapshot, "work")
		if work == nil || !work.Delivered || slot == nil || slot.Ready || slot.Cancelled {
			t.Fatalf("after the failure of %s the merged work of %s is attempt %+v slot %+v, want it still delivered and not ready again", code, first, work, slot)
		}
		if got := doneStoryPlanOf(snapshot); got != plan || d.launches(first) != launches || d.spawns() != 0 {
			t.Fatalf("the failure moved the plan of %s from %s to %s or its launches from %d to %d or started %d processes with no act of the architect",
				first, plan, got, launches, d.launches(first), d.spawns())
		}
		state := d.closeState(first)
		if !slices.Contains(state.rules(), "CLOSE_CHECK_FAILED") || !slices.Contains(state.keysOf("CLOSE_DEFECT_OPEN"), failed) {
			t.Fatalf("after the failure %s the close state of %s has blockers %+v, want the failed check and the open defect", failed, first, state.Blockers)
		}
	})

	step("first-issue-open-next-change-alone-holds-the-close", func(t *testing.T) {
		if err := d.client.PutPlan(ctx, first, uuid.NewString(), report.PlanWrite{Generation: new(int64(1)), Source: new("default"), ArchitectSession: architect.session,
			Tasks: []report.PlanTaskInput{{ID: "work", Role: "implementer", Merges: new(true)}, {ID: "next", Role: "implementer", Merges: new(true), FixesDefect: failed}}}); err != nil {
			t.Fatalf("the architect selects the next change of %s that fixes %s: %v", first, failed, err)
		}
		snapshot := d.snapshot(first)
		if work, slot := doneStoryAttempt(snapshot, workAttempt), doneStorySlot(snapshot, "work"); work == nil || !work.Delivered || slot == nil || slot.Ready {
			t.Fatalf("the next change brought the merged work of %s back: attempt %+v slot %+v", first, work, slot)
		}
		c2 = d.gh.commitOnMain(commit(1102))
		d.gh.open(43, claim.IssueBranch(first), h2)
		d.hook(first, 43)
		d.attempt(first, "next", 43, h2)
		d.result(architect, pre, "pass", h2)
		basisPass, _ = d.result(architect, code, "pass", c2)
		for _, check := range []string{pre, code} {
			if answer := d.passStands(architect, check); answer != "yes" {
				t.Errorf("while the next change is open the pass of %s on %s stands %q, want yes", check, first, answer)
			}
		}
		if _, _, err := d.closeNow(first, uuid.NewString()); err == nil {
			t.Fatalf("the close of %s was taken while its next change %s#43 was open", first, doneStoryRepo)
		}
		state := d.closeState(first)
		open := fmt.Sprintf("%s#%d", doneStoryRepo, 43)
		if codes := d.closes.codesOf(first); codes[len(codes)-1] != "CLOSE_PULL_REQUEST_OPEN" ||
			!slices.Equal(state.keysOf("CLOSE_PULL_REQUEST_OPEN"), []string{open}) ||
			slices.Contains(state.rules(), "CLOSE_CHECK_PENDING") || slices.Contains(state.rules(), "CLOSE_CHECK_FAILED") {
			t.Fatalf("with both passes standing the close of %s answered %q with blockers %+v, want the open next change %s first and no check blocker",
				first, codes, state.Blockers, open)
		}
		for _, blocker := range state.Blockers {
			switch blocker.Rule {
			case "CLOSE_PULL_REQUEST_OPEN":
			case "CLOSE_DELIVERY_MISSING":
				if !slices.Equal(blocker.Keys, []string{"next"}) {
					t.Errorf("the missing delivery of %s names %q, want the next change alone", first, blocker.Keys)
				}
			case "CLOSE_DEFECT_OPEN":
				if !slices.Equal(blocker.Keys, []string{failed}) {
					t.Errorf("the open defect of %s names %q, want the failure %s the next change fixes", first, blocker.Keys, failed)
				}
			default:
				t.Errorf("with both passes standing %s is also held by %s %q, want only the open next change and what follows from it", first, blocker.Rule, blocker.Keys)
			}
		}
	})

	step("first-issue-closes-on-a-build-that-holds-the-new-merge", func(t *testing.T) {
		d.gh.merge(43, m2)
		d.hook(first, 43)
		if _, _, err := d.closeNow(first, uuid.NewString()); err == nil {
			t.Fatalf("the close of %s was taken on the pass of %s at a build before the merge %s", first, code, m2)
		}
		if state := d.closeState(first); !slices.Equal(state.rules(), []string{"CLOSE_CHECK_PENDING"}) || !slices.Equal(state.keysOf("CLOSE_CHECK_PENDING"), []string{code}) {
			t.Fatalf("after the merge %s the earlier pass of %s still counts for %s: blockers %+v, want only %s pending", m2, code, first, state.Blockers, code)
		}
		if stands, pass := d.commitStands(architect, basisPass), d.passStands(architect, code); stands != "other_commit" || pass != "no" {
			t.Fatalf("after the merge %s the pass %s at %s, the base of #43 that lacks the merge, stands %q and %s reads pass_stands %q, want other_commit and no",
				m2, basisPass, c2, stands, code, pass)
		}
		c3 := d.gh.commitOnMain(commit(1103))
		d.result(architect, code, "pass", c3)
		request, answer, err := d.closeNow(first, uuid.NewString())
		closeID, closeRevision = request.RequestID, request.ExpectedRevision
		if err != nil || answer.Outcome != "closed" {
			t.Fatalf("the close %s of %s after the pass of %s at %s answered %+v, %v, want closed", closeID, first, code, c3, answer, err)
		}
		seq := d.lastSeq(first)
		if closed := d.closedEvents(first); closed != 1 {
			t.Fatalf("the verified close of %s wrote %d issue.closed events, want one", first, closed)
		}
		replayed, err := d.closes.request(ctx, first, dispatch.CloseRequest{RequestID: closeID, ExpectedRevision: closeRevision})
		if err != nil || replayed != answer || d.closedEvents(first) != 1 || d.lastSeq(first) != seq {
			t.Fatalf("the replay of close %s of %s answered %+v, %v and left %d issue.closed events at revision %d, want the first answer %+v, one event and revision %d",
				closeID, first, replayed, err, d.closedEvents(first), d.lastSeq(first), answer, seq)
		}
		t.Logf("close requests of %s: %+v", first, d.closes.of(first))
	})

	step("first-issue-late-failure-waits-for-the-next-start", func(t *testing.T) {
		events, err := d.client.EventsAfter(ctx, first, 0)
		if err != nil {
			t.Fatal(err)
		}
		var closedAt time.Time
		var closedSeq int64
		for _, raw := range events {
			var event struct {
				Type      string    `json:"type"`
				Seq       int64     `json:"seq"`
				CreatedAt time.Time `json:"created_at"`
			}
			if json.Unmarshal(raw, &event) == nil && event.Type == "issue.closed" {
				closedAt, closedSeq = event.CreatedAt, event.Seq
			}
		}
		if closedAt.IsZero() {
			t.Fatalf("Dispatch's log of %s holds no issue.closed event", first)
		}
		c4 := d.gh.commitOnMain(commit(1104))
		var hint intake.IssueHint
		late, hint = d.result(architect, code, "fail", c4)
		if reopened, closed, status := d.reopenedEvents(first), d.closedEvents(first), d.snapshot(first).Status; reopened != 0 || closed != 1 || status != record.DoneStatus {
			t.Fatalf("the failure after the close of %s left %d reopens, %d closes and status %s, want none, one and done", first, reopened, closed, status)
		}
		if targets := d.messageTargets(first, late); len(targets) != 0 {
			t.Fatalf("the failure %s after the close of %s was sent to %q, want no alert", late, first, targets)
		}
		putOutboxIssue(t, d.pool, d.records, record.Issue{
			Key: first, Project: doneStoryProject, Tree: first, Title: first, Repo: doneStoryRepo, GitHubRepo: doneStoryRepo, DefaultBranch: "main",
			Generation: 1, Status: record.DoneStatus, DispatchStatus: record.DoneStatus, Phase: phase.Done, Rank: "U",
			LastDispatchSeq: closedSeq, ClosedOnChecksAt: &closedAt,
		})
		var last int64
		if err := d.pool.QueryRow(ctx, `select coalesce(max(id), 0) from outbox_written`).Scan(&last); err != nil {
			t.Fatal(err)
		}
		engine := d.engine()
		work := &workflowRuntime{pool: d.pool, records: d.records, dispatch: d.client, dispatchProject: doneStoryProject, engine: engine,
			log: quietLogger(), now: time.Now}
		queue, err := newTaskIssueQueue(work, d.client, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		queue.offerClosedChildCheckNotice = work.offerClosedChildCheckNotice
		if err := queue.reconcile(ctx, hint); err != nil {
			t.Fatalf("the daemon's issue worker settled the failure after the close of %s: %v", first, err)
		}
		fact, err := intake.ReadTaskIssueFact(ctx, d.client.IssueEvent, hint)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Transact(ctx, d.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := engine.Apply(ctx, tx, fact)
			return err
		}); err != nil {
			t.Fatalf("the daemon's engine applied the failure after the close of %s: %v", first, err)
		}
		rows, err := d.pool.Query(ctx, `select kind || ' ' || payload::text from outbox_written where id > $1 and `+notStateRows+` order by id`, last)
		if err != nil {
			t.Fatal(err)
		}
		written, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		if len(written) != 0 {
			t.Fatalf("the failure after the close of the root %s wrote outbox rows %q, want no alert to its architect and no copy to the controller", first, written)
		}
		if !slices.ContainsFunc(d.daemonDefects(first), func(defect record.Defect) bool {
			return defect.Open() && defect.Kind == record.DefectKindCheck && defect.Result == late && defect.Check == code && defect.Head == c4
		}) {
			t.Fatalf("the closed root %s keeps defects %+v, want the open failure %s of %s at %s kept for its next start", first, d.daemonDefects(first), late, code, c4)
		}

		dispatchCall(t, d.board.base, http.MethodPatch, "/api/v1/issues/"+first, map[string]any{"status": "in_progress"}, nil)
		if reopened := d.reopenedEvents(first) + d.count(`select count(*) from events where issue_key = $1 and seq > $2 and type like 'issue.%'`, first, closedSeq); reopened == 0 {
			t.Fatalf("the person's reopen of %s left no issue event", first)
		}
		var brief string
		if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), d.pool, func(ctx context.Context, tx pgx.Tx) error {
			next, err := engine.StartRequestedChange(ctx, tx, first, workflow.Request{Requester: record.RequesterPerson, Person: "smoke",
				Text: "Repair the code check that failed after the close."}, workflow.ChangePlace{Tree: first})
			if err != nil || next == nil {
				return fmt.Errorf("start the next change of %s: %+v, %w", first, next, err)
			}
			kept, err := d.records.OpenDefects(ctx, tx, first)
			if err != nil {
				return err
			}
			if !slices.ContainsFunc(kept, func(defect record.Defect) bool {
				return defect.Kind == record.DefectKindCheck && defect.Result == late && defect.CarriedBy == next.Generation
			}) {
				return fmt.Errorf("the next start of %s at generation %d carries defects %+v, not the failure %s kept after the close", first, next.Generation, kept, late)
			}
			root, err := d.records.Issue(ctx, tx, first)
			if err != nil || root == nil {
				return fmt.Errorf("read %s after its next start: %+v, %w", first, root, err)
			}
			start, err := workflow.ArchitectStartOf(ctx, tx, d.records, engine.RepositoryRenames(), engine.GatedSteps(), *root)
			brief = workflow.ArchitectStartTask(start)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		t.Logf("the next architect's first turn of %s: %q", first, brief)
		if !strings.Contains(brief, late) {
			t.Fatalf("the next architect's first turn of %s does not name the failure %s kept after the close: %q", first, late, brief)
		}
	})
	d.t = t

	copyArchitect := d.architects[copyIssue]
	const smoke, storage = "smoke-on-main", "storage-on-main"
	m3, m4 := commit(1003), commit(1004)
	t.Run("copy-signed-pass-lists-the-second-check-once", func(t *testing.T) {
		d.t = t
		d.verification(copyIssue, doneStoryCheck(smoke, "after_merge")+doneStoryCheck(storage, "after_merge"))
		d.gh.open(44, claim.IssueBranch(copyIssue), commit(44))
		d.gh.merge(44, m3)
		d.hook(copyIssue, 44)
		_, hint := d.result(copyArchitect, smoke, "pass", m3)
		d.applyResult(hint)
		before := len(d.closes.of(copyIssue))
		got := doneStoryReasons(d.receive(copyArchitect, "signed-pass"), record.ProductionVerificationEndedNotice)
		if want := []string{doneStoryList(44, m3, storage)}; !slices.Equal(got, want) {
			t.Fatalf("after the architect's signed pass of %s the architect of %s received %q, want exactly %q", smoke, copyIssue, got, want)
		}
		if state, err := d.client.ReadCloseState(ctx, copyIssue); err != nil || state.Request != nil || before != 0 || len(d.closes.of(copyIssue)) != 0 {
			t.Fatalf("the outstanding list of %s came with %d close requests asked and Dispatch holding %+v (%v), want no close request at all",
				copyIssue, len(d.closes.of(copyIssue)), state.Request, err)
		}
		d.applyResult(hint)
		d.boot()
		d.applyResult(hint)
		if got := doneStoryReasons(d.receive(copyArchitect, "signed-pass-replay"), record.ProductionVerificationEndedNotice); len(got) != 0 {
			t.Fatalf("a replay of the signed pass across a restart sent the architect of %s %q, want nothing", copyIssue, got)
		}
		_, again := d.result(copyArchitect, smoke, "pass", m3)
		d.applyResult(again)
		if got := doneStoryReasons(d.receive(copyArchitect, "same-list"), record.ProductionVerificationEndedNotice); len(got) != 0 {
			t.Fatalf("another pass with the same outstanding list sent the architect of %s %q, want nothing", copyIssue, got)
		}
	})
	d.t = t

	t.Run("copy-retained-production-lists-the-second-check-once", func(t *testing.T) {
		d.t = t
		d.gh.open(45, claim.IssueBranch(copyIssue), commit(45))
		d.gh.merge(45, m4)
		d.hook(copyIssue, 45)
		d.result(copyArchitect, smoke, "pass", m4)
		launches, spawns := d.launches(copyIssue), d.spawns()
		opened := time.Now().UTC().Add(-time.Hour)
		putProductionCheck(t, d.pool, d.records, record.ProductionCheck{
			Issue: copyIssue, Project: doneStoryProject, Tree: copyIssue, Repo: doneStoryRepo, Number: 45, MergeSHA: m4,
			Role: claim.RoleTester, OpenedAt: opened, BoundAt: opened.Add(2 * time.Hour), Looks: 1, Generation: 1, OpenedGeneration: 1,
		})
		d.boot()
		ended := readProductionCheck(t, d.pool, d.records, copyIssue)
		if ended.Open() || ended.Outcome != record.CheckNotRun {
			t.Fatalf("the boot did not end the retained production run of %s#45: %+v", doneStoryRepo, ended)
		}
		got := doneStoryReasons(d.receive(copyArchitect, "retained-production"), record.ProductionVerificationEndedNotice)
		if want := []string{doneStoryList(45, m4, storage)}; !slices.Equal(got, want) {
			t.Fatalf("after the retained production run of %s#45 ended the architect of %s received %q, want exactly %q", doneStoryRepo, copyIssue, got, want)
		}
		d.boot()
		if got := doneStoryReasons(d.receive(copyArchitect, "retained-production-replay"), record.ProductionVerificationEndedNotice); len(got) != 0 {
			t.Fatalf("a second boot after the retained production run sent the architect of %s %q, want nothing", copyIssue, got)
		}
		replayed := readProductionCheck(t, d.pool, d.records, copyIssue)
		if replayed.Outcome != ended.Outcome || replayed.MergeSHA != m4 || replayed.Number != 45 || d.launches(copyIssue) != launches || d.spawns() != spawns ||
			d.snapshot(copyIssue).Plan != nil || len(d.closes.of(copyIssue)) != 0 {
			t.Fatalf("the replay changed the original run %+v to %+v, the launches of %s from %d to %d, the runtime starts from %d to %d, selected a plan or asked %d closes",
				ended, replayed, copyIssue, launches, d.launches(copyIssue), spawns, d.spawns(), len(d.closes.of(copyIssue)))
		}
	})
	d.t = t

	refusedArchitect := d.architects[refused]
	const keptCheck, addedCheck = "kept-on-main", "added-on-main"
	t.Run("refusal-told-once-per-cause", func(t *testing.T) {
		d.t = t
		document := d.verification(refused, doneStoryCheck(keptCheck, "after_merge"))
		m5 := commit(1005)
		d.gh.open(46, claim.IssueBranch(refused), commit(46))
		d.gh.merge(46, m5)
		d.hook(refused, 46)
		passed, _ := d.result(refusedArchitect, keptCheck, "pass", d.gh.commitOnMain(commit(1105)))
		if state := d.closeState(refused); len(state.Blockers) != 0 {
			t.Fatalf("before the daemon's close of %s Dispatch holds blockers %+v, want a positive read", refused, state.Blockers)
		}
		plan, launches, spawns := doneStoryPlanOf(d.snapshot(refused)), d.launches(refused), d.spawns()
		withdrawn := false
		d.closes.mu.Lock()
		d.closes.before = func(issue string, request dispatch.CloseRequest) {
			if issue != refused || withdrawn {
				return
			}
			withdrawn = true
			status, answer := dispatchAnswerAs(t, d.board.base, http.MethodPost, "/api/v1/results/"+passed+"/retract",
				map[string]string{"reason": "The run used the wrong build."}, asPerson)
			t.Logf("withdrew the pass %s of %s while the close %s at revision %d was on its way: %d %s", passed, refused, request.RequestID, request.ExpectedRevision, status, answer)
			if status != http.StatusCreated {
				t.Errorf("withdraw the pass %s of %s: %d %s", passed, refused, status, answer)
			}
		}
		d.closes.mu.Unlock()
		defer func() {
			d.closes.mu.Lock()
			d.closes.before = nil
			d.closes.mu.Unlock()
		}()
		settle := func(label string, work *workflowRuntime, checks []dispatch.WorkflowCheck) []record.Notice {
			t.Helper()
			state, err := d.client.ReadCloseState(ctx, refused)
			if err != nil || state.State != "open" {
				t.Fatalf("%s: the close state of %s is %+v, %v, want open", label, refused, state, err)
			}
			snapshot := settledTaskSnapshot(doneStoryProject, refused)
			snapshot.Revision = state.Revision
			snapshot.Checks = []dispatch.WorkflowCheckSet{{Repository: doneStoryRepo, Current: true, Checks: checks}}
			if err := work.applyTaskSnapshot(ctx, snapshot, d.client, nil); err != nil {
				t.Fatalf("%s: the daemon reconciled the settled decision of %s: %v", label, refused, err)
			}
			if after, err := d.client.ReadCloseState(ctx, refused); err != nil || after.State != "open" {
				t.Fatalf("%s: Dispatch closed %s: %+v, %v", label, refused, after, err)
			}
			if got := doneStoryPlanOf(d.snapshot(refused)); got != plan || d.launches(refused) != launches || d.spawns() != spawns {
				t.Fatalf("%s: the plan of %s moved from %s to %s or its launches from %d to %d or the runtime starts from %d to %d with no act of the architect",
					label, refused, plan, got, launches, d.launches(refused), spawns, d.spawns())
			}
			return d.receive(refusedArchitect, label)
		}
		newWork := func() *workflowRuntime {
			work := &workflowRuntime{pool: d.pool, bootStore: d.st, records: d.records, dispatch: d.client, projectID: "legion",
				dispatchProject: doneStoryProject, log: quietLogger(), requestClose: d.closes.request}
			work.outboxWake.Store(d.runner())
			return work
		}
		refusedCode := func(notices []record.Notice, label string, names ...string) {
			t.Helper()
			got := doneStoryReasons(notices, "close-refused")
			if len(got) != 1 || notices[0].Role != claim.RoleArchitect || !strings.Contains(got[0], "CLOSE_CHECK_PENDING") {
				t.Fatalf("%s: the architect of %s received close-refused notices %q in %+v, want exactly one that gives Dispatch's code and cause", label, refused, got, notices)
			}
			for _, name := range names {
				if !strings.Contains(got[0], name) {
					t.Fatalf("%s: the refusal told to the architect of %s is %q, want it to name %s", label, refused, got[0], name)
				}
			}
		}
		work := newWork()
		if early := settle("withdrawn-pass", work, []dispatch.WorkflowCheck{{ID: keptCheck, State: "yes"}}); len(early) != 0 {
			t.Fatalf("the close of %s that the withdrawal made stale told its architect %+v, want nothing before Dispatch judges the close", refused, early)
		}
		stale := d.closes.of(refused)
		if len(stale) != 1 || stale[0].code != "CLOSE_REVISION_STALE" {
			t.Fatalf("the daemon's close of %s sent after its positive read and before the withdrawal landed answered %+v, want one 409 CLOSE_REVISION_STALE for that request", refused, stale)
		}
		told := settle("withdrawn-pass-read-again", work, []dispatch.WorkflowCheck{{ID: keptCheck, State: "unknown"}})
		asked := d.closes.of(refused)
		if len(asked) != 2 || asked[1].code != "CLOSE_CHECK_PENDING" || asked[1].request.RequestID == stale[0].request.RequestID {
			t.Fatalf("the daemon's close of %s at the revision after the withdrawal answered %+v, want a new request refused with 409 CLOSE_CHECK_PENDING", refused, asked)
		}
		t.Logf("close requests of %s: %+v", refused, asked)
		refusedCode(told, "withdrawn-pass", keptCheck)
		if rows := d.outboxKinds(refused); len(rows) != 1 || rows[0] != "notice close-refused architect" {
			t.Fatalf("the refusal of %s wrote outbox rows %q, want one notice to the architect and none to the controller", refused, rows)
		}

		d.boot()
		d.person.comment(refused, "A comment moves the revision of the refused issue.")
		if again := doneStoryReasons(settle("same-cause-after-restart", newWork(), []dispatch.WorkflowCheck{{ID: keptCheck, State: "unknown"}}), "close-refused"); len(again) != 0 {
			t.Fatalf("after a restart the same cause sent the architect of %s %q again, want nothing", refused, again)
		}

		d.person.editDocument(document, map[string]string{"op": "insert", "after": "end", "markdown": doneStoryCheck(addedCheck, "after_merge")})
		d.person.approve(document)
		next := settle("new-cause", newWork(), []dispatch.WorkflowCheck{{ID: keptCheck, State: "unknown"}, {ID: addedCheck, State: "unknown"}})
		refusedCode(next, "new-cause", addedCheck)
		if rows := d.outboxKinds(refused); len(rows) != 2 || rows[1] != "notice close-refused architect" {
			t.Fatalf("the refusals of %s wrote outbox rows %q, want two notices to the architect and none to the controller", refused, rows)
		}
	})
	d.t = t

	t.Run("second-issue-closes-with-no-after-merge-check", func(t *testing.T) {
		d.t = t
		a := d.architects[second]
		const check = "tests-at-head"
		d.verification(second, doneStoryCheck(check, "before_merge"))
		head := commit(47)
		d.gh.open(47, claim.IssueBranch(second), head)
		d.result(a, check, "pass", head)
		d.gh.merge(47, commit(1006))
		d.hook(second, 47)
		launches, spawns := d.launches(second), d.spawns()
		d.architectCloses(a, "its work merged and its check passed")
		asked := d.closes.judged(second)
		if len(asked) != 1 || asked[0].code != "closed" {
			t.Fatalf("the architect's close of %s, which requires no after-merge check, answered %+v, want closed", second, asked)
		}
		replayed, err := d.closes.request(ctx, second, asked[0].request)
		if err != nil || replayed != asked[0].answer || d.closedEvents(second) != 1 {
			t.Fatalf("the replay of close %s of %s answered %+v, %v with %d issue.closed events, want the first answer and one event",
				asked[0].request.RequestID, second, replayed, err, d.closedEvents(second))
		}
		if d.snapshot(second).Plan != nil || d.launches(second) != launches || d.spawns() != spawns {
			t.Fatalf("the close of %s added a step or a tester: plan %s, launches %d from %d, runtime starts %d from %d",
				second, doneStoryPlanOf(d.snapshot(second)), d.launches(second), launches, d.spawns(), spawns)
		}
	})
	d.t = t

	t.Run("third-issue-waits-for-its-pending-result", func(t *testing.T) {
		d.t = t
		const check = "pending-on-main"
		d.verification(third, doneStoryCheck(check, "after_merge"))
		if err := d.client.PutPlan(ctx, third, uuid.NewString(), report.PlanWrite{Generation: new(int64(1)), Source: new("default"),
			Tasks: []report.PlanTaskInput{{ID: "work", Role: "implementer", Merges: new(true)},
				{ID: "review", Role: "reviewer", Needs: &[]string{"work"}, Attests: []string{"work"}}}}); err != nil {
			t.Fatalf("select the plan of %s with a merging task and its reviewer: %v", third, err)
		}
		head := commit(50)
		d.gh.open(50, claim.IssueBranch(third), head)
		d.hook(third, 50)
		d.attempt(third, "work", 50, head)
		review := d.attemptAs(third, "review", "reviewer", 50, head, false)
		launch, launches, spawns := d.launchOf(third, review), d.launches(third), d.spawns()
		d.gh.merge(50, commit(1009))
		d.hook(third, 50)
		if _, _, err := d.closeNow(third, uuid.NewString()); err == nil {
			t.Fatalf("the close of %s was taken while %s had no result", third, check)
		}
		state := d.closeState(third)
		t.Logf("the merged %s with its review open has blockers %+v", third, state.Blockers)
		if state.State == "closed" || !slices.Equal(state.keysOf("CLOSE_CHECK_PENDING"), []string{check}) {
			t.Fatalf("the merged %s has close state %s with blockers %+v, want it open and waiting for %s", third, state.State, state.Blockers, check)
		}
		snapshot := d.snapshot(third)
		if at, slot := doneStoryAttempt(snapshot, review), doneStorySlot(snapshot, "review"); at == nil || at.Delivered || slot == nil || slot.Cancelled ||
			d.launchOf(third, review) != launch || d.launches(third) != launches || d.spawns() != spawns {
			t.Fatalf("after the merge of %s the review attempt %s is %+v in slot %+v with launch %q and %d launches and %d runtime starts, want it still the one at review with launch %q, %d launches and %d starts",
				third, review, at, slot, d.launchOf(third, review), d.launches(third), d.spawns(), launch, launches, spawns)
		}
	})
	d.t = t

	t.Run("fourth-issue-closes-on-confirmed-inclusion", func(t *testing.T) {
		d.t = t
		a := d.architects[fourth]
		if err := d.client.PutPlan(ctx, fourth, uuid.NewString(), report.PlanWrite{Generation: new(int64(1)), Source: new("default"),
			Tasks: []report.PlanTaskInput{{ID: "work", Role: "implementer", Merges: new(true)}}}); err != nil {
			t.Fatalf("select the plan of %s: %v", fourth, err)
		}
		branch := claim.IssueBranch(fourth)
		reported := d.gh.commitOnBranch(branch, commit(2048))
		head := commit(48)
		d.gh.open(48, branch, head)
		d.gh.merge(48, commit(1007))
		d.hook(fourth, 48)
		attempt := d.attempt(fourth, "work", 48, reported)
		d.architectCloses(a, "its reported commit is in the protected merge")
		if asked := d.closes.judged(fourth); len(asked) != 1 || asked[0].code != "closed" {
			t.Fatalf("the architect's close of %s, whose report %s is an earlier commit of the merged head %s, answered %+v, want closed", fourth, reported, head, asked)
		}
		if delivered := doneStoryAttempt(d.snapshot(fourth), attempt); delivered == nil || !delivered.Delivered {
			t.Fatalf("after the close of %s its attempt is %+v, want it delivered through the confirmed inclusion", fourth, delivered)
		}
	})
	d.t = t

	t.Run("fifth-issue-architect-hears-the-refusal", func(t *testing.T) {
		d.t = t
		a, above := d.architects[fifth], d.architects[parent]
		const check = "child-on-main"
		d.verification(fifth, doneStoryCheck(check, "after_merge"))
		d.gh.open(49, claim.IssueBranch(fifth), commit(49))
		d.gh.merge(49, commit(1008))
		d.hook(fifth, 49)
		d.architectCloses(a, "its work merged")
		if asked := d.closes.judged(fifth); len(asked) != 1 || asked[0].code != "CLOSE_CHECK_PENDING" {
			t.Fatalf("the close asked by the architect of the child %s answered %+v, want CLOSE_CHECK_PENDING", fifth, asked)
		}
		got := doneStoryReasons(d.receive(a, "child-close-refused"), "close-refused")
		if len(got) != 1 || !strings.Contains(got[0], "CLOSE_CHECK_PENDING") || !strings.Contains(got[0], check) {
			t.Fatalf("the architect of the child %s received close-refused notices %q, want one naming CLOSE_CHECK_PENDING and %s", fifth, got, check)
		}
		if other := d.receive(above, "child-close-refused-parent"); len(other) != 0 {
			t.Fatalf("the architect of the parent %s received %+v for the refusal of its child %s, want nothing", parent, other, fifth)
		}
	})
	d.t = t
	t.Logf("the story took %s", time.Since(started))
}
