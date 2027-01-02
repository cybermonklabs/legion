//go:build unix

package natscallout

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/signinlist"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/natscred"
)

func TestEachKindOfTheSignInListIsAConnectionsLabel(t *testing.T) {
	t.Parallel()
	require.Len(t, signinlist.Kinds(), 7)
	for _, kind := range signinlist.Kinds() {
		require.True(t, IsLabelKind(string(kind)), kind)
	}
}

func TestASessionRestsOnTheSignInList(t *testing.T) {
	t.Parallel()
	unread := errors.New("the login's database gives no answer")
	for _, row := range []struct {
		name     string
		standing signinlist.Standing
		err      error
		refused  string
		lasts    time.Duration
		counted  map[string]string
	}{
		{"a_session_that_stands", signinlist.Standing{Left: 9 * time.Minute}, nil, "", 5 * time.Minute, map[string]string{"end ok": "1"}},
		{"a_session_that_outlasts_the_list", signinlist.Standing{Left: 2 * time.Minute}, nil, "", 2 * time.Minute, map[string]string{"end ok": "1"}},
		{"an_ended_sign_in", signinlist.Standing{Ended: true, Left: 9 * time.Minute}, nil, "signin_ended", 0, map[string]string{"end ok": "1"}},
		{"an_ended_sign_in_on_an_old_list", signinlist.Standing{Ended: true}, nil, "signin_ended", 0, map[string]string{"end ok": "1"}},
		{"a_list_that_nobody_confirms", signinlist.Standing{}, nil, "signin_list_not_current", 0, map[string]string{"end ok": "1"}},
		{"a_list_that_cannot_be_read", signinlist.Standing{}, unread, "login_database_unread", 0, map[string]string{"end no_answer": "1"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newSession(t, "ses_example", 5*time.Minute)
			s.answer.Records = oauthwire.TokenRecords{Request: "token-1", Credential: "credential-1", SignIn: "signin-1", Registration: "registration-1"}
			registry := metrics.New()
			deps := Deps{
				Introspect: introspector(s), Metrics: NewMetrics(registry),
				SignInList: func(ctx context.Context, records []signinlist.Record) (signinlist.Standing, error) {
					until, bounded := ctx.Deadline()
					if !bounded || time.Until(until) > endLimit {
						t.Errorf("the read may last until %s (it ends: %t), want %s at most", until, bounded, endLimit)
					}
					for _, want := range []signinlist.Record{
						{Kind: "token", ID: "token-1"}, {Kind: "credential", ID: "credential-1"}, {Kind: "signin", ID: "signin-1"},
						{Kind: "registration", ID: "registration-1"}, {Kind: "person", ID: "person@example.com"},
					} {
						require.Contains(t, records, want)
					}
					return row.standing, row.err
				},
			}
			request := s.request(t, "a nonce")
			decision, err := Decide(t.Context(), deps, nil, request)
			if row.refused == "" {
				require.NoError(t, err)
				require.WithinDuration(t, request.Received.Add(row.lasts), decision.Expires, 2*time.Second)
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

func TestAServiceOnTheSignInListIsRefusedAndNeedsNoConfirmation(t *testing.T) {
	t.Parallel()
	cutAccount := inCluster("system:serviceaccount:example-ns:example-broker")
	services := append([]config.NATSService{operatorEntry, {Kind: config.NATSConnectionCut, Account: cutAccount, AllProjects: true}}, exampleServices...)
	unread := errors.New("the login's database gives no answer")
	for _, row := range []struct {
		name, user string
		account    identity.Account
		standing   signinlist.Standing
		err        error
		refused    string
	}{
		{"a_service_while_nobody_confirms_the_list", natscred.ServiceUser, inCluster(jsreadAccount), signinlist.Standing{}, nil, ""},
		{"an_ended_service", natscred.ServiceUser, inCluster(jsreadAccount), signinlist.Standing{Ended: true}, nil, "signin_ended"},
		{"a_service_while_nothing_answers", natscred.ServiceUser, inCluster(jsreadAccount), signinlist.Standing{}, unread, "login_database_unread"},
		{"the_operator_while_nothing_answers", natscred.ServiceUser, operatorEntry.Account, signinlist.Standing{}, unread, ""},
		{"the_login_that_cuts_while_nothing_answers", natscred.ConnectionCutUser, cutAccount, signinlist.Standing{}, unread, ""},
		{"the_ended_login_that_cuts", natscred.ConnectionCutUser, cutAccount, signinlist.Standing{Ended: true}, nil, "signin_ended"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			now := time.Now()
			caller := identity.Caller{Account: row.account, IssuedAt: now.Add(-time.Minute), Expiry: now.Add(10 * time.Minute)}
			deps := Deps{
				ServiceToken: func(context.Context, string) (identity.Caller, error) { return caller, nil }, Metrics: NewMetrics(metrics.New()),
				SignInList: func(_ context.Context, records []signinlist.Record) (signinlist.Standing, error) {
					require.Contains(t, records, signinlist.Record{Kind: "service", ID: row.account.Address})
					return row.standing, row.err
				},
			}
			request := serviceRequest("a token")
			request.User = row.user
			decision, err := Decide(t.Context(), deps, services, request)
			if row.refused == "" {
				require.NoError(t, err)
				require.Equal(t, row.err != nil, decision.EndUnread)
				return
			}
			var refused *Refusal
			require.ErrorAs(t, err, &refused)
			require.Equal(t, row.refused, refused.Label)
		})
	}
}
