//go:build twobuild

package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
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

// TestTheEarlierBuildWritesAfterEachMigrationOfTheRelease: servers of the build before go on while a release applies its
// migrations, so each state in between has to take their writes too. A search is stored after its answer, and a failure
// to store it stands in the log alone.
func TestTheEarlierBuildWritesAfterEachMigrationOfTheRelease(t *testing.T) {
	t.Parallel()
	builds := newContentRollout(t)
	dispatchSlots.reserve(t, 1)
	roll := startRollout(t, builds, contentRoleStep)
	if faults := roll.round(t, "on its own schema"); len(faults) > 0 {
		t.Fatal(strings.Join(faults, "\n"))
	}
	pending := roll.pending(t)
	closes := slices.IndexFunc(pending, func(migration pgmigrate.Migration) bool { return migration.Version == contentRoleStep.closes })
	if closes < 0 {
		t.Fatalf("migration %d is not pending on the schema of the %s", contentRoleStep.closes, builds.previousName())
	}
	roll.requireRounds(t, pending)
	stop(t, builds.previous())

	t.Run("control: with "+contentRoleStep.table+" closed before the role step, a search leaves no record", func(t *testing.T) {
		roll := startRollout(t, newContentRollout(t), contentRoleStep)
		when := "after " + pending[closes].Name
		for _, migration := range pending[:closes+1] {
			if migration.Version != contentRoleStep.replaces {
				roll.apply(t, migration.Version)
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
	})
}

// TestNoTableIsClosedBeforeTheEarlierBuildsOpenTransactionEnds: a transaction keeps the role that it began with, so one
// that was open when the function was replaced goes on as dispatch_app and must still find each table open.
func TestNoTableIsClosedBeforeTheEarlierBuildsOpenTransactionEnds(t *testing.T) {
	t.Parallel()
	builds := newContentRollout(t)
	dispatchSlots.reserve(t, 1)
	startRollout(t, builds, contentRoleStep).requireHeldOpenServed(t)
	stop(t, builds.previous())

	t.Run("control: without the wait the database refuses the open transaction", func(t *testing.T) {
		faults := startRollout(t, newContentRollout(t), contentRoleStep).heldOpenFaults(t, false)
		if !slices.ContainsFunc(faults, func(fault string) bool {
			return strings.Contains(fault, "SQLSTATE 42501") && strings.Contains(fault, contentRoleStep.table)
		}) {
			t.Errorf("the held transaction ends with %q, want a refusal with SQLSTATE 42501 that names %s", faults, contentRoleStep.table)
		}
	})
}
