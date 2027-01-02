package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const joinedOtherRepo = "acme/gadgets"

type joinedAttestationRow struct {
	Issue           string  `json:"issue"`
	Generation      int64   `json:"generation"`
	Task            string  `json:"task"`
	Attester        string  `json:"attester"`
	Place           int     `json:"place"`
	Repo            *string `json:"repo"`
	Number          *int    `json:"pull_request"`
	Step            string  `json:"step"`
	SourceHead      string  `json:"source_head"`
	ReadHead        string  `json:"read_head"`
	Verdict         string  `json:"verdict"`
	Report          string  `json:"report"`
	Attempt         int     `json:"attempt"`
	Entry           int64   `json:"entry"`
	TaskBlockID     string  `json:"task_block_id"`
	AttesterBlockID string  `json:"attester_block_id"`
}

func (row joinedAttestationRow) target() string {
	if row.Repo == nil || row.Number == nil {
		return "no pull request"
	}
	return fmt.Sprintf("%s #%d", *row.Repo, *row.Number)
}

func (row joinedAttestationRow) names(repo string, number int) bool {
	return row.Repo != nil && row.Number != nil && strings.EqualFold(*row.Repo, repo) && *row.Number == number
}

func sameJoinedAttestation(a, b joinedAttestationRow) bool {
	if a.target() != b.target() {
		return false
	}
	a.Repo, a.Number = b.Repo, b.Number
	return a == b
}

type joinedAttestationWrite struct {
	path   string
	key    string
	body   []byte
	status int
	reply  []byte
	lost   bool
}

type joinedWriteBody struct {
	Step            string  `json:"step"`
	TaskBlockID     string  `json:"task_block_id"`
	AttesterBlockID string  `json:"attester_block_id"`
	Entry           int64   `json:"entry"`
	Attempt         int64   `json:"attempt"`
	SourceHead      string  `json:"source_head"`
	ReadHead        string  `json:"read_head"`
	Verdict         string  `json:"verdict"`
	Report          *string `json:"report"`
}

type joinedWriteTarget struct {
	named      bool
	issue      string
	generation int64
	task       string
	attester   string
	place      int
	repo       string
	number     int
}

func (w joinedAttestationWrite) target(t *testing.T) joinedWriteTarget {
	t.Helper()
	rest, found := strings.CutPrefix(w.path, "/api/v2/issues/")
	if !found {
		t.Fatalf("the attestation write went to %s, outside an issue", w.path)
	}
	parts := strings.Split(rest, "/")
	for i, part := range parts {
		unescaped, err := url.PathUnescape(part)
		if err != nil {
			t.Fatalf("read the attestation write path %s: %v", w.path, err)
		}
		parts[i] = unescaped
	}
	var target joinedWriteTarget
	switch {
	case len(parts) == 9 && parts[1] == "pull-request-attestations":
		number, err := strconv.Atoi(parts[8])
		if err != nil {
			t.Fatalf("read the pull request of the attestation write %s: %v", w.path, err)
		}
		target.named, target.repo, target.number = true, parts[6]+"/"+parts[7], number
	case len(parts) == 6 && parts[1] == "attestations":
	default:
		t.Fatalf("the attestation write went to %s, which is no attestation route", w.path)
	}
	generation, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		t.Fatalf("read the generation of the attestation write %s: %v", w.path, err)
	}
	place, err := strconv.Atoi(parts[5])
	if err != nil {
		t.Fatalf("read the place of the attestation write %s: %v", w.path, err)
	}
	target.issue, target.generation, target.task, target.attester, target.place = parts[0], generation, parts[3], parts[4], place
	return target
}

func (w joinedAttestationWrite) decoded(t *testing.T) joinedWriteBody {
	t.Helper()
	var body joinedWriteBody
	if err := json.Unmarshal(w.body, &body); err != nil {
		t.Fatalf("read the attestation write body %s: %v", w.body, err)
	}
	return body
}

func (w joinedAttestationWrite) answer(t *testing.T) joinedAttestationRow {
	t.Helper()
	var row joinedAttestationRow
	if w.status != http.StatusOK || json.Unmarshal(w.reply, &row) != nil {
		t.Fatalf("Dispatch answered the attestation write %s with %d %s, want 200 and its record", w.path, w.status, w.reply)
	}
	return row
}

type joinedAttestationProxy struct {
	url     string
	forward atomic.Pointer[httputil.ReverseProxy]
	lose    atomic.Bool
	held    atomic.Bool
	lostOne chan joinedAttestationWrite
	mu      sync.Mutex
	writes  []joinedAttestationWrite
}

func newJoinedAttestationProxy(t *testing.T) *joinedAttestationProxy {
	t.Helper()
	p := &joinedAttestationProxy{lostOne: make(chan joinedAttestationWrite, 1)}
	p.lose.Store(true)
	server := httptest.NewServer(http.HandlerFunc(p.serve))
	t.Cleanup(server.Close)
	p.url = server.URL
	return p
}

func (p *joinedAttestationProxy) to(t *testing.T, target string) {
	t.Helper()
	upstream, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	direct := proxy.Director
	proxy.Director = func(req *http.Request) {
		direct(req)
		req.Header.Del("Accept-Encoding")
	}
	proxy.FlushInterval = -1
	p.forward.Store(proxy)
}

func (p *joinedAttestationProxy) serve(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPut || !strings.Contains(req.URL.Path, "attestations/") {
		p.forward.Load().ServeHTTP(w, req)
		return
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	lose := p.lose.CompareAndSwap(true, false)
	if lose {
		p.held.Store(true)
	}
	answered := httptest.NewRecorder()
	p.forward.Load().ServeHTTP(answered, req)
	write := joinedAttestationWrite{path: req.URL.Path, key: req.Header.Get("Idempotency-Key"), body: body,
		status: answered.Code, reply: answered.Body.Bytes(), lost: lose}
	p.mu.Lock()
	p.writes = append(p.writes, write)
	p.mu.Unlock()
	if lose {
		http.Error(w, "the reply was lost on its way back", http.StatusBadGateway)
		p.lostOne <- write
		return
	}
	for name, values := range answered.Header() {
		w.Header()[name] = values
	}
	w.WriteHeader(answered.Code)
	_, _ = w.Write(answered.Body.Bytes())
}

func (p *joinedAttestationProxy) sent() []joinedAttestationWrite {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.writes)
}

func joinedAttestationList(r *tasksRig, issue string) []joinedAttestationRow {
	r.t.Helper()
	var listed struct {
		Issue        string                 `json:"issue"`
		Attestations []joinedAttestationRow `json:"attestations"`
	}
	r.person(http.MethodGet, "/api/v2/issues/"+issue+"/attestations", nil, http.StatusOK, &listed)
	return listed.Attestations
}

func joinedDecisionRecords(r *tasksRig, issue, carried, checker string) []joinedAttestationRow {
	r.t.Helper()
	var decision []joinedAttestationRow
	for _, row := range joinedAttestationList(r, issue) {
		if row.Task == carried && row.Attester == checker {
			decision = append(decision, row)
		}
	}
	return decision
}

func requireExactJoinedAttestation(t *testing.T, r *tasksRig, issue, carried, checker string, pull int, head string) joinedAttestationRow {
	t.Helper()
	decision := joinedDecisionRecords(r, issue, carried, checker)
	if len(decision) != 1 {
		t.Fatalf("Dispatch holds %d attestations of %s by %s, want one", len(decision), carried, checker)
	}
	row := decision[0]
	if !row.names(liveRepo, pull) {
		t.Fatalf("the stored verdict names %s, want %s #%d", row.target(), liveRepo, pull)
	}
	if row.Verdict != "pass" || row.ReadHead != head || row.SourceHead != head {
		t.Fatalf("the stored verdict is %q at read %s source %s, want pass at %s", row.Verdict, row.ReadHead, row.SourceHead, head)
	}
	return row
}

type joinedOutboxRow struct {
	id       int64
	attempts int
	payload  record.AttestationRecord
}

func joinedAttestationOutbox(ctx context.Context, t *testing.T, pool *pgxpool.Pool, issue string) []joinedOutboxRow {
	t.Helper()
	rows, err := pool.Query(ctx, `select id, attempts, payload from outbox where issue = $1 and kind = $2 order by id`,
		issue, string(record.OutboxKindAttestationRecord))
	if err != nil {
		t.Fatalf("read the attestation outbox of %s: %v", issue, err)
	}
	defer rows.Close()
	var pending []joinedOutboxRow
	for rows.Next() {
		var row joinedOutboxRow
		var payload []byte
		if err := rows.Scan(&row.id, &row.attempts, &payload); err != nil {
			t.Fatalf("scan the attestation outbox row: %v", err)
		}
		if err := json.Unmarshal(payload, &row.payload); err != nil {
			t.Fatalf("read the attestation outbox row %d: %v", row.id, err)
		}
		pending = append(pending, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the attestation outbox of %s: %v", issue, err)
	}
	return pending
}

func joinedIssueLookup(t *testing.T, client *dispatch.HTTPClient, issue string) []dispatch.IssuePullRequest {
	t.Helper()
	pulls, err := client.IssuePullRequests(t.Context(), issue)
	if err != nil {
		t.Fatalf("read the pull requests Dispatch credits to %s: %v", issue, err)
	}
	want := []dispatch.IssuePullRequest{{Repo: liveRepo, Number: 1, State: "open"}, {Repo: liveRepo, Number: 2, State: "open"}}
	if !slices.Equal(pulls, want) {
		t.Fatalf("Dispatch credits %s with %+v, want the two open pull requests %+v in that order", issue, pulls, want)
	}
	return pulls
}

func TestTheDaemonPublishesTheAssignedPullAttestationAndRetriesAfterRestart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		assign int
	}{
		{"first-pull", 1},
		{"last-pull", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			joinedPullAttestationTrial(t, tc.assign)
		})
	}
}

func joinedPullAttestationTrial(t *testing.T, assign int) {
	ctx := context.Background()
	proxy := newJoinedAttestationProxy(t)
	var listener *idleRigListener
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		issue := r.key
		proxy.to(t, r.dispatch.base)
		r.cfg.DispatchURL = proxy.url
		listener = startIdleRigListener(t, r.cfg.NatsURLs[0], "joined-attest", "ENVOY_WEBHOOKS=github",
			"ENVOY_GITHUB_WEBHOOK_SECRET="+reopenMergeSecret, "ENVOY_REVIEWER_APP_ID=1")
		r.cfg.EnvoyURL = listener.url
		r.tune = func(o *overrides) {
			o.outboxSweep = time.Second
			o.holdOutbox = func(row record.OutboxRow) bool {
				return row.Issue == issue && row.Kind == record.OutboxKindAttestationRecord && proxy.held.Load()
			}
		}
	}, "DISPATCH_PROOF_ORIGINS="+proxy.url, "DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=1s")
	issue := r.key

	pool, err := pgxpool.New(ctx, r.cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the daemon's outbox: %v", err)
	}
	t.Cleanup(pool.Close)

	base := r.repo.Head(t, "main")
	branch := claim.IssueBranch(issue)
	altBranch := branch + "-alternate"
	head := r.repo.Commit(t, branch, map[string]string{"change.txt": "change\n"}, "Implement the change")
	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+altBranch, head)

	var provider *pgx.Conn
	var assignedPull, otherPull int
	if assign == 1 {
		provider, assignedPull = attestationPull(r, branch, head, base)
		_, otherPull = attestationPull(r, altBranch, head, base)
	} else {
		provider, otherPull = attestationPull(r, altBranch, head, base)
		_, assignedPull = attestationPull(r, branch, head, base)
	}
	if assignedPull != assign || otherPull != 3-assign {
		t.Fatalf("the assigned pull is #%d and the other #%d, want #%d and #%d", assignedPull, otherPull, assign, 3-assign)
	}
	if _, err := provider.Exec(ctx, `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, liveRepo, base); err != nil {
		t.Fatalf("record the protected default branch: %v", err)
	}
	if _, err := provider.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, url, event_at, checked_at)
		values ($1, $2, $3, 'joined-other', 'main', 'open', 'another repository', $4, now(), now())`,
		joinedOtherRepo, assignedPull, head, fmt.Sprintf("https://github.com/%s/pull/%d", joinedOtherRepo, assignedPull)); err != nil {
		t.Fatalf("record the pull request of the same number in another repository: %v", err)
	}
	lookup := joinedIssueLookup(t, client, issue)

	form := fmt.Sprintf(`:::plan_task{#work role="implementer" merges="true" workspace="worktree"}
Implement the change.
:::

:::plan_task{#review role="reviewer" needs=%[1]q attests=%[1]q pull_request=%[2]q}
Review the change.
:::
`, "dispatch://"+issue+"/artifact/plan-md#b-work", fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, assignedPull))
	artifact := r.document("plan.md", form)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register plan = %d %s", status, body)
	}
	approveTypedPlan(r)

	work := takeAttestationTask(r, client, "work", claim.RoleImplementer, base, 0)
	workFacts := report.Facts{Summary: "Implemented the change.", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: assignedPull}}
	workReceipt := work.submit(t, client, workFacts)
	work.worker.endTurn()

	review := takeAttestationTask(r, client, "review", claim.RoleReviewer, head, assignedPull, otherPull)
	expectedPull := joinedExpectedPull(t, readTypedPlan(t, client, issue), work, workReceipt, review, head)
	if expectedPull != assignedPull {
		t.Fatalf("the records of the review's launch identify pull #%d, want the trial's #%d", expectedPull, assignedPull)
	}

	reviewReceipt := review.submit(t, client, report.Facts{Summary: "Reviewed the change.", Commit: head, Verdict: "pass", Body: "{}"})
	review.worker.endTurn()
	view := readTypedPlan(t, client, issue)
	carried := attestationAttempt(t, view, workReceipt.Run).Definition.ID
	checker := attestationAttempt(t, view, review.start.Run).Definition.ID
	decision := joinedSettledDecision(t, client, issue, workReceipt, reviewReceipt)

	lost := testwait.Receive(t, "the daemon's first attestation write, whose reply the trial loses", proxy.lostOne)
	committed := requireExactJoinedAttestation(t, r, issue, carried, checker, expectedPull, head)
	requireJoinedWrite(t, lost, issue, carried, checker, expectedPull, head, decision, committed)
	if answered := lost.answer(t); !sameJoinedAttestation(answered, committed) {
		t.Fatalf("Dispatch's lost answer %+v is not the record it lists %+v", answered, committed)
	}

	pending := joinedAttestationOutbox(ctx, t, pool, issue)
	if len(pending) != 1 || pending[0].attempts < 1 {
		t.Fatalf("the committed attestation is not pending for retry: outbox rows %+v, want one tried row", pending)
	}
	if queued := pending[0].payload; queued.PullRequest == nil || !strings.EqualFold(queued.PullRequest.Repo, liveRepo) ||
		queued.PullRequest.Number != expectedPull || queued.RequestKey != lost.key || queued.Task != carried || queued.Attester != checker ||
		queued.Step != decision.Step || queued.Generation != decision.Generation || queued.ReadHead != head {
		t.Fatalf("the daemon queued %+v for the settled decision %+v, want its write to %s #%d under the lost key %q", queued, decision, liveRepo, expectedPull, lost.key)
	}
	r.d.stop()
	if sent := proxy.sent(); len(sent) != 1 {
		t.Fatalf("the daemon sent %d attestation writes before its restart, want only the lost one", len(sent))
	}
	proxy.held.Store(false)
	if _, err := pool.Exec(ctx, "update outbox set next_at = now() where id = $1", pending[0].id); err != nil {
		t.Fatalf("make the pending attestation row due: %v", err)
	}
	rebindHeldPorts(t, &r.cfg)
	r.boot()

	testwait.Eventually(t, "the restarted daemon to settle the pending attestation write", func() bool {
		return len(joinedAttestationOutbox(ctx, t, pool, issue)) == 0
	})
	sent := proxy.sent()
	if len(sent) != 2 {
		t.Fatalf("the daemon sent %d attestation writes across its restart, want the lost one and one repeat", len(sent))
	}
	repeat := sent[1]
	if repeat.path != lost.path || repeat.key == "" || repeat.key != lost.key || !bytes.Equal(repeat.body, lost.body) {
		t.Fatalf("the repeated write %s key %q body %s is not the lost write %s key %q body %s",
			repeat.path, repeat.key, repeat.body, lost.path, lost.key, lost.body)
	}
	settled := requireExactJoinedAttestation(t, r, issue, carried, checker, expectedPull, head)
	requireJoinedWrite(t, repeat, issue, carried, checker, expectedPull, head, decision, settled)
	if answered := repeat.answer(t); !sameJoinedAttestation(answered, settled) || !sameJoinedAttestation(committed, settled) {
		t.Fatalf("the restart changed the attestation: committed %+v, repeat answered %+v, listed %+v", committed, answered, settled)
	}
	if again := joinedIssueLookup(t, client, issue); !slices.Equal(again, lookup) {
		t.Fatalf("the issue's pull requests changed across the trial: %+v, then %+v", lookup, again)
	}

	r.hub("close", http.MethodPatch, fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, otherPull), map[string]string{"state": "closed"}, http.StatusOK, nil)
	if _, err := provider.Exec(ctx, `update pull_request_heads set state = 'closed', closed_at = now(), event_at = now(), checked_at = now()
		where repo = $1 and number = $2`, liveRepo, otherPull); err != nil {
		t.Fatalf("record the close of the other pull request #%d: %v", otherPull, err)
	}
	merger := takeAttestationTask(r, client, fmt.Sprintf("generated/%s/1/%s", claim.RoleMerger, work.saved.Task), claim.RoleMerger, head, assignedPull)
	merged := finishReopenMerge(r, listener, client, merger, branch, head, assignedPull)
	requireJoinedClose(t, r, client, issue, expectedPull, head, merged)
	closed := requireExactJoinedAttestation(t, r, issue, carried, checker, expectedPull, head)
	if !sameJoinedAttestation(closed, settled) || closed.ReadHead == merged {
		t.Fatalf("after the close the attestation is %+v, want the settled %+v at the checked head, not the merge %s", closed, settled, merged)
	}

	requireJoinedAlternatives(t, r, issue, carried, checker, settled, otherPull)
}

func joinedExpectedPull(t *testing.T, view dispatch.WorkflowSnapshot, work attestationTask, workReceipt report.Receipt, review attestationTask, head string) int {
	t.Helper()
	producer := attestationAttempt(t, view, workReceipt.Run)
	checking := attestationAttempt(t, view, review.start.Run)
	if producer.Report == nil || producer.Report.ID != workReceipt.ID ||
		!producer.Report.ForLaunch(view.Issue, work.start.Run, work.start.Launch, work.saved.Session) {
		t.Fatalf("the producer's report %+v is not the receipt %s of its launch %s/%d in session %s",
			producer.Report, workReceipt.ID, work.start.Run, work.start.Launch, work.saved.Session)
	}
	if !slices.Contains(checking.Inputs, dispatch.WorkflowInput{Attempt: workReceipt.Run, Attests: true}) {
		t.Fatalf("the review's workflow inputs %+v do not attest the producer's attempt %s", checking.Inputs, workReceipt.Run)
	}
	planned := checking.Definition.PullRequest
	var confirmed *dispatch.WorkflowLaunch
	for i := range checking.Launches {
		if checking.Launches[i].Number == review.start.Launch {
			confirmed = &checking.Launches[i]
		}
	}
	if confirmed == nil || confirmed.Session != review.saved.Session || confirmed.Placement == nil ||
		*confirmed.Placement != review.placement || review.saved.Launch != review.start.Launch {
		t.Fatalf("Dispatch confirmed no launch %d of %s in session %s at %+v: %+v", review.start.Launch, review.start.Run, review.saved.Session, review.placement, checking.Launches)
	}
	placed := *confirmed.Placement
	assigned := fmt.Sprintf("Assigned pull request: %s#%d.", placed.Repository, placed.PullRequest)
	if !strings.EqualFold(placed.Repository, liveRepo) || placed.Revision != head || placed.PullRequest != planned ||
		!strings.Contains(review.message, assigned) || producer.Report.PullRequest == nil ||
		producer.Report.PullRequest.Number != planned {
		t.Fatalf("the review's plan target #%d, producer report %+v, confirmed launch %+v at %s and assignment %q do not name one pull",
			planned, producer.Report.PullRequest, placed, head, review.message)
	}
	return placed.PullRequest
}

func joinedSettledDecision(t *testing.T, client *dispatch.HTTPClient, issue string, workReceipt, reviewReceipt report.Receipt) report.TaskPullAttestation {
	t.Helper()
	var decision report.TaskPullAttestation
	var view dispatch.WorkflowSnapshot
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to settle the review's pass", func() bool {
		view = readTypedPlan(t, client, issue)
		checking := attestationAttempt(t, view, reviewReceipt.Run)
		for _, settled := range view.PullAttestations {
			if settled.Receipt == reviewReceipt.ID {
				decision = settled
				return checking.Decision == "pass"
			}
		}
		return false
	})
	if decision.Verdict != "pass" || decision.Producer != workReceipt.Run || decision.SourceHead != reviewReceipt.Commit || decision.ReadHead != reviewReceipt.Commit {
		t.Fatalf("Dispatch settled %+v, want a pass of the producer %s at %s", decision, workReceipt.Run, reviewReceipt.Commit)
	}
	return decision
}

func requireJoinedWrite(t *testing.T, write joinedAttestationWrite, issue, carried, checker string, pull int, head string, decision report.TaskPullAttestation, stored joinedAttestationRow) {
	t.Helper()
	target := write.target(t)
	body := write.decoded(t)
	want := joinedWriteTarget{named: true, issue: issue, generation: stored.Generation, task: carried, attester: checker,
		place: stored.Place, repo: liveRepo, number: pull}
	if target != want || uint64(stored.Generation) != decision.Generation || decision.Task != carried || decision.Attester != checker ||
		decision.Repository != liveRepo || decision.PullRequest != pull {
		t.Fatalf("the attestation write %s names %+v, want %+v for the settled decision %+v", write.path, target, want, decision)
	}
	if body.Step != stored.Step || body.Step != decision.Step || body.Verdict != stored.Verdict || body.Verdict != string(decision.Verdict) ||
		body.SourceHead != head || body.ReadHead != head || body.Attempt != int64(stored.Attempt) || body.Attempt != int64(decision.Attempt) ||
		body.Entry != stored.Entry || body.Entry != decision.CheckSerial {
		t.Fatalf("the attestation write body %s is not the stored record %+v of the settled decision %+v", write.body, stored, decision)
	}
}

func requireJoinedClose(t *testing.T, r *tasksRig, client *dispatch.HTTPClient, issue string, pull int, head, merged string) {
	t.Helper()
	if merged == head {
		t.Fatalf("the merge of %s is the checked head itself", head)
	}
	var closed dispatch.CloseState
	if !testwait.Holds(stepRecordsWait, testwait.Poll, func() bool {
		var err error
		closed, err = client.ReadCloseState(t.Context(), issue)
		if err != nil {
			t.Fatal(err)
		}
		return closed.State == "closed" && closed.Disposition == "verified"
	}) {
		t.Fatalf("Dispatch did not close %s verified: state %q disposition %q, request %+v, blockers %+v", issue, closed.State, closed.Disposition, closed.Request, closed.Blockers)
	}
	var delivered []string
	for _, held := range readTypedPlan(t, client, issue).PullRequests {
		if held.State == "merged" {
			delivered = append(delivered, fmt.Sprintf("%s #%d from %s as %s protected=%t", held.Repository, held.Number, held.Head, held.Merge, held.Protected))
		}
	}
	if want := fmt.Sprintf("%s #%d from %s as %s protected=true", liveRepo, pull, head, merged); !slices.Equal(delivered, []string{want}) {
		t.Fatalf("the verified close of %s stands on the merged pull requests %v, want only %s", issue, delivered, want)
	}
	var protected int
	for _, event := range scratchEventsOf(t, r.dispatch.base, issue) {
		if event.Type != "pull_request.finalized" {
			continue
		}
		var finalized struct {
			Repository string `json:"repository"`
			Number     int    `json:"number"`
			Head       string `json:"head"`
			Merge      string `json:"merge"`
			Protected  bool   `json:"protected"`
		}
		if err := json.Unmarshal(event.Payload, &finalized); err != nil {
			t.Fatalf("read the finalized event %s: %v", event.Payload, err)
		}
		if finalized.Protected && strings.EqualFold(finalized.Repository, liveRepo) && finalized.Number == pull &&
			finalized.Head == head && finalized.Merge == merged {
			protected++
		}
	}
	if protected == 0 {
		t.Fatalf("Dispatch recorded no protected delivery of %s #%d from %s as %s", liveRepo, pull, head, merged)
	}
}

func requireJoinedAlternatives(t *testing.T, r *tasksRig, issue, carried, checker string, settled joinedAttestationRow, otherPull int) {
	t.Helper()
	cfg := r.cfg
	cfg.DispatchURL = r.dispatch.base
	direct := typedPlanDispatchClient(t, cfg)
	attempt := int64(settled.Attempt)
	write := report.AttestationWrite{Step: &settled.Step, TaskBlockID: settled.TaskBlockID, AttesterBlockID: settled.AttesterBlockID,
		Entry: &settled.Entry, Attempt: &attempt, SourceHead: &settled.SourceHead, ReadHead: &settled.ReadHead, Verdict: &settled.Verdict}
	key := dispatch.AttestationKey{Generation: uint64(settled.Generation), Task: carried, Attester: checker, Place: settled.Place}
	alternatives := []report.ResultPullRequest{{Repository: liveRepo, Number: otherPull}, {Repository: joinedOtherRepo, Number: *settled.Number}}
	for _, alternative := range alternatives {
		requestKey := fmt.Sprintf("joined-alternative:%s:%s:%d", issue, strings.ReplaceAll(alternative.Repository, "/", "."), alternative.Number)
		if err := direct.PutPullRequestAttestation(t.Context(), issue, key, alternative, requestKey, write); err != nil {
			t.Fatalf("write the decision's attestation of %s #%d: %v", alternative.Repository, alternative.Number, err)
		}
	}
	decision := joinedDecisionRecords(r, issue, carried, checker)
	for _, want := range append([]report.ResultPullRequest{{Repository: liveRepo, Number: *settled.Number}}, alternatives...) {
		var held []joinedAttestationRow
		for _, row := range decision {
			if row.names(want.Repository, want.Number) {
				held = append(held, row)
			}
		}
		if len(held) != 1 || held[0].Step != settled.Step || held[0].ReadHead != settled.ReadHead || held[0].Verdict != settled.Verdict {
			t.Fatalf("after one write for each pull request at %s, Dispatch holds %+v for %s #%d, want one record of its own", settled.ReadHead, held, want.Repository, want.Number)
		}
	}
	if len(decision) != 1+len(alternatives) {
		t.Fatalf("after one write for each pull request at %s, Dispatch holds %d records of the decision, want %d", settled.ReadHead, len(decision), 1+len(alternatives))
	}
}
