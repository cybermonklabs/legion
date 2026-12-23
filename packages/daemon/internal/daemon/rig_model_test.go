//go:build e2e

// The model a run of the live-proof rig takes its panes' turns from (RIG.md): the scripted model
// stand-in of the run's own, or the model gateway the run names. scripts/e2e/lib/live-rig.sh
// decides which from what its caller gives it (a key or none) and the proof's own MODEL argument,
// and names its choice to the driver in rigModelEnv; the driver holds that choice against the
// model the proof asks for (rigOptions.model, rig_live_test.go), so a run never passes on a model
// it did not mean.
package daemon

import (
	"fmt"
	"os"
)

const rigModelEnv = "LEGION_E2E_RIG_MODEL"

type rigModel string

const (
	rigModelStandin rigModel = "standin"
	rigModelGateway rigModel = "gateway"
	rigModelEither  rigModel = "either"
)

func rigModelFor(model rigModel) (rigModel, error) {
	named := os.Getenv(rigModelEnv)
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
