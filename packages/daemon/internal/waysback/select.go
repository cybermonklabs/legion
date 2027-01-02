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

// The two migrations of the block A case: a rollback that takes treeRun back and keeps doneByChecks
// needs block A of the way back of doneByChecks, which the runner does not run.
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
	// Shared says whether the step, run by the runner or by hand, changes what every project of the
	// database shares: each way back the runner runs, and each step it refuses, unless its way back
	// is one that localChanges reads as a change of one project's rows and no foreign key, trigger or
	// rule of the database carries that change further (widens). A restore of the database, or a way
	// back the runner cannot read, changes every project. A migration that waysback.NoWayBack keeps,
	// and that carries no way back, changes nothing.
	Shared bool
	// Changes are what the statements of a way back that localChanges reads as one project's rows
	// change, for the runner to ask the database whether a foreign key, a trigger, a rule or other
	// code that PostgreSQL runs on the change carries them to other projects (widens); nil for
	// every other step.
	Changes []change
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
		refusals = append(refusals, fmt.Sprintf("this rollback takes 20261204000400_tree_run back and keeps %s, so it needs block A of the way back of %s, once for each project, at its place; the runner runs no optional block, so run this rollback by hand, as 'legiond ways-back --help' says", name, name))
	}
	return steps, refusals
}

// stepOf reads the step of m, which the table NoWayBack classifies as keeping (0: no entry).
func stepOf(m migrations.Migration, keeping Keeping) step {
	block, err := migrations.WayBackOf(m)
	switch {
	case errors.Is(err, migrations.ErrNoWayBack):
		sentence, asks := asksForRestore(m.SQL)
		switch {
		case keeping == Restore:
			return step{Migration: m, Shared: true, Refusal: "it carries no way back, and waysback.NoWayBack says Restore: the release before cannot read the store it leaves, so restore the database from a backup taken before it applied, as 'legiond ways-back --help' says"}
		case keeping != Kept && asks:
			return step{Migration: m, Shared: true, Refusal: fmt.Sprintf("it carries no way back, and waysback.NoWayBack does not classify it; its header asks for a restore: %q. Restore the database as 'legiond ways-back --help' says, or classify the migration", sentence)}
		case keeping != Kept:
			return step{Migration: m, Shared: true, Refusal: "it carries no way back, and waysback.NoWayBack does not say whether the release before reads the store it leaves (Kept) or a rollback past it restores the database (Restore): classify it"}
		case asks:
			return step{Migration: m, Shared: true, Refusal: fmt.Sprintf("it carries no way back, and waysback.NoWayBack keeps it, but its header asks for a restore: %q. Restore the database as 'legiond ways-back --help' says", sentence)}
		}
		return step{Migration: m}
	case err != nil:
		return step{Migration: m, Shared: true, Refusal: fmt.Sprintf("its header holds no way back: %v", err)}
	}
	statements, refusal := checkBlock(block)
	if statements != nil {
		return step{Migration: m, WayBack: statements, Refusal: refusal, Shared: true}
	}
	changes, local := localChanges(block)
	return step{Migration: m, Refusal: refusal, Shared: !local, Changes: changes}
}
