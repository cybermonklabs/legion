package projectaccess_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

// unreadableKinds is a keeper whose kept member kinds cannot be read.
type unreadableKinds struct{ projectaccess.Keeper }

func (unreadableKinds) KeptMemberKind(context.Context, string) (store.MemberKind, bool, error) {
	return store.MemberKind{}, false, errors.New("the database does not answer")
}

// TestAKindThatMayNotBeServedIsToldFromOneThatCannotBeRead: an open call ends at once on the first and not on the
// second, so the two failures must differ.
func TestAKindThatMayNotBeServedIsToldFromOneThatCannotBeRead(t *testing.T) {
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, nil, keptKinds())
	r := keepingClientOf(dispatch, st)
	r.kindOf(t, keptAda, projectaccess.MemberFull, "while Dispatch answers")
	r.kindOf(t, keptBob, projectaccess.MemberRestricted, "while Dispatch answers")
	asOf := keptKind(t, st, keptAda, projectaccess.MemberFull, "the full answer")
	dispatch.SetDown(true)
	r.clock.advance(projectaccess.CacheTTL)
	check := func(rig *keptRig, person, what string, want bool) {
		t.Helper()
		_, err := projectaccess.Restricted(t.Context(), rig.client, person)
		var notServed *projectaccess.KindNotServed
		if err == nil || errors.As(err, &notServed) != want {
			t.Errorf("Restricted(%s) with %s = %v, a KindNotServed %t; want a failure that is one: %t", person, what, err, notServed != nil, want)
		}
	}

	check(r, keptBob, "a kept restricted", true)
	check(r, keptDave, "nothing kept", true)
	check(keepingClientOf(dispatch, unreadableKinds{st}), keptAda, "a kept full that cannot be read", false)
	r.clock.advance(asOf.Sub(r.clock.read()) + projectaccess.KeptAnswerTTL)
	check(r, keptAda, "a kept full an hour old", true)
}
