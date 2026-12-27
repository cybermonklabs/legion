package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const legacyWaitIssue = "PROOF-1"

const legacyWaitPlan = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
	values ('` + legacyWaitIssue + `', '` + legacyWaitIssue + `', '` + precheckProject + `', 'a retro', 'implementing', 1, 'in_progress', 'A1', 1);
insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
	values ('` + legacyWaitIssue + `', 1, 1, 'owner', 'plan-proof-1', 'legion-proof-proof-1-architect', '2026-12-20T06:00:00Z');`

func legacyWaitTasks(wait, needs, effect string) string {
	place := 0
	if wait == "step" {
		place = 1
	}
	return fmt.Sprintf(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position, step_wait, step_wait_since, needs%s)
		values ('%s', 1, 'a', 1, 'Make the change.', 'running', '%s', %d, 'agent', '2026-12-20T07:00:00Z', '{}'%s),
			('%s', 1, 'b', 1, 'Merge it.', 'held', 'step', 1, '', null, '%s'%s);`,
		effectColumn(effect), legacyWaitIssue, wait, place, effectValue(effect), legacyWaitIssue, needs, effectValue(effect))
}

func effectColumn(effect string) string {
	if effect == "" {
		return ""
	}
	return ", agent_wait_effect"
}

func effectValue(effect string) string {
	if effect == "" {
		return ""
	}
	return ", " + effect
}

func legacyWaitMigrations(t *testing.T) ([]migrations.Migration, int) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(all, func(m migrations.Migration) bool { return int64(m.Version) == versionLegacyAgentWaits })
	if at < 1 {
		t.Fatalf("the legacy agent waits migration and the schema before it must both be embedded: index %d", at)
	}
	return all, at
}

func legacyWaitStop(t *testing.T) string {
	t.Helper()
	all, at := legacyWaitMigrations(t)
	stops := obsoleteHoldsStopMessages(all[at].SQL)
	if len(stops) != 1 {
		t.Fatalf("the migration raises %d stops, want the one the check mirrors: %q", len(stops), stops)
	}
	return stops[0]
}

func assertLegacyWaits(t *testing.T, precheck UpgradePrecheck, where, status string, issues []string, stop string) {
	t.Helper()
	check := checkStatus(t, precheck, CheckLegacyAgentWaits)
	if check.Status != status {
		t.Fatalf("%s, the legacy wait check is %q; want %q", where, check.Status, status)
	}
	var found []UpgradeFinding
	for _, finding := range precheck.Findings {
		if finding.Migration == versionLegacyAgentWaits {
			found = append(found, finding)
		}
	}
	if len(issues) == 0 {
		if len(found) != 0 {
			t.Fatalf("%s, the legacy wait check found %+v; want none", where, found)
		}
		return
	}
	if len(found) != 1 || found[0].Condition != stop || found[0].Rows != int64(len(issues)) || !slices.Equal(found[0].Issues, issues) {
		t.Fatalf("%s, the legacy wait check found %+v; want one %q over %v", where, found, stop, issues)
	}
}

func TestTheLegacyWaitCheckMirrorsTheGuardOfItsMigration(t *testing.T) {
	t.Parallel()
	stop := legacyWaitStop(t)
	for name, tc := range map[string]struct {
		through int
		seed    []string
		status  string
		issues  []string
	}{
		"a retro at a task the plan's one sink is not": {
			seed:   []string{legacyWaitPlan, legacyWaitTasks("retro", "{a}", "0")},
			status: UpgradeRefused, issues: []string{legacyWaitIssue},
		},
		"a retro the run walks beside its merge": {
			seed: []string{legacyWaitPlan, legacyWaitTasks("retro", "{}", "0"),
				`delete from plan_tasks where task = 'b'`,
				`insert into run_retros (issue, generation, tree, started_at, retro_beside_merge)
					values ('` + legacyWaitIssue + `', 1, '` + legacyWaitIssue + `', '2026-12-20T06:00:00Z', true)`},
			status: UpgradeRefused, issues: []string{legacyWaitIssue},
		},
		"a retro at the plan's one sink": {
			seed:   []string{legacyWaitPlan, legacyWaitTasks("retro", "{}", "0"), `delete from plan_tasks where task = 'b'`},
			status: UpgradeClean,
		},
		"a retro beside no merge": {
			seed: []string{legacyWaitPlan, legacyWaitTasks("retro", "{}", "0"), `delete from plan_tasks where task = 'b'`,
				`insert into run_retros (issue, generation, tree, started_at, retro_beside_merge)
					values ('` + legacyWaitIssue + `', 1, '` + legacyWaitIssue + `', '2026-12-20T06:00:00Z', false)`},
			status: UpgradeClean,
		},
		"a wait at a step rather than a retro": {
			seed:   []string{legacyWaitPlan, legacyWaitTasks("step", "{a}", "0")},
			status: UpgradeClean,
		},
		"a retro of a generation the issue has left": {
			seed:   []string{legacyWaitPlan, legacyWaitTasks("retro", "{a}", "0"), `update issues set generation = 2 where key = '` + legacyWaitIssue + `'`},
			status: UpgradeClean,
		},
		"a wait the core owns": {
			seed:   []string{legacyWaitPlan, legacyWaitTasks("retro", "{a}", "5")},
			status: UpgradeClean,
		},
		"a store that predates the effect column": {
			through: claimStartObligationVersion,
			seed:    []string{legacyWaitPlan, legacyWaitTasks("retro", "{a}", "")},
			status:  UpgradeRefused, issues: []string{legacyWaitIssue},
		},
	} {
		t.Run(name, func(t *testing.T) {
			through := tc.through
			if through == 0 {
				through = int(versionLegacyAgentWaits) - 1
			}
			st := storeBefore(t, through)
			execAll(t, st, tc.seed...)
			assertLegacyWaits(t, precheckRead(t, st, precheckProject), name, tc.status, tc.issues, stop)
		})
	}
}

func TestTheLegacyWaitCheckAnswersAsItsMigrationRuns(t *testing.T) {
	t.Parallel()
	stop := legacyWaitStop(t)
	all, at := legacyWaitMigrations(t)
	for name, tc := range map[string]struct {
		needs   string
		refuses bool
	}{
		"the refusing arm": {needs: "{a}", refuses: true},
		"the passing arm":  {needs: "{}"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st := storeBefore(t, int(versionLegacyAgentWaits)-1)
			seed := []string{legacyWaitPlan, legacyWaitTasks("retro", tc.needs, "0")}
			if !tc.refuses {
				seed = append(seed, `delete from plan_tasks where task = 'b'`)
			}
			execAll(t, st, seed...)

			issues := []string{legacyWaitIssue}
			status := UpgradeRefused
			if !tc.refuses {
				issues, status = nil, UpgradeClean
			}
			assertLegacyWaits(t, precheckRead(t, st, precheckProject), name, status, issues, stop)

			applied, err := st.migrate(ctx, all[:at+1])
			switch {
			case tc.refuses && (err == nil || applied != 0 || !strings.Contains(err.Error(), stop+": issue "+legacyWaitIssue)):
				t.Fatalf("the migration over the refusing arm applied %d migrations: %v; want it stopped at %q naming %s",
					applied, err, stop, legacyWaitIssue)
			case !tc.refuses && (err != nil || applied != 1):
				t.Fatalf("the migration over the passing arm applied %d migrations: %v; want it applied", applied, err)
			}
		})
	}
}

const besideMergeVersion = 20261201090000

// A store that never ran 20261201090000_run_retro_beside_merge has no run_retros.retro_beside_merge,
// and that migration adds the column false for every row it finds, so the check reads an absent
// column as false. Its proof is the migration itself: run over the same store it adds the column,
// and 20261218200127's own guard then answers as the check did.
func TestTheLegacyWaitCheckReadsAnAbsentBesideMergeAsFalse(t *testing.T) {
	t.Parallel()
	stop := legacyWaitStop(t)
	all, at := legacyWaitMigrations(t)
	for name, tc := range map[string]struct {
		needs   string
		retro   bool
		refuses bool
	}{
		"a retro at a task the plan's one sink is not":                         {needs: "{a}", refuses: true},
		"a retro the run only walks beside its merge where the column says so": {needs: "{}", retro: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := storeBefore(t, int(versionLegacyAgentWaits)-1)
			seed := []string{legacyWaitPlan, legacyWaitTasks("retro", tc.needs, "0"),
				`alter table run_retros drop column retro_beside_merge`,
				fmt.Sprintf(`delete from schema_version where version = %d`, besideMergeVersion)}
			if tc.retro {
				seed = append(seed, `delete from plan_tasks where task = 'b'`,
					`insert into run_retros (issue, generation, tree, started_at)
						values ('`+legacyWaitIssue+`', 1, '`+legacyWaitIssue+`', '2026-12-20T06:00:00Z')`)
			}
			execAll(t, st, seed...)

			issues := []string{legacyWaitIssue}
			status := UpgradeRefused
			if !tc.refuses {
				issues, status = nil, UpgradeClean
			}
			assertLegacyWaits(t, precheckRead(t, st, precheckProject), name, status, issues, stop)

			applied, err := st.migrate(ctx, all[:at+1])
			switch {
			case tc.refuses && (err == nil || !strings.Contains(err.Error(), stop+": issue "+legacyWaitIssue)):
				t.Fatalf("the migrations over the refusing arm applied %d: %v; want them stopped at %q naming %s",
					applied, err, stop, legacyWaitIssue)
			case !tc.refuses && err != nil:
				t.Fatalf("the migrations over the passing arm applied %d: %v; want them applied", applied, err)
			}
			if tc.refuses {
				return
			}
			if got := rowsAsText(t, st, `select retro_beside_merge::text from run_retros`); !slices.Equal(got, []string{"false"}) {
				t.Fatalf("the column the migration added reads %v; want the false the check read while it was absent", got)
			}
		})
	}
}

func TestTheLegacyWaitCheckSkipsARecordedMigration(t *testing.T) {
	t.Parallel()
	st := storeBefore(t, int(versionLegacyAgentWaits)-1)
	execAll(t, st, legacyWaitPlan, legacyWaitTasks("retro", "{a}", "0"))
	assertLegacyWaits(t, precheckRead(t, st, precheckProject), "before the version is recorded",
		UpgradeRefused, []string{legacyWaitIssue}, legacyWaitStop(t))

	execAll(t, st, fmt.Sprintf(`insert into schema_version (version) values (%d)`, versionLegacyAgentWaits))

	assertLegacyWaits(t, precheckRead(t, st, precheckProject), "once the version is recorded", CheckAlreadyApplied, nil, "")
}

func TestTheObsoleteHoldCheckCountsEachStopItsMigrationRaises(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	all, holds := obsoleteHoldsMigrations(t)
	st := emptyStore(t)
	if _, err := st.migrate(ctx, all[:holds]); err != nil {
		t.Fatalf("migrate to the schema of the release before: %v", err)
	}
	recordBoot(t, st, precheckProject)
	if _, err := st.Pool().Exec(ctx, obsoleteHoldsStopsFixture, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("seed one held issue for each stop: %v", err)
	}

	precheck := precheckRead(t, st, precheckProject)
	if check := checkStatus(t, precheck, CheckObsoleteHolds); check.Status != UpgradeRefused || precheck.Status != UpgradeRefused {
		t.Fatalf("over the fixture of every stop the check is %q and the precheck %q; want both %q",
			check.Status, precheck.Status, UpgradeRefused)
	}
	want := obsoleteHoldsStopMessages(all[holds].SQL)
	var found []string
	for _, finding := range precheck.Findings {
		if finding.Migration != versionObsoleteHolds || !slices.Contains(want, finding.Condition) {
			continue
		}
		if finding.Rows != int64(len(finding.Issues)) {
			t.Fatalf("the finding %+v counts %d rows over %d issues", finding, finding.Rows, len(finding.Issues))
		}
		found = append(found, finding.Condition)
	}
	if !slices.Equal(found, want) {
		t.Fatalf("the check reports the conditions\n%q\nwant the stops the migration raises\n%q", found, want)
	}

	execAll(t, st, fmt.Sprintf(`insert into schema_version (version) values (%d)`, versionObsoleteHolds))

	skipped := precheckRead(t, st, precheckProject)
	if check := checkStatus(t, skipped, CheckObsoleteHolds); check.Status != CheckAlreadyApplied || len(skipped.Findings) != 0 {
		t.Fatalf("over the same rows with the version recorded the check is %q with %d findings; want %q and none",
			check.Status, len(skipped.Findings), CheckAlreadyApplied)
	}
}

func TestAProvenRefusalOutranksACheckThatCannotBeRead(t *testing.T) {
	t.Parallel()
	st := storeBefore(t, int(versionLegacyAgentWaits)-1)
	execAll(t, st, legacyWaitPlan, legacyWaitTasks("retro", "{a}", "0"),
		`alter table core_subjects rename to core_subjects_renamed`)

	refused := precheckRead(t, st, precheckProject)
	if refused.Status != UpgradeRefused || refused.Error != nil {
		t.Fatalf("with a refusal in hand and a later check unreadable the precheck is %q with error %v; want %q and none",
			refused.Status, refused.Error, UpgradeRefused)
	}
	if check := checkStatus(t, refused, CheckObsoleteHolds); check.Status != UpgradeUnknown || check.Code() != PrecheckErrorSchema {
		t.Fatalf("the obsolete hold check over a renamed relation is %q with code %q; want %q and %q",
			check.Status, check.Code(), UpgradeUnknown, PrecheckErrorSchema)
	}

	execAll(t, st, `update plan_tasks set step_wait = '', step_wait_since = null where task = 'a'`)

	unknown := precheckRead(t, st, precheckProject)
	if unknown.Status != UpgradeUnknown || unknown.Error == nil || *unknown.Error != PrecheckErrorSchema {
		t.Fatalf("with the refusal cleared the precheck is %q with error %v; want %q and %q",
			unknown.Status, unknown.Error, UpgradeUnknown, PrecheckErrorSchema)
	}
}
