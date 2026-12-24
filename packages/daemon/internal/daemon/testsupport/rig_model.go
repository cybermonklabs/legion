//go:build e2e

package testsupport

import (
	"fmt"
	"os"
)

const rigModelEnv = "LEGION_E2E_RIG_MODEL"

type RigModel string

const (
	RigModelStandin RigModel = "standin"
	RigModelGateway RigModel = "gateway"
	RigModelEither  RigModel = "either"
)

func RigModelFor(model RigModel) (RigModel, error) {
	named := os.Getenv(rigModelEnv)
	chosen := RigModel(named)
	if chosen != RigModelStandin && chosen != RigModelGateway {
		return "", fmt.Errorf("%s is %q, which names no model a run takes: scripts/e2e/lib/live-rig.sh names %s or %s there",
			rigModelEnv, named, RigModelStandin, RigModelGateway)
	}
	switch model {
	case RigModelEither:
		return chosen, nil
	case RigModelStandin, RigModelGateway:
		if chosen != model {
			return "", fmt.Errorf("%s names %s, and the proof runs on %s alone", rigModelEnv, chosen, model)
		}
		return chosen, nil
	}
	return "", fmt.Errorf("the proof asks for the model %q, which is none of %s, %s and %s", model, RigModelStandin, RigModelGateway, RigModelEither)
}
