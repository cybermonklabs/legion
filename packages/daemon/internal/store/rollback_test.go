package store

import (
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const emergencyPortVersion = 20261225192954

type plannedVersion struct {
	version int64
	action  RollbackAction
}

func earlySerialRollback(t *testing.T) []plannedVersion {
	t.Helper()
	text, err := os.ReadFile("testdata/rollback-to-6ca8f1c4.txt")
	if err != nil {
		t.Fatalf("read the rollback to 6ca8f1c4: %v", err)
	}
	var planned []plannedVersion
	for _, line := range strings.Split(string(text), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.SplitN(line, " ", 3)
		if len(fields) < 2 {
			t.Fatalf("testdata/rollback-to-6ca8f1c4.txt has the row %q; want <version> <action> [<reason>]", line)
		}
		version, err := strconv.ParseInt(fields[0], 10, 64)
		action := RollbackAction(fields[1])
		if err != nil || !slices.Contains([]RollbackAction{RollbackWayBack, RollbackStanding, RollbackUnknown}, action) ||
			(len(fields) == 3) != (action != RollbackWayBack) {
			t.Fatalf("testdata/rollback-to-6ca8f1c4.txt has the row %q; want <version> <action>, and a reason for standing and unknown alone", line)
		}
		planned = append(planned, plannedVersion{version: version, action: action})
	}
	if len(planned) == 0 {
		t.Fatal("testdata/rollback-to-6ca8f1c4.txt names no version, so a test that reads it compares nothing")
	}
	return planned
}

func expectedActionsOf(t *testing.T, recorded []int64) map[int64]RollbackAction {
	t.Helper()
	actions := map[int64]RollbackAction{}
	for _, planned := range earlySerialRollback(t) {
		if slices.Contains(recorded, planned.version) {
			actions[planned.version] = planned.action
		}
	}
	return actions
}

func plannedOf(steps []RollbackStep) []plannedVersion {
	planned := make([]plannedVersion, 0, len(steps))
	for _, step := range steps {
		planned = append(planned, plannedVersion{version: step.Version, action: step.Action})
	}
	return planned
}

func recordedNewestFirst(t *testing.T, st *Store) []int64 {
	t.Helper()
	var versions []int64
	for _, recorded := range rowsAsText(t, st, "select version::text from schema_version order by applied_at desc, version desc") {
		version, err := strconv.ParseInt(recorded, 10, 64)
		if err != nil {
			t.Fatalf("read the recorded version %q: %v", recorded, err)
		}
		versions = append(versions, version)
	}
	return versions
}

func versionsOf6ca8f1c4(t *testing.T) []int64 {
	t.Helper()
	text, err := os.ReadFile("testdata/migrations-at-6ca8f1c4.txt")
	if err != nil {
		t.Fatalf("read the migrations of 6ca8f1c4: %v", err)
	}
	var versions []int64
	for _, line := range strings.Split(string(text), "\n") {
		name, isUp := strings.CutSuffix(path.Base(line), ".up.sql")
		if strings.HasPrefix(line, "#") || !isUp {
			continue
		}
		prefix, _, _ := strings.Cut(name, "_")
		version, err := strconv.ParseInt(prefix, 10, 64)
		if err != nil {
			t.Fatalf("testdata/migrations-at-6ca8f1c4.txt lists %q, whose name starts with no version", line)
		}
		versions = append(versions, version)
	}
	if len(versions) == 0 {
		t.Fatal("testdata/migrations-at-6ca8f1c4.txt lists no migration, so a test that reads it compares nothing")
	}
	slices.Sort(versions)
	return versions
}

func plannedRollback(t *testing.T, st *Store, target RollbackTarget) []RollbackStep {
	t.Helper()
	ctx := t.Context()
	tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin a read-only transaction for the rollback plan: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	steps, err := RollbackPlan(ctx, tx, target)
	if err != nil {
		t.Fatalf("plan the rollback to %s: %v", target, err)
	}
	return steps
}

func embeddedMigrationName(t *testing.T, version int64) string {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	at := slices.IndexFunc(all, func(migration migrations.Migration) bool { return int64(migration.Version) == version })
	if at < 0 {
		return ""
	}
	return strings.TrimSuffix(all[at].Name, ".up.sql")
}

func assertStepsReadTheirHeaders(t *testing.T, steps []RollbackStep) {
	t.Helper()
	for _, step := range steps {
		if step.Migration != embeddedMigrationName(t, step.Version) {
			t.Errorf("the plan names version %d as %q; the embedded file of that version is %q",
				step.Version, step.Migration, embeddedMigrationName(t, step.Version))
		}
		block, err := migrations.WayBack(int(step.Version))
		switch step.Action {
		case RollbackWayBack:
			if err != nil || step.WayBack != block || step.Reason != "" {
				t.Errorf("the plan takes %s back with %q and the reason %q; its header's way back is %q (%v), with no reason",
					step.Migration, step.WayBack, step.Reason, block, err)
			}
		default:
			if step.WayBack != "" || step.Reason == "" {
				t.Errorf("the plan names %s %s with the way back %q and the reason %q; want no way back and a reason",
					step.Migration, step.Action, step.WayBack, step.Reason)
			}
		}
	}
}

// The versions of 6ca8f1c4 are the versions of the migrations its tree lists, as
// testdata/migrations-at-6ca8f1c4.txt holds them: every one of them, and no other. The rig checks
// that file against the tree with git. A release this build has no list for has no versions.
func TestTheVersionsOf6ca8f1c4AreTheVersionsItsTreeLists(t *testing.T) {
	t.Parallel()
	want := versionsOf6ca8f1c4(t)
	got := RollbackTargetVersions(RollbackTo6ca8f1c4)
	if !slices.Equal(got, want) {
		t.Fatalf("6ca8f1c4 holds %d versions; its tree lists %d", len(got), len(want))
	}
	got[0] = -1
	if again := RollbackTargetVersions(RollbackTo6ca8f1c4); !slices.Equal(again, want) {
		t.Fatal("a change to the versions RollbackTargetVersions answered changed the versions it answers next")
	}
	if other := RollbackTargetVersions("legion-v35.0.0"); other != nil {
		t.Fatalf("a release this build has no list for holds %v; want none", other)
	}
}

// A store that recorded a later version early, and then every other embedded version, is taken
// back to 6ca8f1c4 by one step for each recorded version 6ca8f1c4 lacks, newest applied first: the
// early version comes last, though its number stands among the others. A version whose header
// carries its way back is taken back with that way back; one that carries none stands where
// 6ca8f1c4 runs with it, and is unknown otherwise. The plan writes nothing, so it reads in a
// read-only transaction, and a release this build has no list for is an error.
func TestARollbackPlanTakesEachRecordedVersionTheTargetLacksNewestFirst(t *testing.T) {
	t.Parallel()
	st, err := Open(t.Context(), earlySerialDatabase(t))
	if err != nil {
		t.Fatalf("open the store that recorded the serial migration early: %v", err)
	}
	t.Cleanup(st.Close)
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate the store that recorded the serial migration early: %v", err)
	}
	if recorded := recordedNewestFirst(t, st); recorded[len(recorded)-1] == earlySerialVersion || !slices.Contains(recorded, earlySerialVersion) {
		t.Fatalf("the store records %d versions without %d among them as an early one; the case is not set up", len(recorded), earlySerialVersion)
	}

	steps := plannedRollback(t, st, RollbackTo6ca8f1c4)

	if got, want := plannedOf(steps), earlySerialRollback(t); !slices.Equal(got, want) {
		t.Fatalf("the plan to 6ca8f1c4 is %v; want %v", got, want)
	}
	assertStepsReadTheirHeaders(t, steps)
	tx, err := st.Pool().BeginTx(t.Context(), pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin a transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if planned, err := RollbackPlan(t.Context(), tx, "legion-v35.0.0"); err == nil {
		t.Fatalf("the plan to a release this build has no list for is %v with no error", planned)
	}
}

// A recorded version this build does not embed is unknown and names no migration, whatever its
// number: the emergency port main never embedded, and a version from far ahead. Its entry comes
// from the store: with its row deleted the entry goes, and every other entry stays as it was.
func TestARecordedVersionThisBuildDoesNotEmbedIsUnknown(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	const ahead = 29991231235959
	for _, version := range []int64{ahead, emergencyPortVersion} {
		if name := embeddedMigrationName(t, version); name != "" {
			t.Fatalf("this build embeds %s, so this test cannot read a version it does not embed", name)
		}
	}
	before := plannedRollback(t, st, RollbackTo6ca8f1c4)
	execAll(t, st, fmt.Sprintf(`insert into schema_version (version) values (%d), (%d)`, ahead, emergencyPortVersion))

	steps := plannedRollback(t, st, RollbackTo6ca8f1c4)

	if len(steps) != len(before)+2 {
		t.Fatalf("with two versions this build does not embed recorded the plan has %d steps; want %d", len(steps), len(before)+2)
	}
	for _, step := range steps[:2] {
		if step.Action != RollbackUnknown || step.Migration != "" || step.WayBack != "" || step.Reason == "" {
			t.Errorf("the plan names the unembedded version %d as %+v; want unknown with a reason and no migration", step.Version, step)
		}
	}
	if got := []int64{steps[0].Version, steps[1].Version}; !slices.Equal(got, []int64{ahead, emergencyPortVersion}) {
		t.Errorf("the plan begins with %v; want the two versions recorded last, %d and %d", got, int64(ahead), int64(emergencyPortVersion))
	}
	if !slices.Equal(steps[2:], before) {
		t.Errorf("the rest of the plan is %v; want the plan before those rows, %v", plannedOf(steps[2:]), plannedOf(before))
	}

	execAll(t, st, fmt.Sprintf(`delete from schema_version where version in (%d, %d)`, ahead, emergencyPortVersion))
	if after := plannedRollback(t, st, RollbackTo6ca8f1c4); !slices.Equal(after, before) {
		t.Errorf("with those rows deleted the plan is %v; want %v", plannedOf(after), plannedOf(before))
	}
}

func standingProblems(t *testing.T, standing map[int64]string, target []int64) []string {
	t.Helper()
	var problems []string
	for version, reason := range standing {
		block, err := migrations.WayBack(int(version))
		switch {
		case embeddedMigrationName(t, version) == "":
			problems = append(problems, fmt.Sprintf("%d is no embedded migration", version))
		case slices.Contains(target, version):
			problems = append(problems, fmt.Sprintf("%d is a version the target holds", version))
		case err == nil:
			problems = append(problems, fmt.Sprintf("%d carries the way back %q", version, block))
		case !errors.Is(err, migrations.ErrNoWayBack):
			problems = append(problems, fmt.Sprintf("the header of %d is unreadable: %v", version, err))
		case reason == "":
			problems = append(problems, fmt.Sprintf("%d stands for no reason", version))
		}
	}
	slices.Sort(problems)
	return problems
}

// Each version that stands for 6ca8f1c4 is an embedded migration 6ca8f1c4 does not hold, whose
// header carries no way back, with a reason: standing refines a missing way back and never
// overrides one. The control is the same reading over entries that break each rule.
func TestEachVersionThatStandsFor6ca8f1c4CarriesNoWayBack(t *testing.T) {
	t.Parallel()
	target := RollbackTargetVersions(RollbackTo6ca8f1c4)
	standing := rollbackTargets[RollbackTo6ca8f1c4].standing
	if len(standing) == 0 || len(target) == 0 {
		t.Fatalf("6ca8f1c4 holds %d versions and %d stand for it, so this test reads nothing", len(target), len(standing))
	}
	if problems := standingProblems(t, standing, target); len(problems) != 0 {
		t.Fatalf("the versions that stand for 6ca8f1c4 break its rule: %v", problems)
	}
	planted := map[int64]string{20261225235258: "x", 20261223125516: "x", 29991231235959: "x", 20261224023049: ""}
	if problems := standingProblems(t, planted, target); len(problems) != len(planted) {
		t.Fatalf("over %v the reading reports %v; want one problem for each entry", planted, problems)
	}
}

func inventoryWith(t *testing.T, extra ...migrations.Migration) []migrations.Migration {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	return append(all, extra...)
}

const emergencyPortBlock = "drop table emergency_port_rows;"

func emergencyPortReader(version int) (string, error) {
	if version == emergencyPortVersion {
		return emergencyPortBlock, nil
	}
	return migrations.WayBack(version)
}

func newestFirst(versions []int64) []int64 {
	reversed := slices.Clone(versions)
	slices.Reverse(reversed)
	return reversed
}

func stepOf(steps []RollbackStep, version int64) (RollbackStep, bool) {
	at := slices.IndexFunc(steps, func(step RollbackStep) bool { return step.Version == version })
	if at < 0 {
		return RollbackStep{}, false
	}
	return steps[at], true
}

// The plan reads the inventory and the way backs it is given: a version of that inventory with a
// way back is taken back with it, though this build embeds no migration of that version, and the
// versions of 6ca8f1c4 stay as they were; without that entry the same version is unknown. It
// calls the core with the inventory and its way-back reader as arguments, the shape pull request
// #14008's archived rollback entries need, so it can give an entry this build does not embed.
func TestARollbackPlanReadsTheInventoryItIsGiven(t *testing.T) {
	t.Parallel()
	target := RollbackTargetVersions(RollbackTo6ca8f1c4)
	standing := rollbackTargets[RollbackTo6ca8f1c4].standing
	recorded := append([]int64{emergencyPortVersion, 20261225235258}, newestFirst(target)...)
	archived := migrations.Migration{Version: emergencyPortVersion, Name: "20261225192954_emergency_port.rollback.sql"}

	steps := rollbackSteps(recorded, target, nil, standing, inventoryWith(t, archived), emergencyPortReader)

	step, planned := stepOf(steps, emergencyPortVersion)
	if !planned || step.Action != RollbackWayBack || step.WayBack != emergencyPortBlock || step.Migration != "20261225192954_emergency_port" {
		t.Fatalf("with %d archived with a way back the plan names it %+v (planned %t); want its way back", emergencyPortVersion, step, planned)
	}
	if got := plannedOf(steps); !slices.Equal(got, []plannedVersion{{emergencyPortVersion, RollbackWayBack}, {20261225235258, RollbackWayBack}}) {
		t.Errorf("the plan is %v; want the archived version and 20261225235258, each with its way back", got)
	}
	if again := RollbackTargetVersions(RollbackTo6ca8f1c4); !slices.Equal(again, target) || slices.Contains(again, emergencyPortVersion) {
		t.Errorf("with an archived version in the inventory 6ca8f1c4 holds %d versions; want the %d it held, without %d",
			len(again), len(target), emergencyPortVersion)
	}

	without := rollbackSteps(recorded, target, nil, standing, inventoryWith(t), emergencyPortReader)

	if step, planned := stepOf(without, emergencyPortVersion); !planned || step.Action != RollbackUnknown || step.Migration != "" || step.WayBack != "" {
		t.Fatalf("with no entry of %d in the inventory the plan names it %+v (planned %t); want unknown", emergencyPortVersion, step, planned)
	}
}

// A version the target declares retained gets no step: the plan keeps its ID, so its schema_version
// row stays, though the inventory holds a way back for it. Retention the departing build's
// inventory alone declares is not the target's, so the same version is taken back. It calls the
// core with the target's retained set as an argument, the set a target declares beside its
// versions, so it can give a retained set though 6ca8f1c4 retains none, which it checks as well.
func TestARollbackPlanKeepsOnlyTheVersionsTheTargetRetains(t *testing.T) {
	t.Parallel()
	target := RollbackTargetVersions(RollbackTo6ca8f1c4)
	recorded := append([]int64{emergencyPortVersion, 20261225235258}, newestFirst(target)...)
	for _, row := range []struct {
		name     string
		retained []int64
		archived string
		want     []plannedVersion
	}{
		{name: "the target declares it retained", retained: []int64{emergencyPortVersion},
			archived: "20261225192954_emergency_port.rollback.sql",
			want:     []plannedVersion{{20261225235258, RollbackWayBack}}},
		{name: "only the departing build's inventory declares it retained",
			archived: "20261225192954_emergency_port.retained.rollback.sql",
			want:     []plannedVersion{{emergencyPortVersion, RollbackWayBack}, {20261225235258, RollbackWayBack}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			archived := migrations.Migration{Version: emergencyPortVersion, Name: row.archived}

			steps := rollbackSteps(recorded, target, row.retained, nil, inventoryWith(t, archived), emergencyPortReader)

			if got := plannedOf(steps); !slices.Equal(got, row.want) {
				t.Fatalf("where %s the plan is %v; want %v", row.name, got, row.want)
			}
		})
	}
	if retained := rollbackTargets[RollbackTo6ca8f1c4].retained; len(retained) != 0 {
		t.Errorf("6ca8f1c4 retains %v; want none", retained)
	}
}
