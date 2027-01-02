//go:build linux

package launcher

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestTheShippedDeletersRemovalFollowsNoLinkIntoTheVolume(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	f := newTrimFixture(t, 1)
	useRoleSystemRoot(t, &f.cover, filepath.Join(f.coverRoot, "system"))
	deleter := useContainedDeleter(t)
	at := f.clock.at.Add(-2 * time.Hour)
	workspace := filepath.Join(t.TempDir(), "workspaces", "repo")
	bait := plantBait(t, workspace, at, "src.go", "pkg/lib.go", "README.md")
	f.useVolume(steady(90))
	f.setSettings(trimSettings())

	raceSwaps(t, racedVictim(f), workspace, 3, 8, at, func(_ int, gate *swapGate, swapped <-chan bool) bool {
		made := false
		endSwap := sync.OnceFunc(func() {
			gate.close()
			made = <-swapped
		})
		tr := f.trimmer()
		tr.removals = gatedRemovals(startRemover(&pidGuard{}, false, deleter), gate, endSwap)
		_ = tr.sweep(context.Background(), *trimSettings(), steady(90)(0))
		endSwap()
		assertBaitHeld(t, bait, fmt.Sprintf("the shipped deleter's removal followed a link a role left where a subdirectory of the entry stood, into %s", workspace))
		return made
	})
}
