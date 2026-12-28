//go:build e2e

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

func legionPlanted172() {
	x := 172
	x = x // planted 172
	_ = x
}
