package hold

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
)

// TestVerdictReadsEachCheckInTheOneOrder: every error the check answers reads as one Kind, and each
// Kind is refused as a route refuses it. A held answer the broker could not keep, which matches
// ErrHeld and ErrUncheckable at once in either order of the join, is HeldUnkept and a 503, never
// Held and a 403; a passed deadline, which matches ErrUncheckable too, is DeadlinePassed; an error
// matching no sentinel decides nothing. A person the entitlement view refuses is NotEntitled and a
// 403 NOT_ENTITLED, and one it cannot tell of is EntitlementUnknown and a 503
// ENTITLEMENT_UNCHECKABLE carrying the view's reason. No refusal repeats the error behind it, which
// for a store carries the database's user, name and address.
//
// The faults: decode testing errHeld before errUncheckable (the unkept hold reads Held and a 403),
// or errUncheckable before errDeadlinePassed (the passed deadline reads Uncheckable); decode
// reading neither entitlement error (both read Uncheckable and HOLD_UNCHECKABLE); each fails a row
// by name.
func TestVerdictReadsEachCheckInTheOneOrder(t *testing.T) {
	const ada = "ada@example.com"
	stored := errors.New(`failed to connect to user=broker database=broker_db host=10.0.0.7: connection refused`)
	heldWords := ada + "'s credentials are held by Dispatch; they work again when " + ada + " signs in to Dispatch, or when Dispatch can confirm " + ada + " with Google again"
	cannot := func(reason string) string { return "whether Dispatch holds " + ada + " cannot be read: " + reason }
	for _, c := range []struct {
		name   string
		err    error
		kind   Kind
		status int
		code   string
		words  string
	}{
		{"a person the gate serves", nil, Served, 0, "", ""},
		{"a held answer the broker keeps", fmt.Errorf("%w: %s", errHeld, ada), Held, http.StatusForbidden, "MEMBERSHIP_HELD", heldWords},
		{"a held answer the broker could not keep", heldUnwritten(ada, stored), HeldUnkept,
			http.StatusServiceUnavailable, "HOLD_UNCHECKABLE", cannot("the broker could not keep Dispatch's answer that holds them")},
		{"a held answer the broker could not keep, joined the other way round",
			errors.Join(fmt.Errorf("%w: %s", errHeld, ada), fmt.Errorf("%w: %s: %w", errUncheckable, ada, stored)), HeldUnkept,
			http.StatusServiceUnavailable, "HOLD_UNCHECKABLE", cannot("the broker could not keep Dispatch's answer that holds them")},
		{"a not-held answer past its deadline", fmt.Errorf("%w: %s: %w, %s", errUncheckable, ada, errDeadlinePassed, "2026-11-16T00:05:00Z"), DeadlinePassed,
			http.StatusServiceUnavailable, "HOLD_UNCHECKABLE", cannot("Dispatch's answer that they are not held has passed its deadline, or Dispatch has never confirmed them")},
		{"Dispatch refusing the broker's own account", fmt.Errorf("%w: %s: %w", errUncheckable, ada, fmt.Errorf("%w: dispatch answered 403", dispatchread.ErrBrokerRefused)), BrokerRefused,
			http.StatusServiceUnavailable, "HOLD_UNCHECKABLE", cannot("Dispatch refused the broker's own account")},
		{"a not-held answer naming no deadline where the broker requires one", fmt.Errorf("%w: %s: %w", errUncheckable, ada, errNoDeadline), Uncheckable,
			http.StatusServiceUnavailable, "HOLD_UNCHECKABLE", cannot("Dispatch's answer that they are not held names no deadline, which this broker requires")},
		{"no answer kept where the broker requires one", fmt.Errorf("%w: %s: %w", errUncheckable, ada, errNoAnswer), Uncheckable,
			http.StatusServiceUnavailable, "HOLD_UNCHECKABLE", cannot("the broker could not ask Dispatch, and keeps no answer Dispatch gave for them")},
		{"an error matching no sentinel", errors.New("hold: a person's hold is checked, and none was named"), Uncheckable,
			http.StatusServiceUnavailable, "HOLD_UNCHECKABLE", cannot("the broker could not ask Dispatch, nor read the last answer Dispatch gave")},
		{"a person the entitlement view lists in no roster group", fmt.Errorf("%w: %s", errNotEntitled, ada), NotEntitled,
			http.StatusForbidden, "NOT_ENTITLED", ada + " is not entitled: no roster group of this deployment lists them, or their membership has ended"},
		{"a person whose entitlement the view cannot tell", &entitlementUnknown{person: ada, reason: "the roster groups have not been read yet"}, EntitlementUnknown,
			http.StatusServiceUnavailable, "ENTITLEMENT_UNCHECKABLE", "whether " + ada + " is entitled cannot be read: the roster groups have not been read yet"},
	} {
		kind, words := decode(c.err)
		v := Verdict{Kind: kind, Person: ada, Err: c.err, words: words}
		if v.Kind != c.kind {
			t.Errorf("the Kind of %s = %d, want %d", c.name, v.Kind, c.kind)
		}
		status, code, words := v.Refusal()
		if status != c.status || code != c.code || words != c.words {
			t.Errorf("the refusal of %s = %d %q %q, want %d %q %q", c.name, status, code, words, c.status, c.code, c.words)
		}
		if strings.Contains(words, "user=") || strings.Contains(words, "10.0.0.7") {
			t.Errorf("the refusal of %s says %q, which repeats the error behind it", c.name, words)
		}
	}
}

// TestAVerdictBuiltOutsideDecideSaysItsKindsReason: a Verdict that a caller builds itself, as a
// test of a point that serves a credential does, carries no reason decode chose, and each Kind that
// decides nothing still ends its words with that Kind's own reason, never with an empty one after
// the colon. The fault: Words reading only the reason decode chose fails every row by name.
func TestAVerdictBuiltOutsideDecideSaysItsKindsReason(t *testing.T) {
	const ada = "ada@example.com"
	for kind, reason := range map[Kind]string{
		HeldUnkept:     "the broker could not keep Dispatch's answer that holds them",
		DeadlinePassed: "Dispatch's answer that they are not held has passed its deadline, or Dispatch has never confirmed them",
		Uncheckable:    "the broker could not ask Dispatch, nor read the last answer Dispatch gave",
		BrokerRefused:  "Dispatch refused the broker's own account",
	} {
		v := Verdict{Kind: kind, Person: ada, Err: errors.New("a refusal")}
		want := "whether Dispatch holds " + ada + " cannot be read: " + reason
		if got := v.Words(); got != want {
			t.Errorf("Words() of a Verdict{Kind: %d} built outside Decide = %q, want %q", kind, got, want)
		}
		if _, _, words := v.Refusal(); words != want {
			t.Errorf("Refusal()'s words of a Verdict{Kind: %d} built outside Decide = %q, want %q", kind, words, want)
		}
	}
}

// TestAnEntitlementVerdictBuiltOutsideDecideSaysItsWords: a NotEntitled Verdict a caller builds
// itself says who is not entitled, as one Decide made does, and an EntitlementUnknown one carries
// no reason the view gave, so its words end with the Kind's own reason, never an empty one after
// the colon.
func TestAnEntitlementVerdictBuiltOutsideDecideSaysItsWords(t *testing.T) {
	const ada = "ada@example.com"
	for _, c := range []struct {
		kind   Kind
		status int
		code   string
		words  string
	}{
		{NotEntitled, http.StatusForbidden, CodeNotEntitled, ada + " is not entitled: no roster group of this deployment lists them, or their membership has ended"},
		{EntitlementUnknown, http.StatusServiceUnavailable, CodeEntitlementUncheckable, "whether " + ada + " is entitled cannot be read: the broker's view of the roster groups cannot tell"},
	} {
		v := Verdict{Kind: c.kind, Person: ada, Err: errors.New("a refusal")}
		if status, code, words := v.Refusal(); status != c.status || code != c.code || words != c.words || v.Words() != c.words {
			t.Errorf("a Verdict{Kind: %d} built outside Decide refuses %d %q %q and says %q; want %d %q %q",
				c.kind, status, code, words, v.Words(), c.status, c.code, c.words)
		}
	}
}

// TestDecideOfANilGateServes: a broker with neither an entitlement view nor Dispatch to ask builds
// no gate, and holds nobody.
func TestDecideOfANilGateServes(t *testing.T) {
	var g *Gate
	if v := g.Decide(context.Background(), "ada@example.com"); v.Kind != Served || v.Err != nil {
		t.Fatalf("a nil gate's Decide = %+v, want Served with no error", v)
	}
}
