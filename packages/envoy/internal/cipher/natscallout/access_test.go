//go:build unix

package natscallout

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/login/people/rights"
)

func accessState(open bool, left time.Duration) *people.State {
	state := accesswire.Private
	if open {
		state = accesswire.Public
	}
	return &people.State{
		Hash: string(state), Left: left, Usable: left > 0,
		Source: people.Source{Rights: rights.New(accesswire.List{Projects: []accesswire.Project{{Key: "ACME", State: state}}})},
	}
}

func TestEveryMailPathJudgesTheAppliedList(t *testing.T) {
	t.Parallel()
	for name, admission := range map[string]sessionpath.Admission{
		"legacy": {Path: sessionpath.Legacy},
		"native": {Path: sessionpath.Native},
		"two-subscribes": {Path: sessionpath.Native, TwoSubscribes: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := newJobSession(t, "ses_access", 15*time.Minute, ciphertoken.ProjectScopeNamed, "ACME")
			admission.Access = accessState(false, time.Minute)
			_, err := Decide(t.Context(), Deps{Introspect: introspector(s), Paths: pathAnswer(admission, nil, nil),
				NativeGrant: fixtureNativeGrant, Lists: listAnswer("held", nil, nil)}, nil, s.request(t, "nonce"))
			requirePathRefusal(t, err, s.answer.Session, labelPathGetNewToken)
		})
	}
}

func TestDependentLoginsEndByTheRemainingDatabaseContact(t *testing.T) {
	t.Parallel()
	for _, offset := range []time.Duration{-2 * time.Minute, 2 * time.Minute} {
		for name, admission := range map[string]sessionpath.Admission{
			"legacy": {Path: sessionpath.Legacy},
			"native": {Path: sessionpath.Native},
			"two-subscribes": {Path: sessionpath.Native, TwoSubscribes: true},
		} {
			t.Run(name+offset.String(), func(t *testing.T) {
				now := time.Now().Add(offset).Truncate(time.Second)
				s := newJobSession(t, "ses_contact", 15*time.Minute, ciphertoken.ProjectScopeNamed, "ACME")
				request := s.requestAt(t, "nonce", now)
				s.answer.ExpiresAt = now.Add(15 * time.Minute).Unix()
				admission.Access = accessState(false, time.Minute)
				admission.Access.Source.Rights = rights.New(accesswire.List{Projects: []accesswire.Project{{Key: "ACME", State: accesswire.Private, Named: []string{jobService}}}})
				decision, err := Decide(t.Context(), Deps{Introspect: introspector(s), Now: func() time.Time { return now },
					Paths: pathAnswer(admission, nil, nil), NativeGrant: fixtureNativeGrant,
					Lists: listAnswer("held", nil, nil)}, nil, request)
				require.NoError(t, err)
				require.LessOrEqual(t, decision.Expires.Sub(now), 58*time.Second)
				require.Greater(t, decision.Expires.Sub(now), 57*time.Second)
			})
		}
	}
}

func TestAChangedListIsJudgedAgainWithinTheSameLogin(t *testing.T) {
	t.Parallel()
	for name, after := range map[string]*people.State{
		"unchanged authority": accessState(true, time.Minute),
		"lost project": accessState(false, time.Minute),
	} {
		t.Run(name, func(t *testing.T) {
			s := newJobSession(t, "ses_retry", 15*time.Minute, ciphertoken.ProjectScopeNamed, "ACME")
			before := accessState(true, 10*time.Minute)
			before.Hash = "before"
			calls := 0
			decision, err := Decide(t.Context(), Deps{Introspect: introspector(s),
				Paths: pathAnswer(sessionpath.Admission{Path: sessionpath.Native, Access: before}, nil, nil), NativeGrant: fixtureNativeGrant,
				Lists: func(ctx context.Context, _ string, list sessionlist.List, _ time.Duration) (string, []string, error) {
					calls++
					if calls == 1 {
						return "", nil, &people.Changed{State: *after}
					}
					require.NoError(t, ctx.Err())
					require.Equal(t, after.Hash, list.Judged)
					return "held", nil, nil
				}}, nil, s.request(t, "nonce"))
			if name == "lost project" {
				requirePathRefusal(t, err, s.answer.Session, labelPathGetNewToken)
				require.Equal(t, 1, calls)
				return
			}
			require.NoError(t, err)
			require.Equal(t, 2, calls)
			require.Equal(t, sessionNamePrefix+s.answer.Session, decision.Name)
		})
	}
}
