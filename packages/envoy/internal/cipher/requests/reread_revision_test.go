package requests

import (
	"errors"
	"log/slog"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestAMissRereadPropagatesPolicyStale(t *testing.T) {
	t.Parallel()
	machine, enrollment, key, _ := newFixture(t)
	// Another pod activates a higher file generation; this pod's immutable file cannot catch up.
	policytest.Roll(t, machine.Policy, fixtureStore(machine), machine.Store, policytest.ProfilesFile(), fixtureService)
	capture := &logtest.Buffer{}
	machine.Log = slog.New(slog.NewTextHandler(capture, nil))
	_, err := machine.Create(t.Context(), fixturePrincipal(t, machine, enrollment), signRequest(t, machine, key, "find a newly created key", "MISSING_KEY"), "")
	if !errors.Is(err, policy.ErrPolicyStale) || errors.Is(err, policy.ErrUnknownSecret) {
		t.Fatalf("stale miss = %v, want ErrPolicyStale rather than UNKNOWN_SECRET", err)
	}
	if len(capture.Lines(policy.LoadFailedMessage)) != 0 {
		t.Fatalf("stale publication was logged as a failed store read: %s", capture)
	}
}
