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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cipherclient"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestEngineFailureRecoveryThroughAnOutage(t *testing.T) {
	t.Parallel()
	const (
		rootSession      = "ses-outage-root"
		oldParentSession = "ses-outage-old-parent"
		childSession     = "ses-outage-child"
		workerSession    = "ses-outage-worker"
	)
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
	racingChild := createBlockersIssue(t, r.board.base, r.cfg.Project, "Child moved while its first notice opens", oldParent, nil)
	dispatchCallAs(t, r.board.base, http.MethodPatch, "/api/v1/issues/"+r.root, map[string]string{"status": "todo"}, nil, asPerson)

	r.cfg.AdmissionCap = 8
	r.holdController("ses-outage-controller")
	var holdChildNotice atomic.Bool
	var releasedChildNotice atomic.Int64
	initialClock := r.clock.Now()
	noticeOpening := &outageNoticeOpening{issue: racingChild, reached: make(chan struct{}), release: make(chan struct{})}
	releaseOpening := sync.OnceFunc(func() { close(noticeOpening.release) })
	defer releaseOpening()
	var queue *taskIssueQueue
	tune := func(o *overrides) {
		o.outboxNow = func() time.Time {
			return time.Now().Add(r.clock.Now().Sub(initialClock))
		}
		o.taskQueue = func(q *taskIssueQueue) { queue = q }
		o.storeTracer = noticeOpening
		o.holdOutbox = func(row record.OutboxRow) bool {
			if row.Issue != child && row.Issue != racingChild || row.Kind != record.OutboxKindNotice {
				return false
			}
			var notice record.Notice
			return holdChildNotice.Load() && row.ID != releasedChildNotice.Load() &&
				json.Unmarshal(row.Payload, &notice) == nil && record.LaunchesFailing(notice)
		}
	}
	r.boot(tune)
	rootToken := r.token(r.root, claim.RoleArchitect)
	rootShim, rootRegistered := r.connect(r.launch(rootToken, 1), rootSession, api.DaemonAPIVersion())
	start := outagePrompt(rootShim)
	rootShim.send(shimwire.Response{ID: start.ID, Command: shimwire.TypePrompt, Success: true})
	serveOutageShim(rootShim)
	childArchitect := func(issue, session string) (*shim, claim.RegisterResponse) {
		t.Helper()
		var updated scratchIssue
		dispatchCallAs(t, r.board.base, http.MethodPatch, "/api/v1/issues/"+issue, map[string]string{"status": "todo"}, &updated, asPerson)
		if err := queue.reconcile(t.Context(), intake.IssueHint{Issue: issue, Revision: updated.LastSeq, Reload: true}); err != nil {
			t.Fatalf("read %s after putting it on the admission list: %v", issue, err)
		}
		return r.connect(r.launch(r.token(issue, claim.RoleArchitect), 1), session, api.DaemonAPIVersion())
	}
	oldToken := r.token(oldParent, claim.RoleArchitect)
	oldShim, _ := childArchitect(oldParent, oldParentSession)
	serveOutageShim(oldShim)
	newToken := r.token(newParent, claim.RoleArchitect)
	newShim, _ := childArchitect(newParent, "ses-outage-new-parent")
	serveOutageShim(newShim)
	childToken := r.token(child, claim.RoleArchitect)
	childShim, childRegistered := childArchitect(child, childSession)
	serveOutageShim(childShim)
	unrelatedShim, _ := childArchitect(unrelated, "ses-outage-unrelated")
	serveOutageShim(unrelatedShim)
	racingToken := r.token(racingChild, claim.RoleArchitect)
	racingShim, _ := childArchitect(racingChild, "ses-outage-racing-child")
	serveOutageShim(racingShim)
	if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, newParent)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("the daemon has no record for %s", newParent)
		}
		_, err = seedIssueAt(ctx, tx, records, *issue, phase.Planning)
		return err
	}); err != nil {
		t.Fatalf("stand the worker's issue at planning: %v", err)
	}
	worker := r.token(newParent, claim.RolePlanner)
	if status, body := r.daemon.request(http.MethodPost, "/legion/v1/operator/claims", api.SpawnRequest{
		Tree: r.root, Issue: newParent, Role: claim.RolePlanner, Task: "Prepare the requested plan.",
	}, true); status != http.StatusCreated && status != http.StatusAccepted {
		t.Fatalf("start the worker of %s = %d %s", newParent, status, body)
	}
	workerShim, workerRegistered := r.connect(r.launch(worker, 1), workerSession, api.DaemonAPIVersion())
	serveOutageShim(workerShim)

	for _, run := range []struct {
		token      claim.Token
		session    string
		registered claim.RegisterResponse
	}{
		{worker, workerSession, workerRegistered},
		{childToken, childSession, childRegistered},
		{rootToken, rootSession, rootRegistered},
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
	const lostRoot = "the provider outage ended the root's original process"
	rootShim.send(shimwire.AgentStart{DeliveryID: start.DeliveryID})
	waitArchitectScenario(t, "the original root's turn to start", func() bool {
		return r.stored(rootToken).State == supervise.StateWorking
	})
	r.clock.advance(time.Second)
	holdChildNotice.Store(true)
	for _, token := range []claim.Token{rootToken, childToken, worker} {
		r.runtime.fail(token, outage)
		if token == rootToken {
			position := r.stored(token).Locator
			if position == nil {
				t.Fatalf("the original root has no process to interrupt")
			}
			r.listener.mu.Lock()
			delete(r.listener.holders, string(token))
			r.listener.mu.Unlock()
			r.runtime.Emit(runtime.Observation{Locator: *position, Kind: runtime.Gone, At: r.clock.Now(), Detail: lostRoot})
		} else {
			r.exit(token)
		}
	}
	advanceOutageLaunches(t, r, worker, 3)
	for _, token := range []claim.Token{rootToken, childToken} {
		advanceOutageLaunches(t, r, token, 5)
		attempts := r.runtime.launches(token)
		if got := attempts[4].At.Sub(attempts[1].At); got < time.Hour {
			t.Fatalf("%s launched beyond its former limit after %s, want at least one capped hour since its first failed start", token, got)
		}
	}

	waitArchitectScenario(t, "the child's first remedy to be durable before restart", func() bool {
		return len(pendingOutageFailures(t, r, child)) > 0 && len(pendingOutageFailures(t, r, r.root)) > 0
	})
	firstChildNotice := pendingOutageFailures(t, r, child)[0]
	r.restart(tune)
	r.exit(oldToken)
	advanceOutageLaunches(t, r, oldToken, 2)
	restarted, _ := r.connect(r.launch(oldToken, 2), oldParentSession, api.DaemonAPIVersion())
	serveOutageShim(restarted)
	releasedChildNotice.Store(firstChildNotice)
	wantOutageRecipient(t, r, child, oldToken, 1)

	for _, token := range []claim.Token{rootToken, childToken} {
		advanceOutageLaunches(t, r, token, 7)
	}
	if c := r.stored(worker); c.State != supervise.StateExhausted || len(r.runtime.launches(worker)) != 3 {
		t.Fatalf("worker exhausted after %d attempts with state %s, want two refused starts and a stopped budget after the process loss", len(r.runtime.launches(worker))-1, c.State)
	}
	for _, row := range []struct {
		issue    string
		role     claim.Role
		session  string
		attempts int
	}{
		{r.root, claim.RoleArchitect, rootSession, 6},
		{child, claim.RoleArchitect, childSession, 6},
		{newParent, claim.RolePlanner, workerSession, 2},
	} {
		waitArchitectScenario(t, "Dispatch to publish the failed starts of "+row.issue, func() bool {
			return len(outageFailures(t, r, row.issue, row.role, row.session)) >= row.attempts
		})
		if failures := outageFailures(t, r, row.issue, row.role, row.session); slices.ContainsFunc(failures, func(f dispatch.RoleFailure) bool {
			return f.Cause != string(supervise.CauseLaunchRefused) || f.Detail != outage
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
	waitArchitectScenario(t, "the controller's root notice to leave the outbox", func() bool {
		return controllerNoticesOf(t, r.pool, r.root) == 0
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

	saved := outageFailures(t, r, r.root, claim.RoleArchitect, rootSession)[0]
	predecessor := r.stored(rootToken).EndedWork
	if !strings.Contains(predecessor.Cause, lostRoot) || !predecessor.TaskTurn {
		t.Fatalf("the daemon's predecessor record %+v lacks the interruption of the root's first task", predecessor)
	}
	nextRoot := len(r.runtime.launches(rootToken)) + 1
	r.runtime.fail(rootToken, "")
	advanceOutageLaunches(t, r, rootToken, nextRoot)
	recovered, _ := r.connect(r.launch(rootToken, nextRoot), rootSession, api.DaemonAPIVersion())
	prompt := outagePrompt(recovered)
	if prompt.DeliveryID != start.DeliveryID || !strings.Contains(prompt.Message, predecessor.Cause) {
		t.Fatalf("the recovered root's actual input = %+v, want its original task %s with the recorded cause %q", prompt, start.DeliveryID, predecessor.Cause)
	}
	recovered.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
	serveOutageShim(recovered)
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
		return len(pendingOutageFailures(t, r, child)) > 0
	})
	closeAsOldParent := outageCloseCaller(t, r, oldParentSession)
	atOldParent := scratchIssueOf(t, r.board.base, child)
	if status, answer := closeAsOldParent(child, atOldParent.LastSeq-1); status != http.StatusConflict ||
		!strings.Contains(string(answer), "CLOSE_REVISION_STALE") {
		t.Fatalf("the current parent's close with a stale revision answered %d %s, want authorization followed by CLOSE_REVISION_STALE", status, answer)
	}
	oldDeliveries := outageNotices(r, "worker-died", child)
	move := moveOutageChild(t, r, child, newParent)
	readMovedOutageChild(t, r, queue, move, newParent)
	requireOutageParentCannotClose(t, r, closeAsOldParent, child, unrelated)
	holdChildNotice.Store(false)
	waitArchitectScenario(t, "the moved child's pending remedies to reach the current parent", func() bool {
		return len(pendingOutageFailures(t, r, child)) == 0 &&
			len(outageNotices(r, "worker-died", child)) > len(oldDeliveries)
	})
	for _, notice := range outageNotices(r, "worker-died", child)[len(oldDeliveries):] {
		if notice.Topic != notify.RoleTopicPrefix+string(newToken) {
			t.Fatalf("the moved child's remedy reached %s, want the current parent alone, %s", notice.Topic, newToken)
		}
	}

	holdChildNotice.Store(true)
	driveOutageRetries(t, r, childToken, "another failure remedy to wait before the child recovers", func() bool {
		return len(pendingOutageFailures(t, r, child)) > 0
	})
	lastDelivery := len(outageNotices(r, "worker-died", child))
	nextChild := len(r.runtime.launches(childToken)) + 1
	r.runtime.fail(childToken, "")
	advanceOutageLaunches(t, r, childToken, nextChild)
	recoveredChild, _ := r.connect(r.launch(childToken, nextChild), childSession, api.DaemonAPIVersion())
	serveOutageShim(recoveredChild)
	holdChildNotice.Store(false)
	waitArchitectScenario(t, "the child's recovery to retire its unused remedy", func() bool {
		return len(pendingOutageFailures(t, r, child)) == 0
	})
	if after := outageNotices(r, "worker-died", child); len(after) != lastDelivery {
		t.Fatalf("the recovered child's invalidated failure delivered again: %+v", after[lastDelivery:])
	}
	holdChildNotice.Store(true)
	r.runtime.fail(racingToken, outage)
	r.exit(racingToken)
	driveOutageRetries(t, r, racingToken, "the first repeated-failure notice to reach its actual insert", func() bool {
		select {
		case <-noticeOpening.reached:
			return true
		default:
			return false
		}
	})
	if count := len(pendingOutageFailures(t, r, racingChild)); count != 0 {
		t.Fatalf("the first notice already opened before the move: %d rows", count)
	}
	racedMove := moveOutageChild(t, r, racingChild, newParent)
	releaseOpening()
	waitArchitectScenario(t, "the raced notice to commit after reparenting", func() bool {
		return len(pendingOutageFailures(t, r, racingChild)) == 1
	})
	readMovedOutageChild(t, r, queue, racedMove, newParent)
	holdChildNotice.Store(false)
	wantOutageRecipient(t, r, racingChild, newToken, 1)

	r.runtime.fail(rootToken, outage)
	r.exit(rootToken)
	advanceOutageLaunches(t, r, rootToken, nextRoot+1)
	beforeStop := len(r.runtime.launches(rootToken))
	if status, body := r.daemon.request(http.MethodPost, "/legion/v1/operator/claims/"+string(rootToken)+"/stop", nil, true); status != http.StatusOK {
		t.Fatalf("stop the root claim while its launcher fails = %d %s", status, body)
	}
	r.clock.advance(3 * time.Hour)
	if testwait.Holds(500*time.Millisecond, 20*time.Millisecond, func() bool {
		return len(r.runtime.launches(rootToken)) > beforeStop
	}) || !r.stored(rootToken).StopHolds() {
		t.Fatalf("the stopped root recorded %d launches after the cap, want %d and its stop still held", len(r.runtime.launches(rootToken)), beforeStop)
	}
}

func advanceOutageLaunches(t *testing.T, r *architectFailureScenario, token claim.Token, want int) {
	t.Helper()
	driveOutageRetries(t, r, token, fmt.Sprintf("launch attempt %d of %s", want, token), func() bool {
		return len(r.runtime.launches(token)) >= want
	})
}

func driveOutageRetries(t *testing.T, r *architectFailureScenario, token claim.Token, until string, ready func() bool) {
	t.Helper()
	waitArchitectScenario(t, until, func() bool {
		if ready() {
			return true
		}
		machine, found := r.supervisor.Machine(token)
		var c supervise.Claim
		if found {
			c = machine.Published()
		} else {
			c = r.stored(token)
		}
		if supervise.IsGone(c.State) && c.Role == claim.RoleArchitect {
			t.Fatalf("the claim is exhausted over %s, want launching with no process while it waits out the hour", token)
		}
		if found && machine.LaunchParkedAt(c.Generation) {
			r.clock.fireNext()
		}
		return ready()
	})
}

func outageNotices(r *architectFailureScenario, kind record.NoticeKind, issue string) []listenerPublish {
	accepted, _ := r.allNotices()
	return slices.DeleteFunc(accepted, func(published listenerPublish) bool {
		return published.Message != string(kind)+" on "+issue
	})
}

func outageFailures(t *testing.T, r *architectFailureScenario, issue string, role claim.Role, session string) []dispatch.RoleFailure {
	t.Helper()
	events, err := r.client.EventsAfter(t.Context(), issue, 0)
	if err != nil {
		t.Fatalf("read the Dispatch timeline of %s: %v", issue, err)
	}
	var failures []dispatch.RoleFailure
	for _, raw := range events {
		var event scratchEvent
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatalf("decode an event of %s: %v", issue, err)
		}
		if event.Type != "issue.role_failed" {
			continue
		}
		var failure dispatch.RoleFailure
		if err := json.Unmarshal(event.Payload, &failure); err != nil {
			t.Fatalf("decode the failure of %s at %d: %v", issue, event.Seq, err)
		}
		if failure.Role == string(role) && failure.Session == session && failure.Kind == "start_failed" {
			failures = append(failures, failure)
		}
	}
	return failures
}

func pendingOutageFailures(t *testing.T, r *architectFailureScenario, issue string) []int64 {
	t.Helper()
	rows, err := r.pool.Query(t.Context(), `select id from outbox where issue=$1 and kind=$2
		and payload->'failure'->>'detail'=$3 order by id`, issue, record.OutboxKindNotice, record.ArchitectLaunchesFailing)
	if err != nil {
		t.Fatalf("read the open failure remedies of %s: %v", issue, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("read the open failure remedy IDs of %s: %v", issue, err)
	}
	return ids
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

func outageCloseCaller(t *testing.T, r *architectFailureScenario, session string) func(string, int64) (int, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	token := sharedScratchBroker().mint(session, r.cfg.Project, false, keyThumbprint(t, key))
	credential := func(req *http.Request) { req.Header.Set("Authorization", "DPoP "+token) }
	return func(issue string, revision int64) (int, []byte) {
		return dispatchAnswerWithClient(t, client, r.board.base, http.MethodPost, "/api/v2/issues/"+issue+"/close",
			map[string]any{"request_id": uuid.NewString(), "expected_revision": revision, "reason": "Stop the work after repeated failed starts."}, credential)
	}
}

func requireOutageParentCannotClose(t *testing.T, r *architectFailureScenario, closeAsFormer func(string, int64) (int, []byte), child, unrelated string) {
	t.Helper()
	for _, issue := range []string{child, unrelated} {
		before := scratchIssueOf(t, r.board.base, issue)
		beforeClaim := r.stored(r.token(issue, claim.RoleArchitect))
		flows := outageOpenFlows(t, r, issue)
		status, answer := closeAsFormer(issue, before.LastSeq)
		if status != http.StatusForbidden || !strings.Contains(string(answer), "CLOSE_CALLER_FORBIDDEN") {
			t.Fatalf("the former parent stopped work it no longer owned: Dispatch answered %d %s for %s, want 403 CLOSE_CALLER_FORBIDDEN", status, answer, issue)
		}
		after := scratchIssueOf(t, r.board.base, issue)
		afterClaim := r.stored(beforeClaim.Token)
		if after.Status != before.Status ||
			afterClaim.StopHolds() != beforeClaim.StopHolds() || afterClaim.Generation != beforeClaim.Generation ||
			outageOpenFlows(t, r, issue) != flows {
			t.Fatalf("the former parent's refused stop changed the issue, claim, or open flow of %s", issue)
		}
	}
}

func outageOpenFlows(t *testing.T, r *architectFailureScenario, issue string) int {
	t.Helper()
	var open int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from flow_runs where issue = $1 and ended_at is null`, issue).Scan(&open); err != nil {
		t.Fatalf("read the open flow runs of %s: %v", issue, err)
	}
	return open
}

func outagePrompt(sh *shim) shimwire.Prompt {
	sh.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		switch frame := sh.nextBefore(deadline).(type) {
		case shimwire.NegotiateProtocol:
			sh.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			sh.answerState(frame.ID, sh.inTurn.Load())
		case shimwire.Prompt:
			return frame
		default:
			sh.t.Fatalf("the launcher received %#v before its prompt", frame)
		}
	}
}

func serveOutageShim(sh *shim) {
	sh.t.Helper()
	sh.serve(func() {
		for {
			line, err := sh.lines.ReadBytes('\n')
			if err != nil {
				return
			}
			frame, err := shimwire.Decode(line)
			if err != nil {
				sh.t.Errorf("decode a command to the outage launcher: %v", err)
				return
			}
			var reply shimwire.Response
			switch cmd := frame.(type) {
			case shimwire.GetState:
				data, _ := json.Marshal(shimwire.StateData{IsStreaming: new(sh.inTurn.Load())})
				reply = shimwire.Response{ID: cmd.ID, Command: cmd.FrameType(), Success: true, Data: data}
			case shimwire.NegotiateProtocol:
				reply = shimwire.Response{ID: cmd.ID, Command: cmd.FrameType(), Success: true}
			case shimwire.Prompt:
				reply = shimwire.Response{ID: cmd.ID, Command: cmd.FrameType(), Success: true}
			default:
				continue
			}
			if err := sh.writer.WriteFrame(reply); err != nil {
				return
			}
		}
	})
}

func moveOutageChild(t *testing.T, r *architectFailureScenario, child, parent string) intake.IssueHint {
	t.Helper()
	before := scratchIssueOf(t, r.board.base, child)
	var moved scratchIssue
	dispatchCallAs(t, r.board.base, http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"parent": parent}, &moved, asPerson)
	if moved.Parent == nil || *moved.Parent != parent {
		t.Fatalf("Dispatch returned parent %v after the move, want %s", moved.Parent, parent)
	}
	for _, event := range scratchEventsOf(t, r.board.base, child) {
		if event.Seq <= before.LastSeq || event.Type != "issue.updated" {
			continue
		}
		var update struct {
			Parent  string   `json:"parent"`
			Changed []string `json:"changed"`
		}
		if err := json.Unmarshal(event.Payload, &update); err != nil {
			t.Fatalf("read the parent move of %s at revision %d: %v", child, event.Seq, err)
		}
		if update.Parent == parent && slices.Contains(update.Changed, "parent") {
			return intake.IssueHint{Issue: child, Revision: event.Seq, Event: event.ID, Kind: event.Type, ParentChanged: true}
		}
	}
	t.Fatalf("the move of %s to %s has no Dispatch event after revision %d", child, parent, before.LastSeq)
	return intake.IssueHint{}
}

func readMovedOutageChild(t *testing.T, r *architectFailureScenario, queue *taskIssueQueue, hint intake.IssueHint, parent string) {
	t.Helper()
	child := hint.Issue
	if err := queue.reconcile(t.Context(), hint); err != nil {
		t.Fatalf("read %s from Dispatch after it moved to %s: %v", child, parent, err)
	}
	waitArchitectScenario(t, "the daemon to record the new parent of "+child, func() bool {
		issue := readIssue(t, r.pool, child)
		return issue != nil && issue.Parent != nil && *issue.Parent == parent
	})
}

type outageNoticeOpening struct {
	issue            string
	reached, release chan struct{}
	seen             atomic.Bool
}

func (b *outageNoticeOpening) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(q.SQL, "insert into outbox ") && len(q.Args) >= 3 &&
		q.Args[0] == string(record.OutboxKindNotice) && q.Args[1] == b.issue {
		payload, ok := q.Args[2].(string)
		var notice record.Notice
		if ok && json.Unmarshal([]byte(payload), &notice) == nil && record.LaunchesFailing(notice) && b.seen.CompareAndSwap(false, true) {
			close(b.reached)
			select {
			case <-b.release:
			case <-ctx.Done():
			}
		}
	}
	return ctx
}

func (*outageNoticeOpening) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
