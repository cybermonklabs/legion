package hold_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/hold/holdtest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
)

// unreadReason is the view's reason for a person it cannot tell of in these tests.
const unreadReason = "the roster groups have not been read yet"

// notEntitledWords and unknownWords are what a refused caller reads for person.
func notEntitledWords(person string) string {
	return person + " is not entitled: no roster group of this deployment lists them, or their membership has ended"
}

func unknownWords(person string) string {
	return "whether " + person + " is entitled cannot be read: " + unreadReason
}

// expectRefusal fails t unless v is of kind and refuses with status, code and words.
func expectRefusal(t *testing.T, what string, v hold.Verdict, kind hold.Kind, status int, code, words string) {
	t.Helper()
	if got, gotCode, gotWords := v.Refusal(); v.Kind != kind || got != status || gotCode != code || gotWords != words {
		t.Errorf("%s = Kind %d refusing %d %q %q; want Kind %d refusing %d %q %q", what, v.Kind, got, gotCode, gotWords, kind, status, code, words)
	}
}

// TestAGateWithAViewAndNoDispatchDecidesByTheView: a broker that has an entitlement view and no
// Dispatch to ask builds a gate on the view alone (hold.Config.Access nil). A person the view
// refuses is NotEntitled, 403 NOT_ENTITLED; one it cannot tell of is EntitlementUnknown, 503
// ENTITLEMENT_UNCHECKABLE with the view's reason; everyone else is served with no deadline, since no
// Dispatch puts one on them. The view is asked of each person as record.CanonicalLogin spells them.
//
// The faults: checkUntil asking no view (ada and carol are served); New refusing or a check
// dereferencing a nil Access (the test panics on bob).
func TestAGateWithAViewAndNoDispatchDecidesByTheView(t *testing.T) {
	ctx := t.Context()
	view := &holdtest.View{}
	view.NotEntitled(ada)
	view.Unknown(carol, unreadReason)
	gate := hold.New(hold.Config{Entitlement: view})

	expectRefusal(t, "Decide("+ada+"), whom the view refuses", gate.Decide(ctx, ada), hold.NotEntitled, http.StatusForbidden, hold.CodeNotEntitled, notEntitledWords(ada))
	expectRefusal(t, "Decide("+carol+"), of whom the view cannot tell", gate.Decide(ctx, carol), hold.EntitlementUnknown, http.StatusServiceUnavailable, hold.CodeEntitlementUncheckable, unknownWords(carol))
	if v := gate.Decide(ctx, bob); v.Kind != hold.Served || v.Err != nil || !v.Until.IsZero() {
		t.Errorf("Decide(%s), whom the view entitles, with no Dispatch = %+v; want Served with no error and no deadline", bob, v)
	}
	if v := gate.Decide(ctx, " Ada@Example.com "); v.Kind != hold.NotEntitled {
		t.Errorf("Decide(%q) = Kind %d; want NotEntitled, the view asked of %s", " Ada@Example.com ", v.Kind, ada)
	}
	if asked := view.Asked(); !slices.Equal(asked, []string{ada, carol, bob, ada}) {
		t.Errorf("the view was asked of %q; want %q, each as record.CanonicalLogin spells them", asked, []string{ada, carol, bob, ada})
	}
}

// TestAGateWithAViewAndDispatchAsksTheViewFirst: with both, a person the view refuses or cannot
// tell of is refused without Dispatch being asked at all, and a person the view entitles is
// decided by Dispatch as before: bob, whom it does not hold, is served, and that ask is the
// control that shows the stand-in counts the asks it is sent.
//
// The fault: checkUntil asking Dispatch before the view (the stand-in counts the asks of ada and
// carol).
func TestAGateWithAViewAndDispatchAsksTheViewFirst(t *testing.T) {
	ctx := t.Context()
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{ada: projectaccess.MemberFull, bob: projectaccess.MemberFull, carol: projectaccess.MemberFull})
	view := &holdtest.View{}
	view.NotEntitled(ada)
	view.Unknown(carol, unreadReason)
	gate := hold.New(hold.Config{Access: projectaccess.New(dispatch.URL, dispatch.Account, nil), Entitlement: view})

	expectRefusal(t, "Decide("+ada+"), whom the view refuses", gate.Decide(ctx, ada), hold.NotEntitled, http.StatusForbidden, hold.CodeNotEntitled, notEntitledWords(ada))
	expectRefusal(t, "Decide("+carol+"), of whom the view cannot tell", gate.Decide(ctx, carol), hold.EntitlementUnknown, http.StatusServiceUnavailable, hold.CodeEntitlementUncheckable, unknownWords(carol))
	if calls := dispatch.Calls(); calls != 0 {
		t.Fatalf("refusing %s and %s by the view asked Dispatch %d times; want none", ada, carol, calls)
	}
	if v := gate.Decide(ctx, bob); v.Kind != hold.Served || v.Err != nil {
		t.Fatalf("Decide(%s), whom the view entitles and Dispatch does not hold = %+v; want Served", bob, v)
	}
	if calls := dispatch.Calls(); calls == 0 {
		t.Fatalf("serving %s asked Dispatch nothing: UNKNOWN, the stand-in counts no ask, so its zero above proves nothing", bob)
	}
}
