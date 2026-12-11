package workspace

import (
	"fmt"
	"os"

	"github.com/sjawhar/legion/daemon/internal/rolefile"
)

// ReviewCloneErrorEnv names the variable a reviewer's shim reads as the error of a review clone
// whose provision failed: the shim puts that error and LEGION_WORKSPACE before the prompts it
// forwards (internal/shim's reviewCloneNote), and answers ok an adoption in LEGION_WORKSPACE that
// it cannot make (internal/shim's runAdoption). No launch sets it: the reviewer starts in the
// issue workspace, and a preparation of its recorded commits that fails refuses the start
// (PrepareReviewObjects).
const ReviewCloneErrorEnv = "LEGION_REVIEW_CLONE_ERROR"

// ReviewRootOf locates the retired clone root so other roles cannot read it.
func ReviewRootOf(dir string) (string, error) {
	if _, err := locationOf(dir); err != nil {
		return "", err
	}
	return ReviewRoot(stateDirOf(dir)), nil
}

// RemoveReviewClone removes a retired clone when its issue workspace is removed.
// Moving it aside first lets the next removal finish an interrupted delete.
func RemoveReviewClone(dir string) error {
	if err := refuseSymlinkedLayout(dir, dir); err != nil {
		return err
	}
	aside := removingPath(dir)
	if err := rolefile.RemoveTree(aside); err != nil {
		return fmt.Errorf("clear a stale removal of review clone %s: %w", dir, err)
	}
	if exists, err := pathExists(dir); err != nil {
		return err
	} else if exists {
		if err := os.Rename(dir, aside); err != nil {
			return fmt.Errorf("rename review clone %s aside before removing it: %w", dir, err)
		}
	}
	return rolefile.RemoveTree(aside)
}
