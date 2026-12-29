package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const lockNotFreeLine = "session consumer filter left unchanged: the session's lock was not free within the filter write's budget; the session's next heartbeat sets it"

func TestAnUnsubscribeWhoseSessionLockIsHeldPastTheBudgetAnswers200AndLeavesTheFilter(t *testing.T) {
	t.Parallel()
	if sendRequestBudget >= contracts.ListenerCallTimeout {
		t.Fatalf("unsubscribe budget %s must end before the caller's %s attempt", sendRequestBudget, contracts.ListenerCallTimeout)
	}
	url := testnats.URL(t)
	rig := newPromptSessionConsumerRig(t, url, url)
	fake := clocktest.New(time.Unix(0, 0))
	rig.deps.clock = fake
	rig.deps.consumers.clock = fake
	observer, err := bus.ConnectSessionConsumers([]string{url}, 0, nil)
	if err != nil {
		t.Fatalf("connect the test's view of the session consumers: %v", err)
	}
	t.Cleanup(observer.Close)
	const sessionID = "ses_refollow_lock_held"
	const kept = "notifications.dispatch.issue.LOCKHELDKEPT.>"
	const dropped = "notifications.dispatch.issue.LOCKHELDDROP.>"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept, dropped))
	unsubscribe := `{"session_id":"` + sessionID + `","topics":["` + dropped + `"]}`

	const path = "/v1/interests/unsubscribe"
	request := func() *http.Request {
		return httptest.NewRequest(http.MethodPost, path, strings.NewReader(unsubscribe))
	}
	locks := &rig.deps.consumers.locks
	awaitUsers := func(want int, what string) {
		t.Helper()
		testwait.Until(t, what, func() (string, bool) {
			users := lockUsers(locks, sessionID)
			return fmt.Sprintf("%d callers hold or wait for the lock, want %d", users, want), users == want
		})
	}
	unlock := sync.OnceFunc(locks.lock(sessionID))
	t.Cleanup(unlock)
	deadline := fake.Now().Add(sendRequestBudget)
	answered := startBudgetAnswer(fake, rig.mux.ServeHTTP, request().WithContext(t.Context()))
	fake.AwaitArmedAt(t, "the held-lock unsubscribe's request budget", deadline)
	awaitUsers(2, "the unsubscribe to wait for the held session lock")
	if armed := fake.Armed(); len(armed) == 0 || !armed[0].Equal(deadline) {
		t.Fatalf("the held-lock unsubscribe armed %v, want the request budget %s to end the wait first", armed, deadline)
	}
	markBeforeBudget(t, fake, "the held-lock unsubscribe budget", deadline)
	select {
	case early := <-answered:
		t.Fatalf("the held-lock unsubscribe answered %d at %s before its budget %s", early.Code, early.writtenAt, deadline)
	default:
	}
	fake.Set(deadline)
	answer := testwait.Receive(t, "the unsubscribe to answer at its budget while the session lock is still held", answered)
	wantAnswerAtBudget(t, "the held-lock unsubscribe", deadline, answer)
	status := answer.Code
	if status != http.StatusOK {
		t.Fatalf("with the session's lock held, the unsubscribe answered %d, want 200: the topic is out of the row, and only the filter write gave up", status)
	}
	unlock()
	awaitUsers(0, "the held session lock and its canceled waiter to release")
	requireFilter := func(topics ...string) {
		t.Helper()
		ctx, cancel := clock.WithShownDeadline(testwait.Context(t))
		defer cancel()
		info, err := observer.Info(ctx, sessionID)
		if err != nil {
			t.Fatalf("read the consumer of %s: %v", sessionID, err)
		}
		got := slices.Clone(info.Config.FilterSubjects)
		if info.Config.FilterSubject != "" {
			got = append(got, info.Config.FilterSubject)
		}
		slices.Sort(got)
		want := bus.SessionConsumerFilters(bus.SessionOwnSubjects(sessionID), topics)
		if !slices.Equal(got, want) {
			t.Fatalf("the consumer of %s filters on %v, want %v", sessionID, got, want)
		}
	}
	requireFilter(kept, dropped)

	if control := testwait.Receive(t, "the control unsubscribe with the session lock free to answer", routeAnswer(t, rig.mux.ServeHTTP, request())); control.Code != http.StatusOK {
		t.Fatalf("with the session's lock free, the unsubscribe answered %d (%s), want 200", control.Code, control.Body.String())
	}
	requireFilter(kept)
	rig.requireOneLogLine(t, "WARN", lockNotFreeLine, sessionID, map[string]any{
		"after": filterAfterUnsubscribe,
		"error": context.DeadlineExceeded.Error(),
	})
}
