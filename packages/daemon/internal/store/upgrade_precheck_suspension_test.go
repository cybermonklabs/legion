package store

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const suspensionIssue = "PROOF-1"

const suspensionOther = "PROOF-2"

func lossyStore(t *testing.T) *Store {
	t.Helper()
	st := storeBefore(t, int(versionIdleReleaseRemoved)-1)
	recordBoot(t, st, precheckProject)
	return st
}

func claimSeed(token, issue, state, columns, values string) string {
	return fmt.Sprintf(`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak%s)
		values ('%s', 'proof', '%s', '%s', 'implementer', 1, 'ses-%s', '', '%s', 0, 0, 0, 0%s)`,
		columns, token, issue, issue, token, state, values)
}

func outboxSeed(kind, issue, payload string) string {
	return fmt.Sprintf(`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('%s', '%s', '%s'::jsonb, 0, now(), '')`, kind, issue, payload)
}

func releaseSeed(issue string, committed bool, wake int, rows string) string {
	return fmt.Sprintf(`insert into issue_releases (project, issue, generation, boundary_row, started_row, role,
		first_row, last_row, kind, committed, wake_row)
		values ('%s', '%s', 1, %s, 0, 'implementer', %s, %s, 'idle', %t, %d)`,
		precheckProject, issue, rows, rows, rows, committed, wake)
}

func findingsOf(precheck UpgradePrecheck, version int64) []UpgradeFinding {
	var found []UpgradeFinding
	for _, finding := range precheck.Findings {
		if finding.Migration == version {
			found = append(found, finding)
		}
	}
	return found
}

func assertSuspension(t *testing.T, precheck UpgradePrecheck, where string, version int64, findings int, issues []string) {
	t.Helper()
	check := checkStatus(t, precheck, CheckSuspensionPreservation)
	if check.Status != UpgradeRefused || precheck.Status != UpgradeRefused || precheck.Error != nil {
		t.Fatalf("%s, the preservation check is %q and the precheck %q with error %v; want both %q and no error",
			where, check.Status, precheck.Status, precheck.Error, UpgradeRefused)
	}
	found := findingsOf(precheck, version)
	var named []string
	seen := map[string]bool{}
	for _, finding := range found {
		if finding.Condition == "" || seen[finding.Condition] {
			t.Fatalf("%s, the finding %+v names no condition of its own", where, finding)
		}
		seen[finding.Condition] = true
		if finding.Rows != int64(len(finding.Issues)) {
			t.Fatalf("%s, the finding %+v counts %d rows over %d issues", where, finding, finding.Rows, len(finding.Issues))
		}
		named = append(named, finding.Issues...)
	}
	slices.Sort(named)
	named = slices.Compact(named)
	if len(found) != findings || !slices.Equal(named, issues) {
		t.Fatalf("%s, migration %d is refused by %d conditions over %v; want %d over %v",
			where, version, len(found), named, findings, issues)
	}
}

func runLossyMigrations(t *testing.T, st *Store) {
	t.Helper()
	if _, err := st.migrate(t.Context(), migrationsThrough(t, int(versionClaimSuspensionRemoved))); err != nil {
		t.Fatalf("run the lossy migrations: %v", err)
	}
}

func TestEachLossyStatementRefusesTheRowsItWouldRewrite(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		version  int64
		findings int
		issues   []string
		seed     []string
		readback string
		after    []string
	}{
		"the queued rows of an idle release in flight": {
			version: versionIdleReleaseRemoved, findings: 2, issues: []string{suspensionIssue},
			seed: []string{
				outboxSeed("issue_release", suspensionIssue, `{"op":"teardown"}`),
				releaseSeed(suspensionIssue, false, 0, `(select o.id from outbox o where o.issue = '`+suspensionIssue+`')`),
				outboxSeed("issue_release", suspensionOther, `{"op":"teardown"}`),
			},
			readback: `select issue from outbox order by id`,
			after:    []string{suspensionOther},
		},
		"a queued start the release resume marks": {
			version: versionIdleReleaseRemoved, findings: 1, issues: []string{suspensionIssue},
			seed: []string{
				outboxSeed("supervise", suspensionIssue, `{"op":"start","releaseResume":true}`),
				outboxSeed("supervise", suspensionOther, `{"op":"start"}`),
			},
			readback: `select issue || ' ' || coalesce(payload->>'releaseResume', '-') from outbox order by id`,
			after:    []string{suspensionIssue + " -", suspensionOther + " -"},
		},
		"a claim the idle release stopped": {
			version: versionIdleReleaseRemoved, findings: 1, issues: []string{suspensionIssue},
			seed: []string{
				claimSeed("legion-proof-proof-1-implementer", suspensionIssue, "suspended", ", suspended_by", ", 'released'"),
				claimSeed("legion-proof-proof-2-implementer", suspensionOther, "queued", ", suspended_by", ", 'released'"),
			},
			readback: `select issue || ' ' || state from claims order by issue`,
			after:    []string{suspensionIssue + " queued", suspensionOther + " queued"},
		},
		"a queued release of a pod": {
			version: versionIdleReleaseRemoved, findings: 1, issues: []string{suspensionIssue},
			seed: []string{
				outboxSeed("supervise", suspensionIssue, `{"op":"release"}`),
				outboxSeed("supervise", suspensionOther, `{"op":"start"}`),
			},
			readback: `select issue from outbox order by id`,
			after:    []string{suspensionOther},
		},
		"a queued workspace check and the heads it reads": {
			version: versionIdleReleaseRemoved, findings: 1, issues: []string{suspensionIssue},
			seed: []string{
				outboxSeed("issue_bundle", suspensionIssue, `{"allHeads":true}`),
				outboxSeed("issue_bundle", suspensionOther, `{}`),
			},
			readback: `select issue || ' ' || coalesce(payload->>'allHeads', '-') from outbox order by id`,
			after:    []string{suspensionIssue + " -", suspensionOther + " -"},
		},
		"a queued teardown and the read it confirmed": {
			version: versionIdleReleaseRemoved, findings: 1, issues: []string{suspensionIssue},
			seed: []string{
				outboxSeed("issue_release", suspensionIssue, `{"readScope":"unrecorded","readConfirmed":true}`),
				outboxSeed("issue_release", suspensionOther, `{}`),
			},
			readback: `select issue || ' ' || coalesce(payload->>'readScope', '-') from outbox order by id`,
			after:    []string{suspensionIssue + " -", suspensionOther + " -"},
		},
		"an issue release and the wake it paired": {
			version: versionIdleReleaseRemoved, findings: 1, issues: []string{suspensionIssue},
			seed: []string{
				releaseSeed(suspensionIssue, true, 7, "1"),
				releaseSeed(suspensionOther, true, 0, "1"),
			},
			readback: `select issue from issue_releases order by issue`,
			after:    []string{suspensionIssue, suspensionOther},
		},
		"a pod replacement and the pause hold it names": {
			version: versionIdleReleaseRemoved, findings: 1, issues: []string{suspensionIssue},
			seed: []string{
				`insert into pod_replacements (project, operation, issue, pod_uid, takes, target_uid, record, pause_hold_id)
					values ('proof', 'first', '` + suspensionIssue + `', 'pod-1', 'pod', 'uid-1', '{}'::jsonb, 1)`,
				`insert into pod_replacements (project, operation, issue, pod_uid, takes, target_uid, record)
					values ('proof', 'second', '` + suspensionOther + `', 'pod-2', 'pod', 'uid-2', '{}'::jsonb)`,
			},
			readback: `select issue from pod_replacements order by issue`,
			after:    []string{suspensionIssue, suspensionOther},
		},
		"an open wake of a released pod": {
			version: versionIdleReleaseRemoved, findings: 1, issues: []string{suspensionIssue},
			seed: []string{
				`insert into pod_resumes (release_id, project, issue, role, claim, kind, at)
					values (0, 'proof', '` + suspensionIssue + `', 'implementer', 'legion-proof-proof-1-implementer', 'delivery', now())`,
				`insert into pod_resumes (release_id, project, issue, role, claim, kind, at, closed_at)
					values (0, 'proof', '` + suspensionOther + `', 'implementer', 'legion-proof-proof-2-implementer', 'delivery', now(), now())`,
			},
			readback: `select (to_regclass('pod_resumes') is null)::text`,
			after:    []string{"true"},
		},
		"an armed backstop that has not fired": {
			version: versionIdleReleaseRemoved, findings: 1, issues: []string{suspensionIssue},
			seed: []string{
				`insert into pod_wake_backstops (project, issue, role, due_at) values ('proof', '` + suspensionIssue + `', 'implementer', now())`,
				`insert into pod_wake_backstops (project, issue, role, due_at, fired) values ('proof', '` + suspensionOther + `', 'implementer', now(), true)`,
			},
			readback: `select (to_regclass('pod_wake_backstops') is null)::text`,
			after:    []string{"true"},
		},
		"an open pod hold of a project pause": {
			version: versionIdleReleaseRemoved, findings: 1, issues: []string{suspensionIssue},
			seed: []string{
				`insert into project_pauses (id, project, began_at, by_kind, reason) values (1, '` + precheckProject + `', now(), 'operator', 'a pause')`,
				`insert into project_pause_pod_holds (pause_id, project, issue, held_at)
					values (1, '` + precheckProject + `', '` + suspensionIssue + `', now())`,
				`insert into project_pause_pod_holds (pause_id, project, issue, held_at, ended_at, ended_why)
					values (1, '` + precheckProject + `', '` + suspensionOther + `', now(), now(), 'resumed')`,
			},
			readback: `select (to_regclass('project_pause_pod_holds') is null)::text`,
			after:    []string{"true"},
		},
		"a claim the operator stopped": {
			version: versionSuspensionRemoved, findings: 1, issues: []string{suspensionIssue},
			seed: []string{
				claimSeed("legion-proof-proof-1-implementer", suspensionIssue, "suspended", ", suspended_by", ", 'operator'"),
				claimSeed("legion-proof-proof-2-implementer", suspensionOther, "queued", ", suspended_by", ", 'operator'"),
			},
			readback: `select issue || ' ' || state from claims order by issue`,
			after:    []string{suspensionIssue + " queued", suspensionOther + " queued"},
		},
		"a pod hold of an operator suspension": {
			version: versionSuspensionRemoved, findings: 1, issues: []string{suspensionIssue},
			seed: []string{
				`insert into pod_holds (project, issue, reason, first_at, at)
					values ('proof', '` + suspensionIssue + `', 'unowned_operator_suspended', now(), now())`,
				`insert into pod_holds (project, issue, reason, first_at, at)
					values ('proof', '` + suspensionOther + `', 'unowned_no_claim', now(), now())`,
			},
			readback: `select issue from pod_holds order by issue`,
			after:    []string{suspensionOther},
		},
		"a claim that records when it stopped": {
			version: versionSuspensionRemoved, findings: 1, issues: []string{suspensionIssue},
			seed: []string{
				claimSeed("legion-proof-proof-1-implementer", suspensionIssue, "suspended", ", stopped_at", ", now()"),
				claimSeed("legion-proof-proof-2-implementer", suspensionOther, "retired", ", stopped_at", ", now()"),
			},
			readback: `select count(*)::text from information_schema.columns where table_name = 'claims' and column_name = 'stopped_at'`,
			after:    []string{"0"},
		},
		"a queued start of a backstop's wake": {
			version: versionBackstopWakesRemoved, findings: 1, issues: []string{suspensionIssue},
			seed: []string{
				outboxSeed("supervise", suspensionIssue, `{"op":"start","wakeKind":"backstop"}`),
				outboxSeed("supervise", suspensionOther, `{"op":"start","wakeKind":"message"}`),
			},
			readback: `select issue from outbox order by id`,
			after:    []string{suspensionOther},
		},
		"a suspended claim and its process": {
			version: versionClaimSuspensionRemoved, findings: 3, issues: []string{suspensionIssue},
			seed: []string{
				claimSeed("legion-proof-proof-1-implementer", suspensionIssue, "suspended",
					", suspended_by, step_suspended, locator", ", 'daemon', true, '{\"pod\":\"pod-1\"}'::jsonb"),
				claimSeed("legion-proof-proof-2-implementer", suspensionOther, "queued",
					", suspended_by, step_suspended", ", 'daemon', true"),
			},
			readback: `select issue || ' ' || state || ' ' || coalesce(locator::text, '-') from claims order by issue`,
			after:    []string{suspensionIssue + " queued -", suspensionOther + " queued -"},
		},
		"a queued start the exit wake marks": {
			version: versionClaimSuspensionRemoved, findings: 1, issues: []string{suspensionIssue},
			seed: []string{
				outboxSeed("supervise", suspensionIssue, `{"op":"start","exitWake":true}`),
				outboxSeed("supervise", suspensionOther, `{"op":"start"}`),
			},
			readback: `select issue || ' ' || coalesce(payload->>'exitWake', '-') from outbox order by id`,
			after:    []string{suspensionIssue + " -", suspensionOther + " -"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := lossyStore(t)
			execAll(t, st, tc.seed...)

			assertSuspension(t, precheckRead(t, st, precheckProject), name, tc.version, tc.findings, tc.issues)

			runLossyMigrations(t, st)
			if got := rowsAsText(t, st, tc.readback); !slices.Equal(got, tc.after) {
				t.Fatalf("%s, the store after the migrations reads %v; want %v", name, got, tc.after)
			}
		})
	}
}

func TestAStoreWithNoRowsTheLossyMigrationsRewriteUpgrades(t *testing.T) {
	t.Parallel()
	st := lossyStore(t)
	execAll(t, st,
		claimSeed("legion-proof-proof-2-implementer", suspensionOther, "queued", ", suspended_by, step_suspended", ", 'daemon', true"),
		outboxSeed("supervise", suspensionOther, `{"op":"start"}`),
		releaseSeed(suspensionOther, true, 0, "1"),
		`insert into pod_resumes (release_id, project, issue, role, claim, kind, at, closed_at)
			values (0, 'proof', '`+suspensionOther+`', 'implementer', 'legion-proof-proof-2-implementer', 'delivery', now(), now())`,
		`insert into pod_wake_backstops (project, issue, role, due_at, fired) values ('proof', '`+suspensionOther+`', 'implementer', now(), true)`)

	precheck := precheckRead(t, st, precheckProject)
	if precheck.Status != UpgradeClean || len(precheck.Findings) != 0 {
		t.Fatalf("over a store of finished rows the precheck is %q with %+v; want %q and no finding",
			precheck.Status, precheck.Findings, UpgradeClean)
	}
	runLossyMigrations(t, st)
}

func TestAnUpgradedStoreReportsNoHistoryOfWhatTheMigrationsTook(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	recordBoot(t, st, precheckProject)

	precheck := precheckRead(t, st, precheckProject)
	if check := checkStatus(t, precheck, CheckSuspensionPreservation); check.Status != CheckAlreadyApplied || precheck.Status != UpgradeClean {
		t.Fatalf("over an upgraded store the preservation check is %q and the precheck %q; want %q and %q",
			check.Status, precheck.Status, CheckAlreadyApplied, UpgradeClean)
	}
	for _, version := range precheck.SuspensionVersions {
		if !version.Applied || version.History != HistoryUnavailable {
			t.Fatalf("over an upgraded store version %d reads applied %t with history %q; want applied and %q",
				version.Migration, version.Applied, version.History, HistoryUnavailable)
		}
	}
}

func TestOnlyThePendingLossyVersionsRefuse(t *testing.T) {
	t.Parallel()
	st := lossyStore(t)
	applyVersion(t, st, int(versionIdleReleaseRemoved))
	execAll(t, st, claimSeed("legion-proof-proof-1-implementer", suspensionIssue, "suspended", ", suspended_by", ", 'daemon'"))

	precheck := precheckRead(t, st, precheckProject)
	if precheck.Status != UpgradeRefused {
		t.Fatalf("with a suspended claim and %d pending the precheck is %q; want %q",
			versionClaimSuspensionRemoved, precheck.Status, UpgradeRefused)
	}
	for _, finding := range precheck.Findings {
		if finding.Migration != versionClaimSuspensionRemoved {
			t.Fatalf("the precheck refuses migration %d over %+v; want only %d", finding.Migration, finding, versionClaimSuspensionRemoved)
		}
	}
	for _, version := range precheck.SuspensionVersions {
		applied := version.Migration == versionIdleReleaseRemoved
		if version.Applied != applied {
			t.Fatalf("version %d reads applied %t; want %t", version.Migration, version.Applied, applied)
		}
	}
}

func recheckOf(t *testing.T, st *Store, ctx context.Context, version int64) (UpgradePrecheck, error) {
	t.Helper()
	session, err := st.PG().Session(ctx)
	if err != nil {
		return UpgradePrecheck{}, err
	}
	defer session.Release(ctx)
	var precheck UpgradePrecheck
	err = session.Migrate(ctx, func(ctx context.Context, tx *pg.MigrationTx) error {
		precheck = RecheckUpgradeVersion(ctx, tx, precheckProject, version)
		return nil
	})
	return precheck, err
}

func TestARecheckInTheMigrationTransactionReadsTheVersionItIsAbout(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := lossyStore(t)

	clean, err := recheckOf(t, st, ctx, versionClaimSuspensionRemoved)
	if err != nil || clean.Stops() {
		t.Fatalf("the recheck of a store with no suspended claim is %q (%v); want it clean", clean.Status, err)
	}
	another, err := recheckOf(t, st, ctx, int64(claimStartObligationVersion))
	if err != nil || another.Stops() || len(another.Checks) != 0 {
		t.Fatalf("the recheck of a version no check guards is %q with %d checks (%v); want clean with none",
			another.Status, len(another.Checks), err)
	}

	execAll(t, st, claimSeed("legion-proof-proof-1-implementer", suspensionIssue, "suspended", ", suspended_by", ", 'daemon'"))

	refused, err := recheckOf(t, st, ctx, versionClaimSuspensionRemoved)
	if err != nil || refused.Status != UpgradeRefused || len(findingsOf(refused, versionClaimSuspensionRemoved)) == 0 {
		t.Fatalf("the recheck over a suspended claim is %q with %+v (%v); want %q with its findings",
			refused.Status, refused.Findings, err, UpgradeRefused)
	}
}

func TestARecheckWaitsForAWriterOfTheRelationsItReads(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := lossyStore(t)
	writer := sessionOn(t, st.Pool().Config().ConnConfig, "a writer of claims")
	tx, err := writer.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the writer's transaction: %v", err)
	}
	if _, err := tx.Exec(ctx, claimSeed("legion-proof-proof-1-implementer", suspensionIssue, "suspended", ", suspended_by", ", 'daemon'")); err != nil {
		t.Fatalf("write the suspended claim: %v", err)
	}

	answered := make(chan UpgradePrecheck, 1)
	failed := make(chan error, 1)
	go func() {
		precheck, err := recheckOf(t, st, context.WithoutCancel(ctx), versionClaimSuspensionRemoved)
		if err != nil {
			failed <- err
			return
		}
		answered <- precheck
	}()

	testwait.Eventually(t, "the recheck waits for the lock the writer holds on claims", func() bool {
		return len(rowsAsText(t, st, `select 'waiting' from pg_locks
			where relation = 'claims'::regclass and mode = 'ShareLock' and not granted`)) == 1
	})
	select {
	case precheck := <-answered:
		t.Fatalf("the recheck answered %q while the writer held its transaction open", precheck.Status)
	case err := <-failed:
		t.Fatalf("the recheck failed while the writer held its transaction open: %v", err)
	default:
	}

	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the writer's claim: %v", err)
	}
	select {
	case precheck := <-answered:
		if precheck.Status != UpgradeRefused {
			t.Fatalf("the recheck after the writer committed is %q with %+v; want %q",
				precheck.Status, precheck.Findings, UpgradeRefused)
		}
	case err := <-failed:
		t.Fatalf("the recheck after the writer committed failed: %v", err)
	case <-testwait.Context(t).Done():
		t.Fatal("the recheck gave no answer once the writer committed")
	}
}
