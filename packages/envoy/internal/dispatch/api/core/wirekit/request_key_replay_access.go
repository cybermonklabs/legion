package wirekit

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func PossibleDuplicateText(candidate model.DuplicateCandidate) string {
	return fmt.Sprintf("possible duplicate of %s: %s", candidate.Key, candidate.Title)
}
