//go:build unix

package natscallout

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/aws"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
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

func TestAnEndOfARoleRefusesItsTokensFromBeforeAndLetsInANewerOne(t *testing.T) {
	t.Parallel()
	const role, audience = "arn:aws:iam::111122223333:role/example-fanout", "envoy-nats-aws"
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "sts-key")
	keys, err := oidc.NewKeys(t.Context(), issuer.URL(), oidc.WithWaitArm(testwait.BoundArm(t)))
	require.NoError(t, err)
	settings, err := boot.Load(func(name string) string {
		return map[string]string{"BROKER_AWS_OIDC_ISSUER": issuer.URL(), "BROKER_NATS_AWS_AUDIENCE": audience}[name]
	})
	require.NoError(t, err)
	services, err := config.ParseNATSServices("fanout/-/*="+role, settings)
	require.NoError(t, err)
	end := time.Now().Add(-time.Minute)
	deps := Deps{
		ServiceToken: aws.New(aws.Config{Issuer: issuer.URL(), Keys: keys, NATSAudience: audience}).CallerVerifier([]string{audience}).VerifyCaller,
		Ended: func(_ context.Context, pod, account string, issued time.Time) (bool, error) {
			return pod == "" && account == role && !issued.After(end), nil
		},
	}
	signIn := func(issued time.Time) (Decision, error) {
		claims := maps.Clone(issuer.Claims(role, audience))
		claims["iat"], claims["exp"] = issued.Unix(), issued.Add(10*time.Minute).Unix()
		claims["https://sts.amazonaws.com/"] = map[string]any{"aws_account": "111122223333"}
		return Decide(t.Context(), deps, services, requestAs("fanout", issuer.Mint(t, key, claims)))
	}
	decision, err := signIn(end.Add(30 * time.Second))
	require.NoError(t, err)
	require.Equal(t, "fanout/"+role, decision.Name)
	_, err = signIn(end.Add(-30 * time.Second))
	var refused *Refusal
	require.ErrorAs(t, err, &refused)
	require.Equal(t, "service_ended", refused.Label)
}
