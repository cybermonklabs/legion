//go:build linux

package executor

import (
	"testing"

	"github.com/google/uuid"
)

// Two physical launches of one call are independently authorized when anything about their
// authorization differs, so they must be distinct attempts. An identity derived from the session
// and call alone would alias them: a pre-start crash on one incarnation and a retry on the next
// would share a fork right, and the second launch could take a right the first still holds.
func TestALaunchIdentityNamesItsAuthorization(t *testing.T) {
	t.Parallel()
	session, first, second := uuid.New(), uuid.New(), uuid.New()
	base := launchScope{session: session, incarnation: first, generation: 1, kind: "call", instance: 77, call: "c1"}

	// An exact retry of one launch is the same attempt, so the log answers the first receipt
	// rather than admitting a second fork.
	retry := base
	if retry.attempt() != base.attempt() || retry.launcher() != base.launcher() {
		t.Fatal("an exact retry of one launch was given a different identity, so the log would refuse the repeat")
	}

	for name, other := range map[string]launchScope{
		"another incarnation": {session: session, incarnation: second, generation: 1, kind: "call", instance: 77, call: "c1"},
		"another generation":  {session: session, incarnation: first, generation: 2, kind: "call", instance: 77, call: "c1"},
		"another kind":        {session: session, incarnation: first, generation: 1, kind: "helper", instance: 77, call: "c1"},
		"another instance":    {session: session, incarnation: first, generation: 1, kind: "call", instance: 78, call: "c1"},
		"another call":        {session: session, incarnation: first, generation: 1, kind: "call", instance: 77, call: "c2"},
		"another session":     {session: uuid.New(), incarnation: first, generation: 1, kind: "call", instance: 77, call: "c1"},
	} {
		if other.attempt() == base.attempt() {
			t.Fatalf("a launch authorized under %s shares an attempt identity, so it could take the other's fork right", name)
		}
		if other.launcher() == base.launcher() {
			t.Fatalf("a launch authorized under %s shares a launcher identity", name)
		}
	}

	// The attempt and the launcher of one launch are different identities: the launcher names
	// which launcher the right belongs to and is never a credential, so it must not be usable in
	// place of the attempt.
	if base.attempt() == base.launcher() {
		t.Fatal("the attempt and its launcher share an identity")
	}
}
