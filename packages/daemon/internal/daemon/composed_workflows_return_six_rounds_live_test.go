//go:build e2e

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
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	returnSixRoundsWait     = 15 * time.Second
	returnSixRoundsTeardown = 12 * time.Second
	returnSixRoundsBefore   = "Fixture delivery before the third review failure"
	returnSixRoundsAfter    = "Fixture delivery after the third return and fresh check launches"
	returnSixRoundsFinal    = "Fixture delivery after both sixth-round passes"
)

type returnSixRounds struct {
	*returnLifecycle
	outbox  record.Store
	notices *noticeListener
	takes   *returnTakes
}

//nolint:paralleltest // The part owns its live Dispatch server, daemon and evidence directory.
func TestComposedWorkflowReturnSixRoundsLive(t *testing.T) {
	cases := map[string]func(*testing.T){"six-rounds": testReturnSixRoundsWoken}
	selected := os.Getenv("LEGION_E2E_COMPOSED_CASES")
	if cases[selected] == nil {
		t.Skip("select six-rounds in LEGION_E2E_COMPOSED_CASES: bazel test //packages/daemon/internal/daemon:composed_return_six_rounds_test")
	}
	t.Run(selected, cases[selected])
}

func testReturnSixRoundsWoken(t *testing.T) {
	s := newReturnSixRounds(t, "six-rounds")
	r := s.returnLifecycle
	pull := r.openPull()
	workTask := composedOutsideTask("work")
	workTask["repository"], workTask["pull_request"] = composedSourceRepo, pull.number
	r.selectTasks(workTask, returnLifecycleAttester("test", "tester", "work"), returnLifecycleAttester("review", "reviewer", "work"))
	work := r.start("work", claim.RoleImplementer)
	var tester, reviewer composedWorker
	var beforeNotices []listenerPublish
	for round := 1; round <= 6; round++ {
		implementation := r.workReport(work, pull, fmt.Sprintf("Propose implementation round %d", round), round < 6)
		if round == 1 {
			tester = r.start("test", claim.RoleTester)
			reviewer = r.start("review", claim.RoleReviewer)
		} else {
			tester, reviewer = s.deliveryWithin(tester, "test"), s.deliveryWithin(reviewer, "review")
			r.observeStart("test", tester.start)
			r.observeStart("review", reviewer.start)
		}
		r.requireChecker(tester, implementation, pull)
		r.requireChecker(reviewer, implementation, pull)
		r.requireCoordination(tester.start, round-1)
		r.requireCoordination(reviewer.start, round-1)
		if round == 3 {
			beforeNotices = s.drainedBoundary(returnSixRoundsBefore)
		}
		if round == 4 {
			afterNotices := s.drainedBoundary(returnSixRoundsAfter)
			r.requireNoCountNotice(beforeNotices, afterNotices, returnSixRoundsBefore, returnSixRoundsAfter)
			view := r.snapshot("work-goes-on-after-the-third-return")
			for id, held := range map[string]string{"work": work.start.Attempt, "test": tester.start.Attempt, "review": reviewer.start.Attempt} {
				if slot := typedPlanSlot(t, view, id); slot.Cancelled || slot.ClosedAt != nil || slot.Attempt != held {
					t.Fatalf("%s stopped after the third failed round: slot %+v, want attempt %s still held", id, slot, held)
				}
			}
		}

		reviewVerdict, testVerdict := "pass", "pass"
		if round <= 3 {
			reviewVerdict = "fail"
		} else if round <= 5 {
			testVerdict = "fail"
		}
		review := r.submit(reviewer, composedWorkerReportInput{AwaitNextTask: round < 6,
			Facts: report.Facts{Summary: fmt.Sprintf("Review round %d: %s", round, reviewVerdict), Commit: pull.head,
				Verdict: reviewVerdict, Body: `{"finding":"Review of the proposed widget"}`}})
		if reviewVerdict == "fail" {
			r.requireDecision(review, "fail", 0)
		}
		serial := r.recordCheck(pull.head, testVerdict)
		tested := r.submit(tester, composedWorkerReportInput{AwaitNextTask: round < 6,
			Facts: report.Facts{Summary: fmt.Sprintf("Independent test round %d: %s", round, testVerdict), Commit: pull.head,
				Body: `{"finding":"Behavior of the widget on the assigned revision"}`}})
		if testVerdict == "fail" {
			r.requireDecision(tested, "fail", serial)
		}
		if round == 6 {
			r.requireDecision(review, "pass", 0)
			final := r.requireDecision(tested, "pass", serial)
			r.requireReturnCount(final, "work", 5)
			r.requireReturnCount(final, "test", 0)
			r.requireReturnCount(final, "review", 0)
			break
		}
		finding := review
		if testVerdict == "fail" {
			finding = tested
		}
		s.requireReturnTaken(round, "work", work)
		work = s.returnLaunched("work", work, finding, round)
		r.requireCoordination(work.start, round)
		pull = r.correctPull(pull, round)
	}
	s.requireOnlyMarkers(beforeNotices, s.drainedBoundary(returnSixRoundsFinal), returnSixRoundsBefore, returnSixRoundsAfter, returnSixRoundsFinal)
	r.finish(r.starts, r.reports)
}

func newReturnSixRounds(t *testing.T, name string) *returnSixRounds {
	t.Helper()
	notices := newNoticeListener()
	github := new(swapPullGitHub)
	f := newComposedOutsideWithGitHub(t, "return-"+name, github.serve)
	server := httptest.NewServer(notices)
	t.Cleanup(server.Close)
	f.home.cfg.EnvoyURL = server.URL
	issue := f.issue(f.home, "Workflow return: "+name, "backlog", "")
	r := &returnLifecycle{composedOutside: f, issue: issue.Key, main: f.gitHome.Head(t, "main"), listener: f.deliveryListener()}
	r.snapshots = observeSwapPullSnapshot(t, f, issue.Key)
	takes := observeReturnTakes(t, f, issue.Key)
	verification := f.home.uploadDocument(r.issue, "verification.md", `:::check{#`+returnLifecycleCheck+` when="before_merge" surface="cli" run="check the selected revision" negative_control="The broken input fails this check."}
The selected revision passes the independent test.
:::
`)
	f.home.approve(verification)
	f.workerRuntimes[f.home].ScriptPodRepository(f.home.architectToken(r.issue), composedSourceRepo)
	var outbox atomic.Pointer[record.Store]
	tune := f.home.tune
	f.home.tune = func(o *overrides) {
		if tune != nil {
			tune(o)
		}
		o.workflowRecords = func(records record.Store) { outbox.Store(&records) }
	}
	f.home.boot()
	records := outbox.Load()
	if records == nil {
		t.Fatal("UNKNOWN: the daemon did not hand over the record store its outbox wakes on")
	}
	f.admitWithApprovedSpec(f.home, issue)
	owner := f.home.architects[r.issue]
	notices.holds(string(owner.launch.Claim), owner.session)
	r.prompts = tapReturnLifecyclePrompts(t, f.streams[f.home])
	return &returnSixRounds{returnLifecycle: r, outbox: *records, notices: notices, takes: takes}
}

func (s *returnSixRounds) drainedBoundary(marker string) []listenerPublish {
	t := s.t
	t.Helper()
	architect := s.home.architectToken(s.issue)
	topic := notify.RoleTopicPrefix + string(architect)
	row := mustOutboxRow(t, s.issue, record.RoleMessage{Role: string(architect), Body: marker}, time.Now())
	enqueueOutbox(t, s.home.pool, s.outbox, row)
	kinds := []string{string(record.OutboxKindNotice), string(record.OutboxKindRoleMessage)}
	var observed []listenerPublish
	var waiting int
	testwait.WithinPolling(t, returnSixRoundsWait, testwait.Poll, "the architect's notices and role messages of "+s.issue+" to drain with "+marker, func() bool {
		if err := s.home.pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = any($2)`,
			s.issue, kinds).Scan(&waiting); err != nil {
			t.Fatalf("UNKNOWN: count the issue's waiting notices: %v", err)
		}
		observed = s.notices.acceptedOn(topic)
		return waiting == 0 && slices.ContainsFunc(observed, func(m listenerPublish) bool { return m.Message == marker && m.DedupeKey != "" })
	})
	composedCapture(t, s.name+"-architect-"+strings.ReplaceAll(marker, " ", "-")+".json", observed)
	return observed
}

func (s *returnSixRounds) requireOnlyMarkers(before, final []listenerPublish, beforeMarker string, markers ...string) {
	t := s.t
	t.Helper()
	first := slices.IndexFunc(before, func(m listenerPublish) bool { return m.Message == beforeMarker })
	if first < 0 || len(final) <= first || !slices.Equal(before[:first+1], final[:first+1]) {
		t.Fatalf("UNKNOWN: the architect's notice population lost its before marker: %v then %v", before, final)
	}
	var got []string
	for _, m := range slices.DeleteFunc(slices.Clone(final[first+1:]), returnLifecycleTaskDone) {
		got = append(got, m.Message)
	}
	if !slices.Equal(got, markers) {
		t.Fatalf("the architect received a separate notice after the third-round boundary by the final capture: %q, want only %q", got, markers)
	}
}

type returnTake struct {
	Path    string `json:"path"`
	Task    string `json:"task"`
	Attempt string `json:"attempt"`
	Status  int    `json:"status"`
	Body    string `json:"body"`
}

type returnTakes struct {
	mu    sync.Mutex
	taken []returnTake
}

type returnTakeAttempt struct{}

func observeReturnTakes(t *testing.T, f *composedOutside, issue string) *returnTakes {
	t.Helper()
	f.proxy.mu.Lock()
	upstream := f.proxy.target
	f.proxy.mu.Unlock()
	if upstream == nil {
		t.Fatal("UNKNOWN: the Dispatch proxy has no target to observe return takes in front of")
	}
	prefix := "/api/v2/issues/" + issue + "/tasks/"
	takes := &returnTakes{}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(request *httputil.ProxyRequest) { request.SetURL(upstream) },
		ModifyResponse: func(response *http.Response) error {
			attempt, ok := response.Request.Context().Value(returnTakeAttempt{}).(string)
			if !ok {
				return nil
			}
			body, err := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err != nil {
				return err
			}
			response.Body = io.NopCloser(bytes.NewReader(body))
			task, _ := url.PathUnescape(strings.TrimSuffix(strings.TrimPrefix(response.Request.URL.EscapedPath(), prefix), "/take"))
			takes.mu.Lock()
			takes.taken = append(takes.taken, returnTake{Path: response.Request.URL.Path, Task: task, Attempt: attempt,
				Status: response.StatusCode, Body: string(body)})
			takes.mu.Unlock()
			return nil
		},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.RawQuery == "return=true" && strings.HasPrefix(r.URL.Path, prefix) &&
			strings.HasSuffix(r.URL.Path, "/take") && r.Body != nil {
			body, err := io.ReadAll(r.Body)
			_ = r.Body.Close()
			if err != nil {
				http.Error(w, "read the daemon's return take", http.StatusBadGateway)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			var take struct {
				Retry *report.TaskRetry `json:"retry"`
			}
			if json.Unmarshal(body, &take) == nil && take.Retry != nil {
				r = r.WithContext(context.WithValue(r.Context(), returnTakeAttempt{}, take.Retry.Attempt))
			}
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	f.proxy.forward(server.URL)
	return takes
}

func (s *returnSixRounds) requireReturnTaken(round int, id string, prior composedWorker) {
	t := s.t
	t.Helper()
	var take returnTake
	testwait.WithinPolling(t, returnSixRoundsWait, testwait.Poll, fmt.Sprintf("the daemon's return take of %s after round %d", id, round), func() bool {
		s.takes.mu.Lock()
		defer s.takes.mu.Unlock()
		i := slices.IndexFunc(s.takes.taken, func(taken returnTake) bool { return taken.Attempt == prior.start.Attempt })
		if i >= 0 {
			take = s.takes.taken[i]
		}
		return i >= 0
	})
	composedCapture(t, fmt.Sprintf("%s-return-take-%s-round-%d.json", s.name, id, round), take)
	if take.Status < 200 || take.Status > 299 || !strings.Contains(take.Task, "#"+id+"@") {
		t.Fatalf("the return of %s after round %d was refused: task %s, POST %s answered HTTP %d: %s",
			id, round, take.Task, take.Path, take.Status, take.Body)
	}
}

func (s *returnSixRounds) returnLaunched(id string, prior composedWorker, finding report.Receipt, count int) composedWorker {
	t := s.t
	t.Helper()
	old := attestationAttempt(t, s.snapshot("observe-return-of-"+prior.start.Attempt), prior.start.Attempt)
	var next dispatch.WorkflowAttempt
	testwait.WithinPolling(t, returnSixRoundsWait, testwait.Poll, "the first successor after report "+finding.ID, func() bool {
		view := s.snapshot("first-successor-" + finding.ID)
		var found []dispatch.WorkflowAttempt
		for _, a := range view.Attempts {
			if a.Previous == old.ID || a.Previous == finding.Run || slices.Contains(a.Findings, finding.ID) {
				found = append(found, a)
			}
		}
		if len(found) == 0 {
			return false
		}
		if len(found) != 1 || found[0].Previous != old.ID || found[0].TaskKey != old.TaskKey ||
			found[0].TeamRun != old.TeamRun || found[0].FailureRound == "" || !slices.Contains(found[0].Findings, finding.ID) ||
			found[0].Report != nil || found[0].PassStands {
			t.Fatalf("the first successor after %s did not return only %s (%s): %+v", finding.ID, id, old.ID, found)
		}
		next = found[0]
		s.requireReturnCount(view, id, count)
		return true
	})
	w := s.deliveryWithin(prior, id)
	if w.start.Attempt != next.ID || w.start.BindingID == prior.start.BindingID {
		t.Fatalf("the original session received %+v, want first successor %s and a fresh report binding", w.start, next.ID)
	}
	s.observeStart(id, w.start)
	s.requirePrompt(w.start, finding.Summary, finding.ID)
	return w
}

func (s *returnSixRounds) deliveryWithin(worker composedWorker, id string) composedWorker {
	t := s.t
	t.Helper()
	bound := testwait.Bounded(t, returnSixRoundsWait, returnSixRoundsTeardown)
	read := make(chan composedWorkerMessage, 1)
	failed := make(chan error, 1)
	go func() {
		var message composedWorkerMessage
		if err := worker.output.Decode(&message); err != nil {
			failed <- err
			return
		}
		read <- message
	}()
	var message composedWorkerMessage
	select {
	case message = <-read:
	case err := <-failed:
		t.Fatalf("UNKNOWN: worker observation for %s: %v. %s", id, err, worker.printed())
	case <-time.After(bound):
		t.Fatalf("worker session %s received no next launch of %s within %s. %s", worker.start.Session, id, bound, worker.printed())
	}
	start, old := message.Start, worker.start
	if message.Error != "" || start == nil || start.PID != old.PID || start.Session != old.Session || start.Claim != old.Claim ||
		start.Generation != old.Generation || start.Issue != old.Issue || start.Task != old.Task ||
		start.Attempt == old.Attempt || start.Delivery == old.Delivery {
		t.Fatalf("the existing worker session did not get a new delivery for its returned task %s: previous %+v, next %+v (%s)", id, old, start, message.Error)
	}
	start.StartTicks = old.StartTicks
	worker.start, worker.reused = *start, true
	composedCapture(t, s.name+"-reused-start-"+start.Attempt+".json", start)
	return worker
}
