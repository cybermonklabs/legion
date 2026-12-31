package oauth_test

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
)

func TestIntrospectionCarriesTheGatesDeadline(t *testing.T) {
	t.Parallel()
	d := newHoldDispatch(t, nil, person, servedBob, otherPerson)
	f := newExchangeFixture(t, d.configure)
	deadline := d.now().Add(time.Hour).Truncate(time.Second).Add(700 * time.Millisecond)
	d.standIn.SetNotHeldUntil(person, deadline)
	adaToken := f.devBoxToken(t, newKey(t), person)
	bobToken := f.devBoxToken(t, newKey(t), servedBob)
	heldToken := f.devBoxToken(t, newKey(t), otherPerson)
	d.hold(otherPerson)
	answer := f.introspected(t, adaToken)
	if !answer.Active || answer.Held || answer.NotHeldUntil != deadline.Unix() || answer.ValidFor == nil || *answer.ValidFor != 6 {
		t.Fatalf("Introspect of %s's token, served until %v = %+v; want active, not held, valid_for 6 and not_held_until %d (the deadline rounded down to its second)",
			person, deadline, answer, deadline.Unix())
	}
	answer = f.introspected(t, bobToken)
	if !answer.Active || answer.Held || answer.NotHeldUntil != 0 || answer.ValidFor == nil || *answer.ValidFor != 6 {
		t.Fatalf("Introspect of %s's token, served with no deadline = %+v; want active, not held, valid_for 6 and no not_held_until", servedBob, answer)
	}
	answer = f.introspected(t, heldToken)
	if !answer.Active || !answer.Held || answer.NotHeldUntil != 0 || answer.ValidFor == nil || *answer.ValidFor != 6 {
		t.Fatalf("Introspect of %s's token, held = %+v; want active, held, valid_for 6 and no not_held_until", otherPerson, answer)
	}

	d.ahead.Add(int64(time.Hour))
	answer = f.introspected(t, adaToken)
	if !answer.Active || answer.Held || answer.NotHeldUntil != oauthwire.NotHeldUntilPassed || answer.ValidFor == nil || *answer.ValidFor != 0 {
		t.Fatalf("Introspect of %s's token once the gate's clock passed her deadline = %+v; want active, not held, not_held_until %d and explicit valid_for 0",
			person, answer, oauthwire.NotHeldUntilPassed)
	}
}
