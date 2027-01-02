package daemon

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/cipherclient"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestEngineFailureRecoveryThroughAnOutage(t *testing.T) {
	t.Parallel()
	r := newArchitectFailureScenario(t)
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(r.logs.String())
		}
	})
	oldParent := createBlockersIssue(t, r.board.base, r.cfg.Project, "Old parent", r.root, nil)
	newParent := createBlockersIssue(t, r.board.base, r.cfg.Project, "New parent", r.root, nil)
	unrelated := createBlockersIssue(t, r.board.base, r.cfg.Project, "Unrelated work", newParent, nil)
	child := createBlockersIssue(t, r.board.base, r.cfg.Project, "Child needing recovery", oldParent, nil)
	for _, key := range []string{r.root, oldParent, newParent, child, unrelated} {
		dispatchCallAs(t, r.board.base, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{"status": "todo"}, nil, asPerson)
	}

	r.cfg.AdmissionCap = 8
	r.holdController("ses-outage-controller")
	var holdChildNotice atomic.Bool
	var queue *taskIssueQueue
	tune := func(o *overrides) {
		o.githubAPI = r.board.github
		o.outboxNow = func() time.Time { return r.clock.Now().Add(time.Minute) }
		o.taskQueue = func(q *taskIssueQueue) { queue = q }
		o.holdOutbox = func(row record.OutboxRow) bool {
			if row.Issue != child || row.Kind != record.OutboxKindNotice {
				return false
			}
			var notice record.Notice
			return holdChildNotice.Load() && json.Unmarshal(row.Payload, &notice) == nil && record.LaunchesFailing(notice)
		}
	}
	r.boot(tune)
	rootToken := r.token(r.root, claim.RoleArchitect)
	rootShim, rootRegistered := r.connect(r.launch(rootToken, 1), "ses-outage-root", api.DaemonAPIVersion())
	start := rootShim.prompt()
	rootShim.send(shimwire.Response{ID: start.ID, Command: shimwire.TypePrompt, Success: true})
	oldToken := r.token(oldParent, claim.RoleArchitect)
	r.connect(r.launch(oldToken, 1), "ses-outage-old-parent", api.DaemonAPIVersion())
	newToken := r.token(newParent, claim.RoleArchitect)
	r.connect(r.launch(newToken, 1), "ses-outage-new-parent", api.DaemonAPIVersion())
	childToken := r.token(child, claim.RoleArchitect)
	_, childRegistered := r.connect(r.launch(childToken, 1), "ses-outage-child", api.DaemonAPIVersion())
	unrelatedToken := r.token(unrelated, claim.RoleArchitect)
	r.connect(r.launch(unrelatedToken, 1), "ses-outage-unrelated", api.DaemonAPIVersion())
	worker := r.token(newParent, claim.RoleImplementer)
	if status, body := r.start(claim.RoleImplementer, newParent, "Run the requested change."); status != http.StatusCreated && status != http.StatusAccepted {
		t.Fatalf("start the worker of %s = %d %s", newParent, status, body)
	}
	_, workerRegistered := r.connect(r.launch(worker, 1), "ses-outage-worker", api.DaemonAPIVersion())

	for _, run := range []struct {
		token      claim.Token
		session    string
		registered claim.RegisterResponse
	}{
		{worker, "ses-outage-worker", workerRegistered},
		{childToken, "ses-outage-child", childRegistered},
		{rootToken, "ses-outage-root", rootRegistered},
	} {
		for sequence := uint64(1); sequence <= 6; sequence++ {
			status, body := r.daemon.request(http.MethodPost, "/legion/v1/claims/turn-outcome", claim.TurnOutcomeRequest{
				ClaimToken: run.token, SessionID: run.session, Secret: run.registered.Secret, Generation: run.registered.Generation,
				Sequence: sequence, Outcome: claim.TurnRefused, Message: "529 overloaded_error: Overloaded", HTTPStatus: 529, Unprompted: true,
			}, false)
			if status != http.StatusOK {
				t.Fatalf("deliver provider failure %d for %s = %d %s", sequence, run.token, status, body)
			}
		}
	}
	waitArchitectScenario(t, "the provider failure notices to reach their recipients", func() bool {
		return len(outageNotices(r, record.ProviderErrorsNotice, child)) > 0 &&
			len(outageNotices(r, record.ProviderErrorsNotice, newParent)) > 0
	})
	for _, issue := range []string{child, newParent} {
		route := newToken
		if issue == child {
			route = oldToken
		}
		for _, notice := range outageNotices(r, record.ProviderErrorsNotice, issue) {
			if notice.Topic == notify.RoleTopicPrefix+string(r.controller) {
				t.Errorf("the outage queued a controller_notice row for %s that its recipient received, want issue notices alone: no notice of the outage goes to the controller", issue)
			} else if notice.Topic != notify.RoleTopicPrefix+string(route) {
				t.Errorf("the outage notice for %s reached %s, want only the responsible architect %s", issue, notice.Topic, route)
			}
		}
	}
	if notices := outageNotices(r, record.ProviderErrorsNotice, r.root); len(notices) != 0 {
		t.Fatalf("the root provider errors emitted an aggregate notice: %+v", notices)
	}

	const outage = "the shared model provider stopped answering"
	rootShim.send(shimwire.AgentStart{DeliveryID: start.DeliveryID})
	waitArchitectScenario(t, "the original root's turn to start", func() bool {
		return r.stored(rootToken).State == supervise.StateWorking
	})
	holdChildNotice.Store(true)
	for _, token := range []claim.Token{rootToken, childToken, worker} {
		r.runtime.fail(token, outage)
		r.exit(token)
	}
	for _, token := range []claim.Token{rootToken, childToken, worker} {
		advanceOutageLaunches(t, r, token, 4)
	}
	for _, token := range []claim.Token{rootToken, childToken} {
		advanceOutageLaunches(t, r, token, 5)
		attempts := r.runtime.launches(token)
		if got := attempts[4].At.Sub(attempts[1].At); got < time.Hour {
			t.Fatalf("%s launched beyond its former limit after %s, want at least one capped hour since its first failed start", token, got)
		}
	}

	waitArchitectScenario(t, "the child's first remedy to be durable before restart", func() bool {
		return pendingOutageFailures(t, r, child) > 0 && pendingOutageFailures(t, r, r.root) > 0
	})
	r.exit(oldToken)
	r.restart(tune)
	const replacement = "ses-outage-restarted-parent"
	advanceOutageLaunches(t, r, oldToken, 2)
	r.connect(r.launch(oldToken, 2), replacement, api.DaemonAPIVersion())
	holdChildNotice.Store(false)
	waitArchitectScenario(t, "the restarted parent to take the child's open remedy", func() bool {
		return len(outageNotices(r, "worker-died", child)) == 1
	})
	wantOutageRecipient(t, r, child, oldToken, 1)

	holdChildNotice.Store(true)
	for _, token := range []claim.Token{rootToken, childToken} {
		advanceOutageLaunches(t, r, token, 7)
	}
	if c := r.stored(worker); c.State != supervise.StateExhausted || len(r.runtime.launches(worker)) != 4 {
		t.Fatalf("worker exhausted after %d attempts with state %s, want three refused starts and a stopped budget", len(r.runtime.launches(worker))-1, c.State)
	}
	for _, row := range []struct {
		issue    string
		role     claim.Role
		attempts int
	}{
		{r.root, claim.RoleArchitect, 6},
		{child, claim.RoleArchitect, 6},
		{newParent, claim.RoleImplementer, 3},
	} {
		waitArchitectScenario(t, "Dispatch to publish the failed starts of "+row.issue, func() bool {
			return len(outageFailures(t, r, row.issue, row.role)) >= row.attempts
		})
		if failures := outageFailures(t, r, row.issue, row.role); slices.ContainsFunc(failures, func(f dispatch.RoleFailure) bool {
			return f.Kind != "start_failed" || f.Cause != string(supervise.CauseLaunchRefused) || f.Detail != outage
		}) {
			t.Fatalf("Dispatch recorded failures %+v for %s, want the actual refused starts during the outage", failures, row.issue)
		}
	}
	wantOutageRecipient(t, r, newParent, newToken, 1)

	rootAlert := func() []listenerPublish {
		return slices.DeleteFunc(r.controllerNotices(), func(p listenerPublish) bool {
			return p.Message != "worker-died on "+r.root
		})
	}
	testwait.Holds(3*time.Second, 20*time.Millisecond, func() bool {
		return len(rootAlert()) != 0 && controllerNoticesOf(t, r.pool, r.root) == 0
	})
	beforeRecovery := rootAlert()
	if len(beforeRecovery) != 1 {
		t.Errorf("the controller received %d root start notices, want one", len(beforeRecovery))
	}
	for _, alert := range beforeRecovery {
		var payload record.ControllerNotice
		if err := json.Unmarshal([]byte(alert.Payload), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Kind != "worker-died" || payload.Role != claim.RoleArchitect || payload.Failure != nil ||
			!strings.Contains(payload.Reason, outage) {
			t.Fatalf("the controller received %+v, want an architect start alert without the issue's failure payload", payload)
		}
	}

	saved := outageFailures(t, r, r.root, claim.RoleArchitect)[0]
	nextRoot := len(r.runtime.launches(rootToken)) + 1
	r.runtime.fail(rootToken, "")
	advanceOutageLaunches(t, r, rootToken, nextRoot)
	r.connect(r.launch(rootToken, nextRoot), "ses-outage-recovered-root", api.DaemonAPIVersion())
	waitArchitectScenario(t, "the recovered root to receive its saved launch failure", func() bool {
		return len(outageNotices(r, "worker-died", r.root)) > len(rootAlert())
	})
	for _, notice := range outageNotices(r, "worker-died", r.root) {
		if notice.Topic == notify.RoleTopicPrefix+string(r.controller) {
			continue
		}
		var payload record.Notice
		if err := json.Unmarshal([]byte(notice.Payload), &payload); err != nil {
			t.Fatal(err)
		}
		if notice.Topic != notify.RoleTopicPrefix+string(rootToken) || !record.LaunchesFailing(payload) ||
			payload.Failure.Cause != saved.Cause || payload.Failure.StartFailure != saved.Detail {
			t.Fatalf("the recovered root received %+v at %s, want its recorded failure %+v", payload, notice.Topic, saved)
		}
	}
	if after := rootAlert(); !slices.Equal(beforeRecovery, after) {
		t.Fatalf("the controller's root notice changed after recovery: before %+v, after %+v", beforeRecovery, after)
	}

	waitArchitectScenario(t, "the next child remedy to be open before reparenting", func() bool {
		return pendingOutageFailures(t, r, child) > 0
	})
	oldDeliveries := outageNotices(r, "worker-died", child)
	var moved scratchIssue
	dispatchCallAs(t, r.board.base, http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"parent": newParent}, &moved, asPerson)
	if moved.Parent == nil || *moved.Parent != newParent {
		t.Fatalf("Dispatch returned parent %v after the move, want %s", moved.Parent, newParent)
	}
	if err := queue.reconcile(t.Context(), intake.IssueHint{Issue: child, Revision: moved.LastSeq, Reload: true}); err != nil {
		t.Fatalf("read the child from Dispatch after it moved: %v", err)
	}
	requireOutageParentCannotClose(t, r, replacement, child, unrelated)
	holdChildNotice.Store(false)
	waitArchitectScenario(t, "the moved child's remedy to reach an architect", func() bool {
		return len(outageNotices(r, "worker-died", child)) > len(oldDeliveries)
	})
	for _, notice := range outageNotices(r, "worker-died", child)[len(oldDeliveries):] {
		if notice.Topic != notify.RoleTopicPrefix+string(newToken) {
			t.Fatalf("the moved child's remedy reached %s, want the current parent alone, %s", notice.Topic, newToken)
		}
	}

	holdChildNotice.Store(true)
	advanceOutageLaunches(t, r, childToken, 10)
	waitArchitectScenario(t, "one more remedy to wait while the child is still failing", func() bool {
		return pendingOutageFailures(t, r, child) > 0
	})
	lastDelivery := len(outageNotices(r, "worker-died", child))
	nextChild := len(r.runtime.launches(childToken)) + 1
	r.runtime.fail(childToken, "")
	advanceOutageLaunches(t, r, childToken, nextChild)
	r.connect(r.launch(childToken, nextChild), "ses-outage-recovered-child", api.DaemonAPIVersion())
	holdChildNotice.Store(false)
	waitArchitectScenario(t, "the child's recovery to retire its unused remedy", func() bool {
		return pendingOutageFailures(t, r, child) == 0
	})
	if after := outageNotices(r, "worker-died", child); len(after) != lastDelivery {
		t.Fatalf("the recovered child's invalidated failure delivered again: %+v", after[lastDelivery:])
	}

	r.runtime.fail(rootToken, outage)
	r.exit(rootToken)
	advanceOutageLaunches(t, r, rootToken, nextRoot+1)
	beforeStop := len(r.runtime.launches(rootToken))
	if status, body := r.daemon.request(http.MethodPost, "/legion/v1/operator/claims/"+string(rootToken)+"/stop", nil, true); status != http.StatusOK {
		t.Fatalf("stop the root claim while its launcher fails = %d %s", status, body)
	}
	r.clock.advance(3 * time.Hour)
	if !testwait.Holds(500*time.Millisecond, 20*time.Millisecond, func() bool {
		return len(r.runtime.launches(rootToken)) > beforeStop
	}) && r.stored(rootToken).StopHolds() {
		return
	}
	t.Fatalf("the stopped root recorded %d launches after the cap, want %d and its stop still held", len(r.runtime.launches(rootToken)), beforeStop)
}

func advanceOutageLaunches(t *testing.T, r *architectFailureScenario, token claim.Token, want int) {
	t.Helper()
	waitArchitectScenario(t, "the launch attempt of "+string(token), func() bool {
		if len(r.runtime.launches(token)) >= want {
			return true
		}
		if machine, found := r.supervisor.Machine(token); found {
			if c := machine.Published(); supervise.IsGone(c.State) && c.Role == claim.RoleArchitect {
				t.Fatalf("the claim is exhausted over %s, want launching with no process while it waits out the hour", token)
			} else if machine.LaunchParkedAt(c.Generation) {
				r.clock.fireNext()
			}
		}
		return len(r.runtime.launches(token)) >= want
	})
}

func outageNotices(r *architectFailureScenario, kind record.NoticeKind, issue string) []listenerPublish {
	accepted, _ := r.allNotices()
	return slices.DeleteFunc(accepted, func(published listenerPublish) bool {
		return published.Message != string(kind)+" on "+issue
	})
}

func outageFailures(t *testing.T, r *architectFailureScenario, issue string, role claim.Role) []dispatch.RoleFailure {
	t.Helper()
	var failures []dispatch.RoleFailure
	for _, event := range scratchEventsOf(t, r.board.base, issue) {
		if event.Type != "issue.role_failed" {
			continue
		}
		var failure dispatch.RoleFailure
		if err := json.Unmarshal(event.Payload, &failure); err != nil {
			t.Fatalf("decode the failure of %s at %d: %v", issue, event.Seq, err)
		}
		if failure.Role == string(role) && strings.EqualFold(failure.Kind, "start_failed") {
			failures = append(failures, failure)
		}
	}
	return failures
}

func pendingOutageFailures(t *testing.T, r *architectFailureScenario, issue string) int {
	t.Helper()
	var count int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from outbox where issue=$1 and kind=$2
		and payload->'failure'->>'detail'=$3`, issue, record.OutboxKindNotice, record.ArchitectLaunchesFailing).Scan(&count); err != nil {
		t.Fatalf("read the open failure remedies of %s: %v", issue, err)
	}
	return count
}

func wantOutageRecipient(t *testing.T, r *architectFailureScenario, issue string, recipient claim.Token, count int) {
	t.Helper()
	waitArchitectScenario(t, "delivery of the local failure of "+issue, func() bool {
		return len(outageNotices(r, "worker-died", issue)) >= count
	})
	got := outageNotices(r, "worker-died", issue)
	if len(got) != count || slices.ContainsFunc(got, func(p listenerPublish) bool {
		return p.Topic != notify.RoleTopicPrefix+string(recipient)
	}) {
		t.Fatalf("the failure of %s reached %+v, want %d messages to %s alone", issue, got, count, recipient)
	}
}

func requireOutageParentCannotClose(t *testing.T, r *architectFailureScenario, former, child, unrelated string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	token := sharedScratchBroker().mint(former, r.cfg.Project, false, keyThumbprint(t, key))
	credential := func(req *http.Request) { req.Header.Set("Authorization", "DPoP "+token) }
	for _, issue := range []string{child, unrelated} {
		before := scratchIssueOf(t, r.board.base, issue)
		beforeClaim := r.stored(r.token(issue, claim.RoleArchitect))
		status, answer := dispatchAnswerWithClient(t, client, r.board.base, http.MethodPost, "/api/v2/issues/"+issue+"/close",
			map[string]any{"request_id": uuid.NewString(), "expected_revision": before.LastSeq, "reason": "Stop the work after repeated failed starts."}, credential)
		if status != http.StatusForbidden || !strings.Contains(string(answer), "CLOSE_CALLER_FORBIDDEN") {
			t.Fatalf("the former parent stopped work it no longer owned: Dispatch answered %d %s for %s, want 403 CLOSE_CALLER_FORBIDDEN", status, answer, issue)
		}
		after := scratchIssueOf(t, r.board.base, issue)
		afterClaim := r.stored(beforeClaim.Token)
		if after.Status != before.Status || afterClaim.StopHolds() != beforeClaim.StopHolds() || afterClaim.Generation != beforeClaim.Generation {
			t.Fatalf("the former parent's refused stop changed %s from %s to %s, or changed its running claim", issue, before.Status, after.Status)
		}
	}
}
