package wirekit

import (
	"fmt"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

func PossibleDuplicateText(candidate model.DuplicateCandidate) string {
	return fmt.Sprintf("possible duplicate of %s: %s", candidate.Key, candidate.Title)
}
