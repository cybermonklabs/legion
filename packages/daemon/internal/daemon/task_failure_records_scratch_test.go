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
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestWorkflowWorkerFailuresSurviveDispatchReplyLoss(t *testing.T) {
	t.Parallel()
	const refusal = "the fixture runtime refused the first start"
	refusedStart := make(chan claim.Token, 1)
	var refused atomic.Bool
	var link *taskFailureLink
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		link = newTaskFailureLink(t, r.dispatch, r.key)
		r.cfg.DispatchURL = link.url
		r.pod = &tasksPod{Runtime: fake.NewRuntime(), rig: r, pods: map[string]string{}, copies: map[string]podCopy{}}
		r.pod.holdEffects(func(_ context.Context, method string, token claim.Token) error {
			slot, _ := token.Slot()
			if method == "Spawn" && slot == "boot-refusal" && refused.CompareAndSwap(false, true) {
				refusedStart <- token
				return errors.New(refusal)
			}
			return nil
		})
		r.tune = func(o *overrides) {
			o.outboxNow = func() time.Time {
				now := time.Now()
				if link.restarted.Load() {
					return now.Add(time.Hour)
				}
				return now
			}
		}
	})
	const wait = 10 * time.Second
	key := func(id string) string { return r.key + "/plan-md#" + id + "@1" }
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#work role="implementer" merges="true" workspace="worktree"}
Implement the change for retrospective review.
:::

:::plan_task{#review role="reviewer" attests=%q}
Review the change.
:::

:::plan_task{#left role="implementer" merges="false" workspace="worktree"}
Work in the left checkout.
:::

:::plan_task{#right role="implementer" merges="false" workspace="worktree"}
Work in the right checkout.
:::

:::plan_task{#broken role="implementer" agent="boot-refusal" merges="false" workspace="worktree"}
Start the worker whose first start fails.
:::

:::plan_task{#cancel role="implementer" merges="false" workspace="worktree"}
Work until the operator stops the process.
:::
`, "dispatch://"+r.key+"/artifact/plan-md#b-work"))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register plan: HTTP %d %s", status, body)
	}
	approveTypedPlan(r)

	budget := func(token claim.Token, end supervise.EndCauseKind, want supervise.Budgets) supervise.Claim {
		t.Helper()
		var c supervise.Claim
		testwait.WithinPolling(t, wait, testwait.Poll, fmt.Sprintf("%s to record %s", token, end), func() bool {
			var err error
			c, _, err = r.st.ReadClaim(t.Context(), token)
			if err != nil {
				t.Fatal(err)
			}
			return c.EndCause.Kind == end
		})
		if c.Budgets != want || c.EndCause.Generation != 1 {
			t.Errorf("%s ended launch %d as %s with budgets %+v, want launch 1 with %+v", token, c.EndCause.Generation, end, c.Budgets, want)
		}
		return c
	}
	broken := testwait.ReceiveWithin(t, wait, "the selected task to request a real runtime start", "the fixture refuses only the named worker's first spawn", refusedStart)
	failed := budget(broken, supervise.EndFailedStart, supervise.Budgets{LaunchFailures: 1})
	if view := readTypedPlan(t, client, r.key); typedPlanSlot(t, view, "broken").Key != key("broken") {
		t.Fatalf("the selected plan did not create %s", key("broken"))
	}
	if !strings.Contains(failed.EndCause.Reason, refusal) {
		t.Errorf("the first start ended for %q, want %q", failed.EndCause.Reason, refusal)
	}
	launches, err := r.st.TaskProcessLaunches(t.Context(), broken, failed.EndCause.Generation)
	if err != nil || len(launches) != 1 || launches[0].Task != key("broken") || launches[0].BindingID == "" {
		t.Fatalf("the failed start did not have one confirmed task binding: %d matching launch rows, error %v", len(launches), err)
	}

	base := r.repo.Head(t, "main")
	work := takeAttestationTask(r, client, "work", claim.RoleImplementer, base, 0)
	branchMatch := briefBranch.FindStringSubmatch(work.message)
	if len(branchMatch) != 2 {
		t.Fatalf("the work prompt names no branch: %q", work.message)
	}
	branch := branchMatch[1]
	head := r.repo.Commit(t, branch, map[string]string{"change.txt": "implemented\n"}, "Implement the change")
	_, pull := attestationPull(r, branch, head, base)
	work.submit(t, client, report.Facts{Summary: "Implemented the change.", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pull}})
	work.worker.endTurn()
	review := takeAttestationTask(r, client, "review", claim.RoleReviewer, head, pull)
	review.submit(t, client, report.Facts{Summary: "Reviewed the change.", Commit: head, Verdict: "pass", Body: "{}"})
	review.worker.endTurn()
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/exit", claim.ExitRequest{
		ClaimToken: review.worker.token, SessionID: review.worker.session, Secret: review.worker.secret,
		Generation: review.saved.ProcessGeneration, Reason: "finished reviewing",
	}, false); status != http.StatusNoContent {
		t.Fatalf("the reviewer's voluntary exit = HTTP %d %s", status, body)
	}
	budget(review.worker.token, supervise.EndVoluntaryExit, supervise.Budgets{})

	cancel := takeAttestationTask(r, client, "cancel", claim.RoleImplementer, base, 0)
	if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(cancel.worker.token)+"/stop", nil, true); status/100 != 2 {
		t.Fatalf("cancel the working process = HTTP %d %s", status, body)
	}
	budget(cancel.worker.token, supervise.EndRequested, supervise.Budgets{})

	retroKey := "generated/retro/1/" + key("work")
	retro := takeAttestationTask(r, client, retroKey, claim.RoleRetro, head, pull)
	left := takeAttestationTask(r, client, "left", claim.RoleImplementer, base, 0)
	right := takeAttestationTask(r, client, "right", claim.RoleImplementer, base, 0)
	if left.worker.token == right.worker.token {
		t.Fatal("left and right used the same worker; this cannot exercise same-role and same-launch deduplication")
	}
	type identity struct {
		Key     string `json:"key"`
		Task    string `json:"task"`
		Kind    string `json:"kind"`
		Role    string `json:"role"`
		Cause   string `json:"cause"`
		Session string `json:"session"`
		Launch  uint64 `json:"launch"`
	}
	want := map[string]identity{
		"":                   {r.key, key("broken"), "start_failed", "implementer", "launch_refused", "", 1},
		left.worker.session:  {r.key, key("left"), "process_lost", "implementer", "died", left.worker.session, 1},
		right.worker.session: {r.key, key("right"), "process_lost", "implementer", "died", right.worker.session, 1},
		retro.worker.session: {r.key, retroKey, "process_lost", "retro", "died", retro.worker.session, 1},
	}
	bindings := map[string]string{
		"":                  launches[0].BindingID,
		left.worker.session: left.saved.BindingID, right.worker.session: right.saved.BindingID, retro.worker.session: retro.saved.BindingID,
	}
	for _, worker := range []attestationTask{left, right, retro} {
		if worker.saved.ProcessGeneration != 1 || worker.start.Launch != 1 {
			t.Fatalf("%s was not doing its first task in its first process: %+v", worker.worker.token, worker.saved)
		}
		loc := *worker.saved.ProcessLocator
		r.rt.ScriptProbeOf(loc.Claim, fake.ProbeResult{Kind: runtime.Gone})
		r.rt.Emit(runtime.Observation{Kind: runtime.Gone, Locator: loc, OutOfMemory: true})
		budget(loc.Claim, supervise.EndProcessLoss, supervise.Budgets{Deaths: 1})
	}

	var first taskFailureResponse
	seen := map[string]bool{}
	for range len(want) {
		got := testwait.ReceiveWithin(t, wait, "the outbox's POST to the mounted Dispatch role-failures route", "the fixture forwards all initial role-failure writes", link.responses)
		expected, ok := want[got.sent.Session]
		sent := identity{r.key, got.sent.Task, got.sent.Kind, got.sent.Role, got.sent.Cause, got.sent.Session, got.sent.Launch}
		if !ok || seen[sent.Session] || sent != expected || got.status != http.StatusCreated {
			t.Errorf("Dispatch received %+v and returned HTTP %d: %s; want one created response for %+v", sent, got.status, got.body, expected)
		}
		if want := bindings[sent.Session]; want == "" || got.sent.TaskBinding != want {
			t.Errorf("failure for %q did not send its saved launch binding", sent.Task)
		}
		seen[sent.Session] = true
		if sent.Session == left.worker.session {
			first = got
		}
	}
	// A 400 is final for the old receiver. Check that the outbox dropped the row rather than leaving a retry.
	if first.status != http.StatusCreated {
		testwait.WithinPolling(t, wait, testwait.Poll, "the refused failure to be dropped", func() bool {
			return outboxRowsOfKind(t, r.st.Pool(), r.key, record.OutboxKindRoleFailure) == 0
		})
		t.Fatalf("no accepted reply to lose (HTTP %d); daemon outbox drops: %v", first.status,
			loggedLines(t, r.logs.String(), "outbox role failure record refused by Dispatch and dropped"))
	}
	var firstID struct {
		Event int64 `json:"event_id"`
	}
	if err := json.Unmarshal([]byte(first.body), &firstID); err != nil || firstID.Event == 0 {
		t.Fatalf("the lost response identifies no event: %s (%v)", first.body, err)
	}
	pool := r.st.Pool()
	var row int64
	testwait.WithinPolling(t, wait, testwait.Poll, "the lost reply to be the only pending failure after the other replies are acknowledged", func() bool {
		err := pool.QueryRow(t.Context(), `select min(id) from outbox where issue = $1 and kind = $2
			having count(*) = 1 and count(*) filter
				(where payload->>'task' = $3 and attempts > 0 and lease_token = '') = 1`,
			r.key, string(record.OutboxKindRoleFailure), key("left")).Scan(&row)
		if errors.Is(err, pgx.ErrNoRows) {
			return false
		}
		if err != nil {
			t.Fatalf("read the remaining role-failure retry: %v", err)
		}
		return row > 0
	})
	old := r.d
	old.stop()
	if count := outboxRowsOfKind(t, pool, r.key, record.OutboxKindRoleFailure); count != 1 {
		t.Fatalf("stopped daemon left %d role-failure rows, want only the accepted request whose reply was lost (row %d)", count, row)
	}
	link.restarted.Store(true)
	rebindHeldPorts(t, &r.cfg)
	r.boot()
	got := testwait.ReceiveWithin(t, wait, "the restarted daemon's retry of the unacknowledged failure", "Dispatch is reachable after the daemon restarts", link.responses)
	var replayID struct {
		Event int64 `json:"event_id"`
	}
	if err := json.Unmarshal([]byte(got.body), &replayID); err != nil || got.status != http.StatusOK || replayID != firstID ||
		got.sent.Task != key("left") || got.sent.TaskBinding != left.saved.BindingID ||
		got.sent.Kind != "process_lost" || got.sent.Launch != 1 || got.sent.Session != left.worker.session {
		t.Fatalf("replay of Dispatch event %d = HTTP %d %s for %+v (%v), want the same event and original failure on HTTP 200", firstID.Event, got.status, got.body, got.sent, err)
	}
	testwait.WithinPolling(t, wait, testwait.Poll, "the acknowledged failure to leave the outbox", func() bool {
		return outboxRowsOfKind(t, pool, r.key, record.OutboxKindRoleFailure) == 0
	})

	var retained []identity
	for after := int64(0); ; {
		page, err := client.EventsPage(t.Context(), r.key, after)
		if err != nil {
			t.Fatal(err)
		}
		for _, raw := range page.Events {
			var event struct {
				ID      int64    `json:"id"`
				Type    string   `json:"type"`
				Payload identity `json:"payload"`
			}
			if err := json.Unmarshal(raw, &event); err != nil {
				t.Fatal(err)
			}
			if event.Type == "issue.role_failed" {
				retained = append(retained, event.Payload)
				if event.Payload.Task == key("left") && event.ID != firstID.Event {
					t.Errorf("restarted daemon added event %d for %s; Dispatch already held %d", event.ID, key("left"), firstID.Event)
				}
			}
		}
		if !page.More {
			break
		}
		if page.Last <= after {
			t.Fatalf("the issue log did not advance past %d", after)
		}
		after = page.Last
	}
	for session, expected := range want {
		if count := len(slices.DeleteFunc(slices.Clone(retained), func(f identity) bool { return f != expected })); count != 1 {
			t.Errorf("Dispatch retained %d matching failures for session %q, want one %+v; got %+v", count, session, expected, retained)
		}
	}
	if len(retained) != len(want) {
		t.Fatalf("Dispatch held %d failures, want %d and none for cancellation or voluntary exit: %+v", len(retained), len(want), retained)
	}
}

type taskFailureResponse struct {
	sent   dispatch.RoleFailure
	status int
	body   string
}

type taskFailureLink struct {
	url       string
	restarted atomic.Bool
	responses chan taskFailureResponse
}

func newTaskFailureLink(t *testing.T, board *scratchDispatch, issue string) *taskFailureLink {
	t.Helper()
	upstream, err := url.Parse(board.base)
	if err != nil {
		t.Fatal(err)
	}
	link := &taskFailureLink{responses: make(chan taskFailureResponse, 8)}
	var lost atomic.Bool
	type sentKey struct{}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	proxy.ModifyResponse = func(resp *http.Response) error {
		sent, ok := resp.Request.Context().Value(sentKey{}).(dispatch.RoleFailure)
		if !ok {
			return nil
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			return err
		}
		resp.Body = io.NopCloser(bytes.NewReader(body))
		select {
		case link.responses <- taskFailureResponse{sent: sent, status: resp.StatusCode, body: string(body)}:
		case <-resp.Request.Context().Done():
			return resp.Request.Context().Err()
		}
		if sent.Task == issue+"/plan-md#left@1" && resp.StatusCode == http.StatusCreated && lost.CompareAndSwap(false, true) {
			return errors.New("Dispatch accepted the failure, but its reply was lost")
		}
		return nil
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && req.URL.Path == "/api/v2/issues/"+issue+"/role-failures" {
			body, err := io.ReadAll(req.Body)
			_ = req.Body.Close()
			_, token, ok := strings.Cut(req.Header.Get("Authorization"), " ")
			if !ok || token == "" {
				t.Error("the failure fixture did not observe the daemon's HTTP credential")
				http.Error(w, "missing test credential", http.StatusBadGateway)
				return
			}
			if bytes.Contains(body, []byte(token)) {
				t.Error("the failure request serialized its HTTP credential")
				http.Error(w, "credential present in test body", http.StatusBadGateway)
				return
			}
			var sent dispatch.RoleFailure
			if err != nil || json.Unmarshal(body, &sent) != nil {
				t.Error("could not read the failure sent by the daemon")
				return
			}
			if sent.Task == issue+"/plan-md#left@1" && lost.Load() && !link.restarted.Load() {
				http.Error(w, "hold retries until the daemon restarts", http.StatusServiceUnavailable)
				return
			}
			req = req.WithContext(context.WithValue(req.Context(), sentKey{}, sent))
			req.Body = io.NopCloser(bytes.NewReader(body))
		}
		proxy.ServeHTTP(w, req)
	}))
	t.Cleanup(server.Close)
	link.url = server.URL
	board.acceptProofsAt(link.url)
	return link
}
