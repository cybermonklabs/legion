//go:build unix

package natscallout

import (
	"context"
	"errors"
	"slices"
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

func TestASessionRestsOnTheSignInList(t *testing.T) {
	t.Parallel()
	unread := errors.New("the login's database gives no answer")
	for _, row := range []struct {
		name     string
		standing signinlist.Standing
		err      error
		refused  string
		byToken  bool
		counted  map[string]string
	}{
		{"a_session_that_stands", signinlist.Standing{Left: 9 * time.Minute}, nil, "", true, map[string]string{"end ok": "1"}},
		{"a_session_that_outlasts_the_list", signinlist.Standing{Left: 2 * time.Minute}, nil, "", false, map[string]string{"end ok": "1"}},
		{"an_ended_sign_in", signinlist.Standing{Ended: true, Left: 9 * time.Minute}, nil, "signin_ended", false, map[string]string{"end ok": "1"}},
		{"an_ended_sign_in_on_an_old_list", signinlist.Standing{Ended: true}, nil, "signin_ended", false, map[string]string{"end ok": "1"}},
		{"a_list_that_nobody_confirms", signinlist.Standing{}, nil, "signin_list_not_current", false, map[string]string{"end ok": "1"}},
		{"a_list_that_cannot_be_read", signinlist.Standing{}, unread, "login_database_unread", false, map[string]string{"end no_answer": "1"}},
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
				want := request.Received.Add(row.standing.Left)
				if row.byToken {
					want = time.Unix(s.answer.ExpiresAt, 0).Add(-5 * time.Second)
				}
				require.True(t, want.Equal(decision.Expires), "the login ends at %s, want %s", decision.Expires, want)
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

func TestALoginByTheSignInListEndsFiveSecondsBeforeTheEarlierOfItsTwoEnds(t *testing.T) {
	t.Parallel()
	received := time.Now()
	for name, row := range map[string]struct{ token, left, want time.Duration }{
		"the_token_ends_first":   {4 * time.Minute, 9 * time.Minute, 4*time.Minute - 5*time.Second},
		"the_contact_ends_first": {9 * time.Minute, 4 * time.Minute, 4 * time.Minute},
		"six_seconds_left":       {6 * time.Second, 9 * time.Minute, time.Second},
		"five_seconds_left":      {5 * time.Second, 9 * time.Minute, 0},
		"four_seconds_left":      {4 * time.Second, 9 * time.Minute, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			decided, request := Decision{Expires: received.Add(row.token)}, Request{Received: received}
			unlisted, err := onTheSignInList(t.Context(), Deps{}, request, oauthwire.Introspection{}, decided)
			require.NoError(t, err)
			require.Equal(t, decided, unlisted, "a login without the list")
			deps := Deps{Metrics: NewMetrics(metrics.New()), SignInList: func(context.Context, []signinlist.Record) (signinlist.Standing, error) {
				return signinlist.Standing{Left: row.left}, nil
			}}
			got, err := onTheSignInList(t.Context(), deps, request, oauthwire.Introspection{}, decided)
			if row.want == 0 {
				var refused *Refusal
				require.ErrorAs(t, err, &refused)
				require.Equal(t, "token_not_live", refused.Label)
				return
			}
			require.NoError(t, err)
			require.Equal(t, row.want, got.Expires.Sub(received))
		})
	}
}

// The hub ends a login as many seconds after its answer as lie between the written end and the start of the current
// second, so the fraction of the second in which the answer comes is added.
func TestNoLoginByTheSignInListOutlastsItsDeadlineAtTheHub(t *testing.T) {
	t.Parallel()
	const step = 50 * time.Millisecond
	for began := time.Duration(0); began < time.Second; began += step {
		for part := time.Duration(0); part < time.Second; part += step {
			for took := time.Duration(0); took <= time.Second; took += step {
				received := time.Unix(1_800_000_000, 0).Add(began)
				deadline := received.Add(4*time.Minute + part)
				end, live := loginEnd(received.Truncate(time.Second), received, Decision{Expires: deadline.Add(-signinlist.Margin)}, nil)
				answered := received.Add(took)
				atTheHub := end.Add(answered.Sub(answered.Truncate(time.Second)))
				if latest := deadline.Add(-time.Second); !live || atTheHub.After(latest) {
					t.Fatalf("a login received %s into a second, answered after %s, ends %s before its deadline, want a second at least", began, took, deadline.Sub(atTheHub))
				}
			}
		}
	}
}

func TestOnlyASessionCarriesTheLabelOfTheSignInList(t *testing.T) {
	t.Parallel()
	const source = "example-signin"
	label := newLabel(t, labelKey(0))
	stands := func(context.Context, []signinlist.Record) (signinlist.Standing, error) {
		return signinlist.Standing{Left: 9 * time.Minute}, nil
	}
	require.True(t, IsLabelKind(signinlist.LabelKind))
	for name, row := range map[string]struct{ service, listed bool }{
		"a_persons_session": {false, true}, "an_agent_that_acts_for_a_service": {true, true}, "a_session_without_the_list": {false, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSession(t, "ses_example", 5*time.Minute)
			if row.service {
				s.answer.Person, s.answer.Service = "", "Example-Fleet"
			}
			deps := Deps{Introspect: introspector(s), Metrics: NewMetrics(metrics.New()), Label: readLabel(label)}
			if row.listed {
				deps.SignInList, deps.SignInSource = stands, source
			}
			decision, err := Decide(t.Context(), deps, nil, s.request(t, "a nonce"))
			require.NoError(t, err)
			require.Equal(t, row.listed, slices.Contains(decision.Labels, label(signinlist.LabelKind, source)))
		})
	}
	t.Run("a_platforms_service", func(t *testing.T) {
		t.Parallel()
		now := time.Now()
		caller := identity.Caller{Account: inCluster(jsreadAccount), IssuedAt: now.Add(-time.Minute), Expiry: now.Add(10 * time.Minute)}
		deps := Deps{
			ServiceToken: func(context.Context, string) (identity.Caller, error) { return caller, nil }, Metrics: NewMetrics(metrics.New()),
			Label: readLabel(label), SignInList: stands, SignInSource: source,
		}
		decision, err := Decide(t.Context(), deps, exampleServices, serviceRequest("a token"))
		require.NoError(t, err)
		require.NotEmpty(t, decision.Labels)
		require.NotContains(t, decision.Labels, label(signinlist.LabelKind, source))
	})
	t.Run("a_program_that_nobody_confirms", func(t *testing.T) {
		t.Parallel()
		request := programRequest(signedFor(t, programCluster, programAccount))
		deps := programDeps(identity.Caller{Account: inCluster(programAccount), IssuedAt: request.Received, Expiry: request.Received.Add(time.Hour)})
		deps.Metrics, deps.Label, deps.SignInSource = NewMetrics(metrics.New()), readLabel(label), source
		deps.SignInList = func(context.Context, []signinlist.Record) (signinlist.Standing, error) {
			return signinlist.Standing{}, nil
		}
		decision, err := Decide(t.Context(), deps, nil, request)
		require.NoError(t, err)
		require.NotEmpty(t, decision.Labels)
		require.NotContains(t, decision.Labels, label(signinlist.LabelKind, source))
	})
}
