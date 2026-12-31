package core

import (
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func PossibleDuplicateText(candidate model.DuplicateCandidate) string {
	return fmt.Sprintf("possible duplicate of %s: %s", candidate.Key, candidate.Title)
}
