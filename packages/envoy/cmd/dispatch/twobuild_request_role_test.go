//go:build twobuild

package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var contentRoleStep = rolloutStep{
	own: 2, ownOpen: store.OpenRole, older: []int{1},
	replaces: 20261225163010, waits: 20261225163011, closes: 20261225192310,
	table: "search_records",
	write: `insert into public.search_records (id, searched_at, source, caller_kind, caller_id, client, words, words_cut, filters, keywords_only,
			page_limit, page_offset, broadened, shape, result_kinds, result_ids, steps, total_us, status, pipeline_version)
		values (gen_random_uuid(), now(), '/api/v1/search', 'user', 'alice', 'held', 'held', false, '{}', false, 20, 0, false, '', '{}', '{}', '[]', 0, 'ok', '1')`,
}

func newContentRollout(t *testing.T) *twoBuilds {
	t.Helper()
	return newRolloutBuilds(t, openPreviousBuild(t), contentRoleStep)
}

// TestTheEarlierBuildWritesAfterEachMigrationOfTheFirstHalf: servers of the build before go on while a release applies its
// migrations, so each state in between has to take their writes too. A search is stored after its answer, and a failure
// to store it stands in the log alone. A round after every migration in one test takes longer than a case may.
func TestTheEarlierBuildWritesAfterEachMigrationOfTheFirstHalf(t *testing.T) {
	t.Parallel()
	builds := newContentRollout(t)
	dispatchSlots.reserve(t, 1)
	roll := startRollout(t, builds, contentRoleStep)
	if faults := roll.round(t, "on its own schema"); len(faults) > 0 {
		t.Fatal(strings.Join(faults, "\n"))
	}
	pending := roll.pending(t)
	roll.requireRounds(t, pending[:len(pending)/2])
}

// TestTheEarlierBuildWritesAfterEachMigrationOfTheSecondHalf goes on where
// TestTheEarlierBuildWritesAfterEachMigrationOfTheFirstHalf ends.
func TestTheEarlierBuildWritesAfterEachMigrationOfTheSecondHalf(t *testing.T) {
	t.Parallel()
	builds := newContentRollout(t)
	dispatchSlots.reserve(t, 1)
	roll := startRollout(t, builds, contentRoleStep)
	pending := roll.pending(t)
	first, second := pending[:len(pending)/2], pending[len(pending)/2:]
	versions := make([]int, len(first))
	for index, migration := range first {
		versions[index] = migration.Version
	}
	roll.apply(t, versions...)
	roll.requireRounds(t, second)
}

// TestARoundTellsATableThatIsClosedBeforeTheRoleStep is the control of
// TestTheEarlierBuildWritesAfterEachMigrationOfTheFirstHalf.
func TestARoundTellsATableThatIsClosedBeforeTheRoleStep(t *testing.T) {
	t.Parallel()
	builds := newContentRollout(t)
	dispatchSlots.reserve(t, 1)
	roll := startRollout(t, builds, contentRoleStep)
	// A roll that skips a release brings the role step of both, and either one gives the earlier build the owner's rights.
	roleFiles := []int{contentRoleStep.replaces, rolloutThisRelease.replaces}
	when := ""
	for _, migration := range roll.pending(t) {
		if migration.Version <= contentRoleStep.closes && !slices.Contains(roleFiles, migration.Version) {
			roll.apply(t, migration.Version)
			when = "after " + migration.Name
		}
	}
	faults := roll.round(t, when)
	for what, shows := range map[string]func(fault string) bool{
		"a search without its record": func(fault string) bool { return strings.HasPrefix(fault, when+", a search") },
		"the refusal of its insert": func(fault string) bool {
			return strings.HasPrefix(fault, when) && strings.Contains(fault, "SQLSTATE 42501") && strings.Contains(fault, contentRoleStep.table)
		},
	} {
		if !slices.ContainsFunc(faults, shows) {
			t.Errorf("the round answers %q, want %s among them", faults, what)
		}
	}
}

// TestNoTableIsClosedBeforeTheEarlierBuildsOpenTransactionEnds: a transaction keeps the role that it began with, so one
// that was open when the function was replaced goes on as dispatch_app and must still find each table open.
func TestNoTableIsClosedBeforeTheEarlierBuildsOpenTransactionEnds(t *testing.T) {
	t.Parallel()
	builds := newContentRollout(t)
	dispatchSlots.reserve(t, 1)
	startRollout(t, builds, contentRoleStep).requireHeldOpenServed(t)
}

// TestWithoutTheWaitTheDatabaseRefusesTheOpenTransaction is the control of
// TestNoTableIsClosedBeforeTheEarlierBuildsOpenTransactionEnds.
func TestWithoutTheWaitTheDatabaseRefusesTheOpenTransaction(t *testing.T) {
	t.Parallel()
	builds := newContentRollout(t)
	dispatchSlots.reserve(t, 1)
	faults := startRollout(t, builds, contentRoleStep).heldOpenFaults(t, false)
	if !slices.ContainsFunc(faults, func(fault string) bool {
		return strings.Contains(fault, "SQLSTATE 42501") && strings.Contains(fault, contentRoleStep.table)
	}) {
		t.Errorf("the held transaction ends with %q, want a refusal with SQLSTATE 42501 that names %s", faults, contentRoleStep.table)
	}
}
