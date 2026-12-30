package waysback

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// The two migrations of step 4 of the guide.
const (
	doneByChecks = 20261201223437
	treeRun      = 20261204000400
)

type recordedVersion struct {
	Version   int
	AppliedAt time.Time
}

// step is one migration the runner takes back, in the order it runs.
type step struct {
	Migration migrations.Migration
	// WayBack holds the statements the step runs, its begin and commit taken off; nil for a
	// migration that carries no way back.
	WayBack []string
	// Refusal says why the step cannot run; "" where it can.
	Refusal string
}

func migrationName(m migrations.Migration) string { return strings.TrimSuffix(m.Name, ".up.sql") }

// selectSteps selects the migrations the store recorded and the target does not hold, newest first
// by what the store recorded (order by applied_at desc, version desc), and refuses a selection
// that is not the way from a newer release to an earlier one.
func selectSteps(recorded []recordedVersion, target []int, newer []migrations.Migration, keeping map[int]Keeping) ([]step, []string) {
	byVersion := make(map[int]migrations.Migration, len(newer))
	for _, m := range newer {
		byVersion[m.Version] = m
	}
	var refusals []string
	held := make(map[int]bool, len(target))
	for _, version := range target {
		held[version] = true
		if _, ok := byVersion[version]; !ok {
			refusals = append(refusals, fmt.Sprintf("the target holds migration %d, which this release does not hold: run the ways back with the image of a release that holds every migration of the target", version))
		}
	}
	ordered := slices.Clone(recorded)
	slices.SortStableFunc(ordered, func(a, b recordedVersion) int {
		if c := b.AppliedAt.Compare(a.AppliedAt); c != 0 {
			return c
		}
		return cmp.Compare(b.Version, a.Version)
	})
	var steps []step
	selected := map[int]bool{}
	for _, r := range ordered {
		if held[r.Version] {
			continue
		}
		m, ok := byVersion[r.Version]
		if !ok {
			refusals = append(refusals, fmt.Sprintf("the store recorded migration %d, which this release does not hold: a newer release ran on this database, so run the ways back with that release's image", r.Version))
			continue
		}
		selected[r.Version] = true
		steps = append(steps, stepOf(m, keeping[r.Version]))
	}
	if selected[treeRun] && !selected[doneByChecks] {
		name := strconv.Itoa(doneByChecks)
		if m, ok := byVersion[doneByChecks]; ok {
			name = migrationName(m)
		}
		refusals = append(refusals, fmt.Sprintf("this rollback takes 20261204000400_tree_run back and keeps %s, so step 4 of the guide adds block A of the way back of %s once for each project; the runner runs no optional block, so run this rollback by hand as the guide says", name, name))
	}
	return steps, refusals
}

// stepOf reads the step of m, which the table NoWayBack classifies as keeping (0: no entry).
func stepOf(m migrations.Migration, keeping Keeping) step {
	block, err := migrations.WayBackOf(m)
	switch {
	case errors.Is(err, migrations.ErrNoWayBack):
		if sentence, asks := asksForRestore(m.SQL); asks {
			return step{Migration: m, Refusal: fmt.Sprintf("it carries no way back, and its header asks for a restore: %q. Restore the database as the guide says", sentence)}
		}
		return step{Migration: m}
	case err != nil:
		return step{Migration: m, Refusal: fmt.Sprintf("its header holds no way back: %v", err)}
	}
	sql, refusal := checkBlock(block)
	return step{Migration: m, WayBack: sql, Refusal: refusal}
}
