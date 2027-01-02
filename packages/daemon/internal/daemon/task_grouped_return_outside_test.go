package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	outsideReturnWait   = 45 * time.Second
	outsideReturnSettle = 4 * time.Second
)

func TestTheOutsideHoldersDaemonAloneReturnsItsTaskAcrossItsOutage(t *testing.T) {
	t.Parallel()
	started := time.Now()
	fronts := newOutsideReturnFronts(t)
	nats := workflowNATS(t)
	r, _ := newAttestationRigOn(t, nats, func(r *tasksRig) {
		fronts.forward(r.dispatch.base)
		r.cfg.DispatchURL = fronts.source.URL
	}, nil, "DISPATCH_TEST_CREATE_STAGED=1", "DISPATCH_PROOF_ORIGINS="+fronts.source.URL+","+fronts.outside.URL)
	direct := r.cfg
	direct.DispatchURL = r.dispatch.base
	client := typedPlanDispatchClient(t, direct)

	proof := newLiveProofWith(t, nats, false, true)
	o := newTasksPodRig(t, &proof, false)
	o.repo, o.githubURL = r.repo, r.githubURL
	o.ownerStepsRig = seededOwnerStepsRig(t, proof, r.dispatch, 1, config.Project{}, nil)
	o.cfg.DispatchTokenBroker, o.cfg.DispatchTokenFile = true, ""
	outsideClient := typedPlanDispatchClient(t, o.cfg)
	o.cfg.DispatchURL = fronts.outside.URL
	o.boot()
	o.registerArchitects()
	approveTypedPlan(o)
	architect := o.worker(claim.RoleArchitect)
	t.Logf("%.1fs: source %s (project %s) and outside team %s (project %s) run on one scratch Dispatch",
		time.Since(started).Seconds(), r.key, r.cfg.Project, o.key, o.cfg.Project)

	branch := claim.IssueBranch(r.key)
	branchA, branchB, joinedBranch := branch+".a", branch+".b", branch+".join"
	base := r.repo.Head(t, "main")
	headA := r.repo.Commit(t, branchA, map[string]string{"a.txt": "broken input A\n"}, "Implement A")
	headB := r.repo.Commit(t, branchB, map[string]string{"b.txt": "working input B\n"}, "Implement B")
	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+joinedBranch, headA)
	joined := mergeAttestationInput(r, joinedBranch, branchB)
	if !r.ancestor(headA, joined) || !r.ancestor(headB, joined) {
		t.Fatalf("join %s does not contain both input commits %s and %s", joined, headA, headB)
	}
	_, pull := attestationPull(r, joinedBranch, joined, base)
	verification := r.document("verification.md", `:::check{#joined-proof when="before_merge" surface="cli" run="check joined inputs" negative_control="Broken input A fails the check."}
Both inputs work together in the joined tree.
:::
`)
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	planBlock := "dispatch://" + r.key + "/artifact/plan-md#b-"
	producerRefs := planBlock + "a " + planBlock + "b"
	checkRefs := producerRefs + " " + planBlock + "j"
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#a role="implementer" merges="false"}
Implement A.
:::

:::plan_task{#b role="implementer" merges="false" workspace="worktree"}
Implement B.
:::

:::plan_task{#j role="joiner" needs=%[1]q merges="true" pull_request=%[2]q}
Join the reported revisions of A and B.
:::

:::plan_task{#t role="tester" needs=%[3]q attests=%[3]q}
Test A and B on J's revision.
:::

:::plan_task{#r role="reviewer" needs=%[3]q attests=%[3]q}
Review A and B on J's revision.
:::
`, producerRefs, fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, pull), checkRefs))
	document, err := client.PlanDocument(t.Context(), artifact, 1)
	if err != nil {
		t.Fatalf("read the saved plan %s: %v", artifact, err)
	}
	blockA := ""
	for _, block := range document.Blocks {
		if block.Type == "plan_task" && block.ID == "a" {
			blockA = block.BlockID
		}
	}
	if blockA == "" {
		t.Fatalf("the saved plan %s holds no block for task a: %+v", artifact, document.Blocks)
	}
	fronts.watch(r.key, blockA)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the joined plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)
	view := readTypedPlan(t, client, r.key)
	if slot := typedPlanSlot(t, view, "a"); slot.Key != blockA {
		t.Fatalf("task a has slot key %q, want its block %s", slot.Key, blockA)
	}

	var taken api.TaskTakeResponse
	last := ""
	testwait.WithinPolling(t, outsideReturnWait, 250*time.Millisecond, "the outside team's take of "+r.key+" task a", func() bool {
		status, body := o.d.request(http.MethodPost, "/legion/v1/tasks/take",
			api.TaskTakeRequest{GrantID: architect.grant(), Issue: r.key, Task: "a"}, false)
		if status == http.StatusOK && json.Unmarshal(body, &taken) == nil && taken.Attempt != "" {
			return true
		}
		if answer := fmt.Sprintf("HTTP %d %s", status, body); answer != last {
			last = answer
			t.Logf("%.1fs: the outside daemon answered the take of A with %s", time.Since(started).Seconds(), answer)
		}
		return false
	})
	view = readTypedPlan(t, client, r.key)
	held := attestationAttempt(t, view, taken.Attempt)
	if typedPlanSlot(t, view, "a").Attempt != taken.Attempt || held.TeamIssue != o.key || held.TeamProject != o.cfg.Project || held.TeamRun == "" {
		t.Fatalf("the outside team does not hold A after its take: slot %+v, attempt %+v", typedPlanSlot(t, view, "a"), held)
	}
	t.Logf("%.1fs: team %s of project %s holds A as attempt %s in team run %s",
		time.Since(started).Seconds(), o.key, o.cfg.Project, held.ID, held.TeamRun)

	workA := outsideReturnPrompt(o, client, r.key, "a", "")
	firstA := submitOutsideReturnReport(t, outsideClient, client, r.key, workA, report.Facts{Summary: "Implemented A.", Commit: headA, Body: "{}"})
	workA.worker.endTurn()
	b := takeAttestationTask(r, client, "b", claim.RoleImplementer, base, 0)
	firstB := b.submit(t, client, report.Facts{Summary: "Implemented B.", Commit: headB, Body: "{}"})
	b.worker.endTurn()
	j := reportGroupedReturnJoin(r, client, joined, pull, "", firstA.Run, firstB.Run)
	view = readTypedPlan(t, client, r.key)
	requireAttestationResult(t, view, "a", firstA)
	requireAttestationResult(t, view, "b", firstB)
	requireAttestationResult(t, view, "j", j)
	t.Logf("%.1fs: A reported %s through the outside team, B %s and J %s through the source",
		time.Since(started).Seconds(), firstA.ID, firstB.ID, j.ID)

	tester := takeAttestationTask(r, client, "t", claim.RoleTester, joined, 0, pull)
	reviewer := takeAttestationTask(r, client, "r", claim.RoleReviewer, joined, pull)
	view = readTypedPlan(t, client, r.key)
	inputs := []dispatch.WorkflowInput{{Attempt: firstA.Run, Attests: true}, {Attempt: firstB.Run, Attests: true}, {Attempt: j.Run, Attests: true}}
	requireAttestationInputs(t, view, tester.start.Run, inputs)
	requireAttestationInputs(t, view, reviewer.start.Run, inputs)
	recordAttestationCheck(r, joined, "fail")
	check := awaitAttestationCheck(r, client, joined, "no", "fail")

	checks := []struct {
		task  attestationTask
		facts report.Facts
	}{
		{tester, report.Facts{Summary: "Test found that A fails the joined-input check.", Commit: joined, FailedTasks: []string{"a"}, Body: "{}"}},
		{reviewer, report.Facts{Summary: "Review found that A omits the required input validation.", Commit: joined, Verdict: "fail", FailedTasks: []string{"a"}, Body: "{}"}},
	}
	var receipts [2]report.Receipt
	for i, candidate := range checks {
		if i == 1 {
			o.d.stop()
			t.Logf("%.1fs: stopped the outside team's daemon; the source daemon stays live", time.Since(started).Seconds())
		}
		receipt, err := candidate.task.send(t, client, candidate.facts)
		if err != nil || !receipt.ForLaunch(r.key, candidate.task.start.Run, candidate.task.start.Launch, candidate.task.saved.Session) ||
			receipt.Status == report.Historical || !receipt.Facts.SameAs(candidate.facts) {
			t.Fatalf("submit checker %s at %s = %+v (%v)", candidate.task.start.Run, joined, receipt, err)
		}
		receipts[i] = receipt
		if i == 0 {
			requireNoGroupedReturn(t, readTypedPlan(t, client, r.key), firstA.Run, "while the reviewer was still running")
			fronts.requireNoSourceReturn(t, "after the tester's report")
			candidate.task.worker.endTurn()
		}
	}
	if testwait.Holds(outsideReturnSettle, testwait.Poll, func() bool { return len(fronts.returns("source")) != 0 }) {
		fronts.requireNoSourceReturn(t, "while the outside team's daemon was down")
	}
	view = readTypedPlan(t, client, r.key)
	for i, receipt := range receipts {
		attempt := attestationAttempt(t, view, receipt.Run)
		if attempt.Report == nil || attempt.Report.ID != receipt.ID || attempt.Decision != "fail" {
			t.Fatalf("Dispatch did not keep checker %s's failed report %s: %+v", checks[i].task.start.Run, receipt.ID, attempt)
		}
	}
	if decision := attestationAttempt(t, view, tester.start.Run); decision.CheckSerial != check.Serial {
		t.Fatalf("Dispatch used check serial %d for the tester, want failed serial %d at %s", decision.CheckSerial, check.Serial, joined)
	}
	requireNoGroupedReturn(t, view, firstA.Run, "while the outside team's daemon was down after both reports")
	if sent := fronts.returns("outside"); len(sent) != 0 {
		t.Fatalf("the outside team's daemon sent a return before its restart: %+v", sent)
	}
	t.Logf("%.1fs: both checkers failed A at serial %d; no daemon returned it during the outage", time.Since(started).Seconds(), check.Serial)

	o.restartAttestation()
	testwait.WithinPolling(t, outsideReturnWait, testwait.Poll, "the restarted outside daemon's return of A", func() bool {
		fronts.requireNoSourceReturn(t, "before the outside team's daemon returned A")
		view = readTypedPlan(t, client, r.key)
		id := typedPlanSlot(t, view, "a").Attempt
		return id != "" && id != firstA.Run
	})
	sent := testwait.Until(t, "a replay of the outside daemon's lost return reply", func() ([]outsideReturnTake, bool) {
		seen := fronts.returns("outside")
		return seen, len(seen) >= 2 && seen[1].status != 0
	})
	fronts.requireNoSourceReturn(t, "across the outage and the replay")
	current := typedPlanSlot(t, view, "a").Attempt
	var grant report.TaskGrant
	if sent[0].status != http.StatusOK || json.Unmarshal([]byte(sent[0].answer), &grant) != nil || grant.Attempt != current {
		t.Fatalf("the outside daemon's first return of A got HTTP %d %s, want the grant of attempt %s", sent[0].status, sent[0].answer, current)
	}
	for i, take := range sent {
		retry := take.input.Retry
		if take.payload != sent[0].payload || take.status != sent[0].status || take.answer != sent[0].answer ||
			take.query != "return=true" || take.input.TeamIssue != o.key || take.input.ArchitectSession != architect.session ||
			take.input.TeamRun != held.TeamRun || take.input.RequestID == "" || retry == nil ||
			retry.Attempt != firstA.Run || retry.Receipt != firstA.ID || len(retry.Findings) != 2 ||
			!slices.Contains(retry.Findings, receipts[0].ID) || !slices.Contains(retry.Findings, receipts[1].ID) {
			t.Fatalf("return request %d of A is not the outside team's one saved request and answer: %+v, first %+v", i+1, take, sent[0])
		}
	}
	t.Logf("%.1fs: the outside daemon sent return request %s for team %s %d times and got attempt %s each time",
		time.Since(started).Seconds(), sent[0].input.RequestID, o.key, len(sent), grant.Attempt)

	view = readTypedPlan(t, client, r.key)
	repair := attestationAttempt(t, view, current)
	if groupedReturnAttempts(view) != 2 || repair.Previous != firstA.Run || len(repair.Findings) != 2 ||
		!slices.Contains(repair.Findings, receipts[0].ID) || !slices.Contains(repair.Findings, receipts[1].ID) ||
		repair.TeamIssue != o.key || repair.TeamProject != o.cfg.Project || repair.TeamRun != held.TeamRun {
		t.Fatalf("the restart did not return A once to the outside team with findings %s and %s: %+v", receipts[0].ID, receipts[1].ID, repair)
	}
	for i, receipt := range receipts {
		kept, err := client.RunReportReceipt(t.Context(), r.key, receipt.Run, receipt.ID)
		if err != nil || kept.ID != receipt.ID || !kept.ForLaunch(r.key, receipt.Run, receipt.Launch, receipt.Session) ||
			kept.Status == report.Historical || !kept.Facts.SameAs(receipt.Facts) {
			t.Fatalf("the return changed checker %s's report %s: %+v (%v)", checks[i].task.start.Run, receipt.ID, kept, err)
		}
	}
	reviewer.worker.endTurn()
	requireAttestationResult(t, view, "b", firstB)

	again := outsideReturnPrompt(o, client, r.key, "a", firstA.Run)
	if again.start.Run != repair.ID || again.start.Issue != r.key {
		t.Fatalf("the outside team's replacement worker started %+v, want attempt %s of %s", again.start, repair.ID, r.key)
	}
	for i, receipt := range receipts {
		for _, once := range []string{"Report receipt " + receipt.ID + " ", checks[i].facts.Summary} {
			if n := strings.Count(again.message, once); n != 1 {
				t.Fatalf("the returned brief holds %q %d times, want once:\n%s", once, n, again.message)
			}
		}
	}
	if sent := fronts.returns("outside"); len(sent) < 2 || slices.ContainsFunc(sent, func(take outsideReturnTake) bool { return take.payload != sent[0].payload }) {
		t.Fatalf("the outside daemon sent another return after the replay: %+v", sent)
	}
	fronts.requireNoSourceReturn(t, "after the outside team restarted A")
	t.Logf("%.1fs: the outside team's worker started returned attempt %s with both findings", time.Since(started).Seconds(), again.start.Run)
}

type outsideReturnTake struct {
	side, path, query, payload string
	input                      report.TaskTake
	status                     int
	answer                     string
	held                       bool
}

type outsideReturnFronts struct {
	t               *testing.T
	source, outside *httptest.Server
	proxy           atomic.Pointer[httputil.ReverseProxy]

	mu          sync.Mutex
	issue, task string
	takes       []outsideReturnTake
	lost        bool
}

type outsideReturnIndex struct{}

var errOutsideReturnReplyLost = errors.New("drop the outside team's committed return reply")

func newOutsideReturnFronts(t *testing.T) *outsideReturnFronts {
	t.Helper()
	f := &outsideReturnFronts{t: t}
	f.source = httptest.NewServer(f.front("source"))
	t.Cleanup(f.source.Close)
	f.outside = httptest.NewServer(f.front("outside"))
	t.Cleanup(f.outside.Close)
	t.Cleanup(func() {
		if t.Failed() {
			f.mu.Lock()
			defer f.mu.Unlock()
			for i, take := range f.takes {
				t.Logf("take %d of A at the %s front: %s?%s held=%t status=%d payload=%s answer=%s",
					i+1, take.side, take.path, take.query, take.held, take.status, take.payload, take.answer)
			}
		}
	})
	return f
}

func (f *outsideReturnFronts) forward(base string) {
	target, err := url.Parse(base)
	if err != nil {
		f.t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.ModifyResponse = func(response *http.Response) error {
		index, watched := response.Request.Context().Value(outsideReturnIndex{}).(int)
		if !watched {
			return nil
		}
		answer, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil {
			return err
		}
		response.Body = io.NopCloser(bytes.NewReader(answer))
		f.mu.Lock()
		defer f.mu.Unlock()
		take := &f.takes[index]
		take.status, take.answer = response.StatusCode, string(answer)
		if take.side == "outside" && take.input.Retry != nil && !f.lost {
			f.lost = true
			return errOutsideReturnReplyLost
		}
		return nil
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, request *http.Request, err error) {
		if errors.Is(err, errOutsideReturnReplyLost) {
			conn, _, hijackErr := http.NewResponseController(w).Hijack()
			if hijackErr == nil {
				_ = conn.Close()
				return
			}
			f.t.Errorf("could not lose the outside team's return reply: %v", hijackErr)
		}
		http.Error(w, "the test front could not reach Dispatch", http.StatusBadGateway)
	}
	f.proxy.Store(proxy)
}

func (f *outsideReturnFronts) watch(issue, task string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.issue, f.task = issue, task
}

func (f *outsideReturnFronts) names(path string) bool {
	f.mu.Lock()
	issue, task := f.issue, f.task
	f.mu.Unlock()
	rest, found := strings.CutPrefix(path, "/api/v2/issues/"+url.PathEscape(issue)+"/tasks/")
	if issue == "" || !found {
		return false
	}
	part, found := strings.CutSuffix(rest, "/take")
	key, err := url.PathUnescape(part)
	return found && err == nil && (key == task || key == "a")
}

func (f *outsideReturnFronts) front(side string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		proxy := f.proxy.Load()
		if proxy == nil {
			http.Error(w, "the test front has no Dispatch yet", http.StatusServiceUnavailable)
			return
		}
		if request.Method == http.MethodPost && f.names(request.URL.EscapedPath()) {
			payload, err := io.ReadAll(request.Body)
			_ = request.Body.Close()
			if err != nil {
				http.Error(w, "the test front could not read the take", http.StatusBadRequest)
				return
			}
			request.Body = io.NopCloser(bytes.NewReader(payload))
			take := outsideReturnTake{side: side, path: request.URL.EscapedPath(), query: request.URL.RawQuery, payload: string(payload)}
			if err := json.Unmarshal(payload, &take.input); err != nil {
				f.t.Errorf("the %s daemon sent a take of A that is no task take: %v", side, err)
			}
			take.held = side == "source" && take.input.Retry == nil
			f.mu.Lock()
			index := len(f.takes)
			f.takes = append(f.takes, take)
			f.mu.Unlock()
			if take.held {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, `{"code":"UNAVAILABLE","message":"the test keeps task a for the outside team"}`)
				return
			}
			request = request.WithContext(context.WithValue(request.Context(), outsideReturnIndex{}, index))
		}
		proxy.ServeHTTP(w, request)
	})
}

func (f *outsideReturnFronts) returns(side string) []outsideReturnTake {
	f.mu.Lock()
	defer f.mu.Unlock()
	var found []outsideReturnTake
	for _, take := range f.takes {
		if take.side == side && take.input.Retry != nil {
			found = append(found, take)
		}
	}
	return found
}

func (f *outsideReturnFronts) requireNoSourceReturn(t *testing.T, when string) {
	t.Helper()
	if sent := f.returns("source"); len(sent) != 0 {
		t.Fatalf("the source daemon sent %d return requests for A %s, though the outside team holds A: %+v", len(sent), when, sent)
	}
}

type outsideReturnWork struct {
	worker  *stepClaimant
	start   reportTaskIdentity
	message string
}

func outsideReturnPrompt(o *tasksRig, client *dispatch.HTTPClient, source, id, previous string) outsideReturnWork {
	t := o.t
	t.Helper()
	var work outsideReturnWork
	var received shimwire.Prompt
	testwait.WithinPolling(t, outsideReturnWait, testwait.Poll, "the outside team's prompt for "+source+" task "+id, func() bool {
		o.attach(claim.RoleImplementer)
		for _, c := range o.claims {
			if c.role != claim.RoleImplementer {
				continue
			}
			select {
			case p := <-c.prompts:
				text, body, found := strings.Cut(p.Message, "\n\nTask report identity: ")
				if !found || !strings.HasPrefix(text, "Work on task ") {
					if before, begun := c.begunAt(p); begun {
						c.awaitTurn(p, before)
					} else {
						c.startTurn(p)
					}
					c.endTurn()
					continue
				}
				body, _, _ = strings.Cut(body, "\n")
				var identity reportTaskIdentity
				if err := json.Unmarshal([]byte(body), &identity); err != nil || identity.Run == "" || identity.Launch == 0 || identity.BindingID != p.DeliveryID {
					t.Fatalf("the outside team's delivery lacks its launch identity: %+v (%v)", p, err)
				}
				view := readTypedPlan(t, client, source)
				attempt, known := taskAttemptOf(view, identity.Run)
				if !known || attempt.Definition.ID != id || identity.Run == previous {
					c.prompts <- p
					continue
				}
				if c.issue != o.key || identity.Issue != source || !attempt.Current || attempt.TeamIssue != o.key ||
					typedPlanSlot(t, view, id).Attempt != identity.Run {
					t.Fatalf("the %s prompt runs under %s for %s, want the outside team %s on the current attempt: identity %+v, attempt %+v",
						id, c.issue, identity.Issue, o.key, identity, attempt)
				}
				work.worker, work.start, work.message, received = c, identity, p.Message, p
				return true
			default:
			}
		}
		return false
	})
	if before, begun := work.worker.begunAt(received); begun {
		work.worker.awaitTurn(received, before)
	} else {
		work.worker.startTurn(received)
	}
	return work
}

func submitOutsideReturnReport(t *testing.T, writer, reader *dispatch.HTTPClient, source string, work outsideReturnWork, facts report.Facts) report.Receipt {
	t.Helper()
	receipt, err := writer.SubmitRunReport(t.Context(), source, work.start.Run, report.Submission{
		Launch: work.start.Launch, BindingID: work.start.BindingID, Session: work.worker.session, Facts: facts,
	})
	if err != nil || !receipt.ForLaunch(source, work.start.Run, work.start.Launch, work.worker.session) || receipt.Commit != facts.Commit {
		t.Fatalf("submit the outside team's work on %s = %+v (%v)", source, receipt, err)
	}
	testwait.WithinPolling(t, outsideReturnWait, testwait.Poll, "the outside team's report on "+source, func() bool {
		attempt, found := taskAttemptOf(readTypedPlan(t, reader, source), work.start.Run)
		return found && attempt.Report != nil && attempt.Report.ID == receipt.ID
	})
	return receipt
}
