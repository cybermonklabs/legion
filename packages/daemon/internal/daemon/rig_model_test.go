// The model a run of the live-proof rig takes its panes' turns from (RIG.md): the scripted model
// stand-in of the run's own, or the model gateway the run names. scripts/e2e/lib/live-rig.sh
// decides which from what its caller gives it (a key or none) and the proof's own MODEL argument,
// and names its choice to the driver in rigModelEnv; the driver holds that choice against the
// model the proof asks for (rigOptions.model, rig_live_test.go), so a run never passes on a model
// it did not mean. The file carries no build tag, so its test runs in the ordinary
// `go test ./internal/daemon/` and the tagged rig reads the same type.
package daemon

import (
	"fmt"
	"testing"
)

// rigModelEnv names the model lib/live-rig.sh chose for the run: rigModelStandin or
// rigModelGateway.
const rigModelEnv = "LEGION_E2E_RIG_MODEL"

// rigModel is a model a proof on the rig asks for, and the one a run takes. A run takes the
// stand-in or the gateway; a proof asks for one of those, or for either, which leaves the choice
// to the run.
type rigModel string

const (
	// rigModelStandin is the scripted stand-in (paneStandin), which needs no key and no base URL,
	// so a hosted run, which takes no secret, runs on it.
	rigModelStandin rigModel = "standin"
	// rigModelGateway is the model gateway the run names, with the key the run names.
	rigModelGateway rigModel = "gateway"
	// rigModelEither is a proof that passes on either: the run takes the gateway when its caller
	// gave a key, and the stand-in otherwise.
	rigModelEither rigModel = "either"
)

// rigModelFor is the model a run takes, from model, the one the proof asks for, and named, the
// one the script chose (rigModelEnv). It refuses a named model that is no model a run takes (an
// unset one among them), a choice the proof does not take (the gateway for a stand-in proof, the
// stand-in for a gateway proof), and a proof that asks for none of the three.
func rigModelFor(model rigModel, named string) (rigModel, error) {
	chosen := rigModel(named)
	if chosen != rigModelStandin && chosen != rigModelGateway {
		return "", fmt.Errorf("%s is %q, which names no model a run takes: scripts/e2e/lib/live-rig.sh names %s or %s there",
			rigModelEnv, named, rigModelStandin, rigModelGateway)
	}
	switch model {
	case rigModelEither:
		return chosen, nil
	case rigModelStandin, rigModelGateway:
		if chosen != model {
			return "", fmt.Errorf("%s names %s, and the proof runs on %s alone", rigModelEnv, chosen, model)
		}
		return chosen, nil
	}
	return "", fmt.Errorf("the proof asks for the model %q, which is none of %s, %s and %s", model, rigModelStandin, rigModelGateway, rigModelEither)
}

// The model a run takes is the one its script named, where the proof takes that one, and every
// other pair is refused: a run never passes on a model it did not mean.
func TestTheRigsModelIsTheOneTheRunNamed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		model rigModel
		named string
		want  rigModel
	}{
		{rigModelEither, "standin", rigModelStandin},
		{rigModelEither, "gateway", rigModelGateway},
		{rigModelStandin, "standin", rigModelStandin},
		{rigModelGateway, "gateway", rigModelGateway},
		{rigModelStandin, "gateway", ""},
		{rigModelGateway, "standin", ""},
		{rigModelStandin, "", ""},
		{rigModelGateway, "", ""},
		{rigModelEither, "", ""},
		{rigModelStandin, "bogus", ""},
		{rigModelGateway, "bogus", ""},
		{rigModelEither, "bogus", ""},
	} {
		got, err := rigModelFor(tc.model, tc.named)
		switch {
		case tc.want == "" && err == nil:
			t.Errorf("a %s proof that the script named %q runs on %s, want it refused", tc.model, tc.named, got)
		case tc.want != "" && (err != nil || got != tc.want):
			t.Errorf("a %s proof that the script named %q runs on %q (%v), want %s", tc.model, tc.named, got, err, tc.want)
		}
	}
}
