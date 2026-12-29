//go:build unix

package natscallout

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestREDASessionOnNativeIsRefusedWithoutAnAuthority(t *testing.T) {
	t.Parallel()
	for name, authority := range map[string]string{"absent": "", "null": "null", "unknown-member": `{"later":1}`} {
		t.Run(name, func(t *testing.T) {
			a := newSession(t, "ses_a", 15*time.Minute)
			a.answer.Authority = []byte(authority)
			decision, err := Decide(t.Context(), Deps{Introspect: introspector(a), Paths: onPath(sessionpath.Native), NativeGrant: fixtureNativeGrant}, nil, a.request(t, "nonce"))
			requirePathRefusal(t, err, "ses_a", labelPathTryAgain)
			require.Equal(t, Decision{}, decision)
		})
	}
}

func TestREDASessionOnNativeIsRefusedWhereAStepPlacesItInClients(t *testing.T) {
	t.Parallel()
	r := newPlacementRig(t)
	r.setPhase(t, natsgrant.OperatorPhaseReleased)
	r.deps.Paths, r.deps.NativeGrant = onPath(sessionpath.Native), fixtureNativeGrant
	r.refusedAs(t, labelPathTryAgain, sessionOccupant, firstHoldTag)
}
