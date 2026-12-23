package workspace

import (
	"fmt"
	"os"

	"github.com/sjawhar/legion/daemon/internal/rolefile"
)

// ReviewRootOf locates the retired clone root so other roles cannot read it.
func ReviewRootOf(dir string) (string, error) {
	located, err := locationOf(dir)
	if err != nil {
		return "", err
	}
	return ReviewRoot(stateDirOf(located.Clone)), nil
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
