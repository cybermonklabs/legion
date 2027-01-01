//go:build unix

package natscallout

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

func TestAnEndedServiceIsRefusedAndAnUnreadEndRefusesAllButTheOperatorAndTheCut(t *testing.T) {
	t.Parallel()
	const pod = "0f7c1c0e-1111-4222-8333-444455556666"
	cutAccount := inCluster("system:serviceaccount:example-ns:example-broker")
	moveAccount := inCluster("system:serviceaccount:example-ns:example-session-move")
	services := append([]config.NATSService{
		operatorEntry, {Kind: config.NATSConnectionCut, Account: cutAccount, AllProjects: true},
		{Kind: config.NATSSessionMove, Account: moveAccount, AllProjects: true},
	}, exampleServices...)
	now := time.Now()
	issued := now.Add(-time.Minute)
	callers := map[string]identity.Caller{
		"service": {Account: inCluster(jsreadAccount), Pod: pod}, "machine": {Account: exampleServices[4].Account},
		"operator": {Account: operatorEntry.Account, Pod: pod}, "cut": {Account: cutAccount, Pod: pod},
		"move": {Account: moveAccount, Pod: pod},
	}
	unread := errors.New("the login's database gives no answer")
	for _, row := range []struct {
		name, caller string
		ended        bool
		err          error
		refused      string
		counted      map[string]string
	}{
		{"a_service_that_stands", "service", false, nil, "", map[string]string{"end ok": "1"}},
		{"an_ended_pod", "service", true, nil, "service_ended", map[string]string{"end ok": "1"}},
		{"an_ended_account", "machine", true, nil, "service_ended", map[string]string{"end ok": "1"}},
		{"a_service_while_nothing_answers", "service", false, unread, "login_database_unread", map[string]string{"end no_answer": "1"}},
		{"the_operator_while_nothing_answers", "operator", false, unread, "", map[string]string{"end no_answer": "1"}},
		{"the_operators_ended_pod", "operator", true, nil, "service_ended", map[string]string{"end ok": "1"}},
		{"the_login_that_cuts_while_nothing_answers", "cut", false, unread, "", map[string]string{"end no_answer": "1"}},
		{"the_ended_pod_of_the_login_that_cuts", "cut", true, nil, "service_ended", map[string]string{"end ok": "1"}},
		{"the_tool_that_moves_sessions", "move", false, nil, "", map[string]string{"end ok": "1"}},
		{"the_ended_pod_of_the_tool_that_moves_sessions", "move", true, nil, "service_ended", map[string]string{"end ok": "1"}},
		{"the_tool_that_moves_sessions_while_nothing_answers", "move", false, unread, "login_database_unread", map[string]string{"end no_answer": "1"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			caller := callers[row.caller]
			caller.IssuedAt, caller.Expiry = issued, now.Add(10*time.Minute)
			registry := metrics.New()
			deps := Deps{
				ServiceToken: func(context.Context, string) (identity.Caller, error) { return caller, nil },
				Metrics:      NewMetrics(registry),
				Ended: func(ctx context.Context, askedPod, askedAccount string, askedIssued time.Time) (bool, error) {
					until, bounded := ctx.Deadline()
					if !bounded || time.Until(until) > endLimit {
						t.Errorf("the read of the ends may last until %s (it ends: %t), want %s at most", until, bounded, endLimit)
					}
					if askedPod != caller.Pod || askedAccount != caller.Account.Address || !askedIssued.Equal(issued) {
						t.Errorf("asked for the pod %q and the account %q at %s, want the token's own", askedPod, askedAccount, askedIssued)
					}
					return row.ended, row.err
				},
			}
			request := serviceRequest("a token")
			if row.caller == "cut" {
				request.User = natscred.ConnectionCutUser
			}
			decision, err := Decide(t.Context(), deps, services, request)
			if row.refused == "" {
				require.NoError(t, err)
				require.Equal(t, caller.Expiry, decision.Expires)
				require.Equal(t, row.err != nil, decision.EndUnread)
				require.Equal(t, row.caller != "operator", decision.Drawn)
				if row.err != nil {
					ends, live := loginEnd(now, now, decision, func() float64 { return 0 })
					require.True(t, live)
					require.Equal(t, now.Add(time.Minute), ends)
				}
			} else {
				var refused *Refusal
				require.ErrorAs(t, err, &refused)
				require.Equal(t, row.refused, refused.Label)
				if row.err != nil {
					require.ErrorIs(t, refused.Cause, row.err)
				}
			}
			require.Equal(t, row.counted, countedReads(t, registry))
		})
	}
}

func TestAServiceGetsInAfterASlowReadOfTheEndsAndNotWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		answers bool
	}{{"an_answer_after_half_a_second", true}, {"no_answer", false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			fake := clocktest.New(start)
			asked, answer := make(chan context.Context, 1), make(chan struct{})
			deps := Deps{
				Clock: fake,
				ServiceToken: func(context.Context, string) (identity.Caller, error) {
					return identity.Caller{Account: inCluster(jsreadAccount), Pod: "0f7c1c0e-1111-4222-8333-444455556666",
						IssuedAt: start.Add(-time.Minute), Expiry: start.Add(10 * time.Minute)}, nil
				},
				Ended: func(ctx context.Context, _, _ string, _ time.Time) (bool, error) {
					asked <- ctx
					select {
					case <-ctx.Done():
						return false, ctx.Err()
					case <-answer:
						return false, nil
					}
				},
			}
			ctx, cancel := holdDecisionClock{fake}.WithDeadline(t.Context(), start.Add(decideBudget))
			defer cancel()
			result := make(chan error, 1)
			go func() {
				_, err := Decide(ctx, deps, exampleServices, serviceRequest("a token"))
				result <- err
			}()
			reading := testwait.Receive(t, "the read of the ends", asked)
			fake.Advance(500 * time.Millisecond)
			require.NoError(t, reading.Err(), "the read of the ends was given up within half a second")
			if row.answers {
				close(answer)
				require.NoError(t, testwait.Receive(t, "the decision", result))
				return
			}
			fake.Advance(endLimit - 500*time.Millisecond)
			var refused *Refusal
			require.ErrorAs(t, testwait.Receive(t, "the decision", result), &refused)
			require.Equal(t, labelLoginDatabase, refused.Label)
			require.ErrorIs(t, refused.Cause, context.DeadlineExceeded)
			require.NoError(t, ctx.Err(), "the read of the ends took the whole time of the decision")
		})
	}
}
