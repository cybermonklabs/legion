//go:build unix

package natscallout

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/login/people/rights"
)

func TestEveryPersonConnectionCarriesItsOwnMemberKind(t *testing.T) {
	t.Parallel()
	for name, admission := range map[string]sessionpath.Admission{
		"legacy":         {Path: sessionpath.Legacy},
		"native":         {Path: sessionpath.Native},
		"two-subscribes": {Path: sessionpath.Native, TwoSubscribes: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSession(t, "ses_a", 15*time.Minute)
			label := newLabel(t, labelKey(0))
			for _, member := range []rights.Member{rights.MemberFull, rights.MemberLimited} {
				deps := Deps{Introspect: introspector(s), Paths: pathAnswer(admission, nil, nil), NativeGrant: fixtureNativeGrant,
					Label: readLabel(label), Lists: listAnswer("held", nil, nil),
					EachMember: true, Member: func(context.Context, string) (rights.Member, error) { return member, nil }}
				decision, err := Decide(t.Context(), deps, nil, s.request(t, "nonce"))
				require.NoError(t, err)
				require.Contains(t, decision.Labels, label("member", string(member)))
				other := rights.MemberFull
				if member == other {
					other = rights.MemberLimited
				}
				require.NotContains(t, decision.Labels, label("member", string(other)))
			}
		})
	}
}

func TestAnUnknownPersonKindStoresNothing(t *testing.T) {
	t.Parallel()
	s := newSession(t, "ses_a", 15*time.Minute)
	unanswered := errors.New("Dispatch did not answer")
	_, err := Decide(t.Context(), Deps{Introspect: introspector(s),
		EachMember: true, Member: func(context.Context, string) (rights.Member, error) { return rights.MemberUnknown, unanswered },
		Paths: func(context.Context, sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
			t.Error("unknown membership reached the path store")
			return sessionpath.Admission{Path: sessionpath.Native}, nil, nil
		}, Lists: func(context.Context, string, sessionlist.List, time.Duration) (string, []string, error) {
			t.Error("unknown membership reached the list store")
			return "held", nil, nil
		}, Label: func() (func(string, string) string, ReadResult) {
			t.Error("unknown membership made connection labels")
			return nil, ""
		}}, nil, s.request(t, "nonce"))
	refused := requirePathRefusal(t, err, "ses_a", labelPathTryAgain)
	require.ErrorIs(t, refused.Cause, unanswered)
}

func TestAPersonlessSessionHasNoMemberLabel(t *testing.T) {
	t.Parallel()
	s := newJobSession(t, "ses_a", 15*time.Minute, "named", "ACME")
	label := newLabel(t, labelKey(0))
	decision, err := Decide(t.Context(), Deps{Introspect: introspector(s), Paths: onPath(sessionpath.Legacy), Label: readLabel(label),
		EachMember: true, Member: func(context.Context, string) (rights.Member, error) {
			t.Error("the login asked what kind of member a personless session is")
			return rights.MemberUnknown, errors.New("no person")
		}}, nil, s.request(t, "nonce"))
	require.NoError(t, err)
	require.NotContains(t, decision.Labels, label("member", "full"))
	require.NotContains(t, decision.Labels, label("member", "limited"))
}

func TestAMemberKindWithoutALabelKeyMakesNoConnectionLabels(t *testing.T) {
	t.Parallel()
	s := newSession(t, "ses_a", 15*time.Minute)
	decision, err := Decide(t.Context(), Deps{Introspect: introspector(s),
		EachMember: true, Member: func(context.Context, string) (rights.Member, error) { return rights.MemberFull, nil },
	}, nil, s.request(t, "nonce"))
	require.NoError(t, err)
	require.Empty(t, decision.Labels)
}
