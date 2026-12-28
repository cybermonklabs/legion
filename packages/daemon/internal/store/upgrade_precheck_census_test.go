package store

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const censusOther = "OTHER"

func censusStore(t *testing.T) *Store {
	t.Helper()
	st := storeBefore(t, obsoleteHoldsVersion-1)
	recordBoot(t, st, precheckProject)
	return st
}

func censusFindings(t *testing.T, precheck UpgradePrecheck) []UpgradeFinding {
	t.Helper()
	var found []UpgradeFinding
	for _, finding := range precheck.Findings {
		if finding.Migration == 0 {
			found = append(found, finding)
		}
	}
	return found
}

func assertCensus(t *testing.T, precheck UpgradePrecheck, where, status, code string, projects []string) {
	t.Helper()
	census := checkStatus(t, precheck, CheckWriterCensus)
	if census.Status != status || census.Code() != code {
		t.Fatalf("%s, the census is %q with code %q; want %q and %q", where, census.Status, census.Code(), status, code)
	}
	var named []string
	for _, finding := range censusFindings(t, precheck) {
		if finding.Condition == "" {
			t.Fatalf("%s, a census finding names no evidence: %+v", where, finding)
		}
		if (len(finding.Projects) > 0 && finding.Rows != int64(len(finding.Projects))) || finding.Rows < 1 || len(finding.Issues) != 0 {
			t.Fatalf("%s, the census finding %+v counts %d rows for %d projects, or names an issue",
				where, finding, finding.Rows, len(finding.Projects))
		}
		named = append(named, finding.Projects...)
	}
	slices.Sort(named)
	named = slices.Compact(named)
	if !slices.Equal(named, projects) {
		t.Fatalf("%s, the census names %v; want %v", where, named, projects)
	}
}

func holdOf(t *testing.T, st *Store, project string, pid int, host string) *ProjectLock {
	t.Helper()
	return takeHeld(t, st, project, ProjectLockOptions{IdleBound: time.Minute, pid: pid, host: host})
}

func takeWriterGate(t *testing.T, st *Store, project string) func() {
	t.Helper()
	ctx := t.Context()
	conn := sessionOn(t, st.Pool().Config().ConnConfig, "a writer of "+project)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the writing transaction of %s: %v", project, err)
	}
	release := func() {
		done, cancel := testwait.TeardownContext(t)
		defer cancel()
		_ = tx.Rollback(done)
	}
	t.Cleanup(release)
	if err := pg.TakeLock(ctx, tx, pg.KeyLeader, project); err != nil {
		t.Fatalf("take the writer gate of %s: %v", project, err)
	}
	return release
}

func takeHoldKeyUnnamed(t *testing.T, st *Store, project string) {
	t.Helper()
	ctx := t.Context()
	conn := sessionOn(t, st.Pool().Config().ConnConfig, "a session of no daemon")
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a transaction of the unnamed session: %v", err)
	}
	_, took, _, err := pg.TryLockDaemon(ctx, tx, project)
	if err != nil || !took {
		t.Fatalf("take the hold key of %s from an unnamed session: took %t, %v", project, took, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the take of %s's hold key: %v", project, err)
	}
}

func TestTheWriterCensusRefusesTheLiveHoldOfAnotherProject(t *testing.T) {
	t.Parallel()
	st := censusStore(t)
	assertCensus(t, precheckRead(t, st, precheckProject), "with no other session", UpgradeClean, "", nil)

	holdOf(t, st, censusOther, 31, "other.example")

	precheck := precheckRead(t, st, precheckProject)
	assertCensus(t, precheck, "while another project's first boot holds its key", UpgradeRefused, "", []string{censusOther})
	if precheck.Status != UpgradeRefused || precheck.Error != nil {
		t.Fatalf("the precheck is %q with error %v; want %q and none", precheck.Status, precheck.Error, UpgradeRefused)
	}
}

func TestTheWriterCensusPassesTheServingDaemonAndReadsItAsForeignToAnother(t *testing.T) {
	t.Parallel()
	st := censusStore(t)
	holdOf(t, st, precheckProject, 4242, "holder.example")

	assertCensus(t, precheckRead(t, st, precheckProject), "while the expected project's own daemon holds its key", UpgradeClean, "", nil)
	assertCensus(t, precheckRead(t, st, censusOther), "while that daemon is foreign to the project asked for",
		UpgradeRefused, "", []string{precheckProject})
}

func TestTheWriterCensusCannotNameADaemonThatOnlyTheTablesRecord(t *testing.T) {
	t.Parallel()
	st := censusStore(t)
	execAll(t, st,
		`insert into daemon_boot (project, started_at, stopped_at) values ('`+censusOther+`', now(), now())`,
		`insert into leader (project, epoch) values ('`+censusOther+`', 1)`)

	assertCensus(t, precheckRead(t, st, precheckProject), "while another project's boot and epoch stand with no live key",
		UpgradeUnknown, PrecheckErrorWriterUnknown, []string{censusOther})

	execAll(t, st,
		`delete from daemon_boot where project = '`+censusOther+`'`,
		`delete from leader where project = '`+censusOther+`'`)
	assertCensus(t, precheckRead(t, st, precheckProject), "once no table records another project", UpgradeClean, "", nil)
}

func TestTheWriterCensusReadsTheWriterGateOfEachProject(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		gate     string
		recorded bool
		status   string
		code     string
		projects []string
	}{
		"another project writes under its epoch":   {gate: censusOther, recorded: true, status: UpgradeRefused, projects: []string{censusOther}},
		"a writer no table of this store names":    {gate: "GHOST", status: UpgradeUnknown, code: PrecheckErrorWriterUnknown},
		"the expected project's own daemon writes": {gate: precheckProject, status: UpgradeClean},
	} {
		t.Run(name, func(t *testing.T) {
			st := censusStore(t)
			if tc.recorded {
				execAll(t, st, `insert into leader (project, epoch) values ('`+tc.gate+`', 1)`)
			}
			takeWriterGate(t, st, tc.gate)
			assertCensus(t, precheckRead(t, st, precheckProject), name, tc.status, tc.code, tc.projects)
		})
	}
}

func TestTheWriterCensusCannotNameTheUnnamedHolderOfAForeignKey(t *testing.T) {
	t.Parallel()
	st := censusStore(t)
	execAll(t, st, `insert into daemon_boot (project, started_at) values ('`+censusOther+`', now())`)
	takeHoldKeyUnnamed(t, st, censusOther)

	assertCensus(t, precheckRead(t, st, precheckProject), "while a session no name reads holds another project's key",
		UpgradeUnknown, PrecheckErrorWriterUnknown, []string{censusOther})
}

func TestTheWriterCensusLeavesTheOtherSingleKeyLocksAlone(t *testing.T) {
	t.Parallel()
	st := censusStore(t)
	ctx := t.Context()
	merges := sessionOn(t, st.Pool().Config().ConnConfig, "a reader of merges")
	took, err := pg.TryLock(ctx, merges, pg.KeyMergeRead)
	if err != nil || !took {
		t.Fatalf("take the merge read key: took %t, %v", took, err)
	}
	lifecycle := sessionOn(t, st.Pool().Config().ConnConfig, "a writer of an issue's outbox")
	tx, err := lifecycle.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the outbox writer's transaction: %v", err)
	}
	t.Cleanup(func() {
		done, cancel := testwait.TeardownContext(t)
		defer cancel()
		_ = tx.Rollback(done)
	})
	if err := pg.TakeLock(ctx, tx, pg.KeyOutboxLifecycle, legacyWaitIssue); err != nil {
		t.Fatalf("take the lifecycle key of %s: %v", legacyWaitIssue, err)
	}

	precheck := precheckRead(t, st, precheckProject)
	assertCensus(t, precheck, "while sessions hold the merge read key and an issue's lifecycle key", UpgradeClean, "", nil)
	if precheck.Status != UpgradeClean || precheck.Error != nil {
		t.Fatalf("over a healthy store the precheck is %q with error %v; want %q and none",
			precheck.Status, precheck.Error, UpgradeClean)
	}
}

func unreadCensusProjects(t *testing.T, st *Store) []string {
	t.Helper()
	ctx := t.Context()
	tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin the census's read-only transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	columns, err := readColumns(ctx, tx, precheckRelations)
	if err != nil {
		t.Fatalf("read the columns the census reads: %v", err)
	}
	return censusCheck(ctx, tx, precheckProject, columns).unreadProjects
}

func TestTheWriterCensusReadsOnlyAFencedRetirementAsAWriterGone(t *testing.T) {
	t.Parallel()
	st := retirementStore(t)
	execAll(t, st, `insert into daemon_boot (project, started_at, stopped_at) values ('`+censusOther+`', now(), now())`)
	epoch := takeEpochOf(t, st, censusOther)
	assertCensus(t, precheckRead(t, st, precheckProject), "while another project's boot and epoch stand with no retirement",
		UpgradeUnknown, PrecheckErrorWriterUnknown, []string{censusOther})
	if got := unreadCensusProjects(t, st); !slices.Equal(got, []string{censusOther}) {
		t.Fatalf("the unknown census reads the projects %v as unread; want %v", got, []string{censusOther})
	}

	execAll(t, st, fmt.Sprintf(`insert into writer_retirements (project, fenced_epoch, retired_at) values ('%s', %d, now())`,
		censusOther, epoch))
	assertCensus(t, precheckRead(t, st, precheckProject), "once a retirement fences that project's epoch", UpgradeClean, "", nil)
	if got := unreadCensusProjects(t, st); len(got) != 0 {
		t.Fatalf("the clean census reads the projects %v as unread; want none", got)
	}

	if later := takeEpochOf(t, st, censusOther); later != epoch+1 {
		t.Fatalf("the later take of %s read epoch %d; want %d", censusOther, later, epoch+1)
	}
	assertCensus(t, precheckRead(t, st, precheckProject), "once a later take moved that project's epoch past the retirement",
		UpgradeUnknown, PrecheckErrorWriterUnknown, []string{censusOther})
	if got := unreadCensusProjects(t, st); !slices.Equal(got, []string{censusOther}) {
		t.Fatalf("after the later take the census reads the projects %v as unread; want %v", got, []string{censusOther})
	}
}

func TestTheWriterCensusReadsNoWriterIntoTheLocksOfItsOwnSession(t *testing.T) {
	t.Parallel()
	st := retirementStore(t)
	epoch := takeEpochOf(t, st, censusOther)
	execAll(t, st, fmt.Sprintf(`insert into writer_retirements (project, fenced_epoch, retired_at) values ('%s', %d, now())`,
		censusOther, epoch))
	ctx := t.Context()
	conn := sessionOn(t, st.Pool().Config().ConnConfig, "the conversion of "+precheckProject)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the reading transaction: %v", err)
	}
	t.Cleanup(func() {
		done, cancel := testwait.TeardownContext(t)
		defer cancel()
		_ = tx.Rollback(done)
	})
	var took bool
	if err := tx.QueryRow(ctx, fmt.Sprintf("select pg_try_advisory_xact_lock(%d, hashtext($1))", pg.NamespaceLeader),
		censusOther).Scan(&took); err != nil || !took {
		t.Fatalf("take the writer gate of %s on the reading session: took %t, %v", censusOther, took, err)
	}

	assertCensus(t, PrecheckUpgrade(ctx, tx, precheckProject), "while the reading session itself holds another project's writer gate",
		UpgradeClean, "", nil)
	assertCensus(t, precheckRead(t, st, precheckProject), "while another session holds that writer gate",
		UpgradeRefused, "", []string{censusOther})
}

const censusThird = "THIRD"

func censusFindingOf(t *testing.T, precheck UpgradePrecheck, condition string) (UpgradeFinding, bool) {
	t.Helper()
	var found []UpgradeFinding
	for _, finding := range censusFindings(t, precheck) {
		if finding.Condition == condition {
			found = append(found, finding)
		}
	}
	if len(found) > 1 {
		t.Fatalf("the census prints %d findings of %q; want at most one: %+v", len(found), condition, found)
	}
	if len(found) == 0 {
		return UpgradeFinding{}, false
	}
	return found[0], true
}

func assertUnknownCensus(t *testing.T, precheck UpgradePrecheck, where string) {
	t.Helper()
	census := checkStatus(t, precheck, CheckWriterCensus)
	if census.Status != UpgradeUnknown || census.Code() != PrecheckErrorWriterUnknown || precheck.Status != UpgradeUnknown ||
		precheck.Error == nil || *precheck.Error != PrecheckErrorWriterUnknown {
		t.Fatalf("%s, the census is %q with code %q and the precheck %q with error %v; want both unknown with %s",
			where, census.Status, census.Code(), precheck.Status, precheck.Error, PrecheckErrorWriterUnknown)
	}
}

func assertCensusFinding(t *testing.T, precheck UpgradePrecheck, where, condition string, rows int64, projects []string) {
	t.Helper()
	finding, found := censusFindingOf(t, precheck, condition)
	if !found {
		t.Fatalf("%s, the census prints no finding of %q among %+v", where, condition, precheck.Findings)
	}
	if finding.Migration != 0 || finding.Rows != rows || finding.Issues == nil || len(finding.Issues) != 0 || !slices.Equal(finding.Projects, projects) {
		t.Fatalf("%s, the census finding of %q is %+v; want migration 0, %d rows, no issue and the projects %v", where, condition, finding, rows, projects)
	}
}

func assertNoCensusFinding(t *testing.T, precheck UpgradePrecheck, where string, conditions ...string) {
	t.Helper()
	for _, condition := range conditions {
		if finding, found := censusFindingOf(t, precheck, condition); found {
			t.Fatalf("%s, the census prints %+v", where, finding)
		}
	}
}

// An unknown census prints one finding for each project the store records whose daemon no lock
// shows running, naming them all, with what the operator does about them. A store that records no
// other project prints no such finding, and neither does the same store once their rows are gone.
func TestAnUnknownCensusNamesEachRecordedProjectNoLockShowsRunning(t *testing.T) {
	t.Parallel()
	st := censusStore(t)
	assertNoCensusFinding(t, precheckRead(t, st, precheckProject), "with no other project recorded", censusUnreadCondition)
	execAll(t, st,
		`insert into daemon_boot (project, started_at, stopped_at) values ('`+censusOther+`', now(), now())`,
		`insert into leader (project, epoch) values ('`+censusThird+`', 1)`)

	precheck := precheckRead(t, st, precheckProject)

	assertUnknownCensus(t, precheck, "with two other projects recorded and no lock")
	assertCensusFinding(t, precheck, "with two other projects recorded and no lock", censusUnreadCondition, 2, []string{censusOther, censusThird})
	assertNoCensusFinding(t, precheck, "with no lock held", censusUnnamedWriterCondition, censusUnnamedHoldCondition)

	execAll(t, st,
		`delete from daemon_boot where project = '`+censusOther+`'`,
		`delete from leader where project = '`+censusThird+`'`)
	assertNoCensusFinding(t, precheckRead(t, st, precheckProject), "once no table records another project", censusUnreadCondition)
}

// An unknown census counts each writer gate a session holds under a key no project the store
// records owns, one row for each gate, and names no project, since none owns it. A store whose
// gates are all its own prints no such finding.
func TestAnUnknownCensusCountsEachWriterGateNoRecordedProjectOwns(t *testing.T) {
	t.Parallel()
	st := censusStore(t)
	takeWriterGate(t, st, precheckProject)
	assertNoCensusFinding(t, precheckRead(t, st, precheckProject), "while only the expected project's own daemon writes", censusUnnamedWriterCondition)
	takeWriterGate(t, st, "GHOST")
	takeWriterGate(t, st, "SPECTRE")

	precheck := precheckRead(t, st, precheckProject)

	assertUnknownCensus(t, precheck, "while two sessions hold writer gates no recorded project owns")
	assertCensusFinding(t, precheck, "while two sessions hold writer gates no recorded project owns", censusUnnamedWriterCondition, 2, nil)
	assertNoCensusFinding(t, precheck, "with no other project recorded", censusUnreadCondition, censusUnnamedHoldCondition)
}

// An unknown census names each recorded project whose hold key a session that names no daemon
// holds. Such a project shows no daemon of its own running either, so it is named for that too.
// The same store before the session takes the key prints no finding of the unnamed hold.
func TestAnUnknownCensusNamesEachProjectWhoseHoldKeyAnUnnamedSessionHolds(t *testing.T) {
	t.Parallel()
	st := censusStore(t)
	execAll(t, st, `insert into daemon_boot (project, started_at) values ('`+censusOther+`', now())`)
	assertNoCensusFinding(t, precheckRead(t, st, precheckProject), "before any session holds the key of "+censusOther, censusUnnamedHoldCondition)
	takeHoldKeyUnnamed(t, st, censusOther)

	precheck := precheckRead(t, st, precheckProject)

	assertUnknownCensus(t, precheck, "while a session that names no daemon holds the key of "+censusOther)
	assertCensusFinding(t, precheck, "while a session that names no daemon holds the key of "+censusOther, censusUnnamedHoldCondition, 1, []string{censusOther})
	assertCensusFinding(t, precheck, "while no daemon of "+censusOther+" holds its key", censusUnreadCondition, 1, []string{censusOther})
	assertNoCensusFinding(t, precheck, "with no writer gate held", censusUnnamedWriterCondition)
}

// An unknown census names a project whose hold key a session that names no daemon holds, where
// the store names that project only in its issues: its rows in leader and daemon_boot were deleted
// while that session still held the key. Before the store names the project anywhere, the same
// hold is a foreign application's lock to the census, and the census reads clean.
func TestAnUnknownCensusNamesTheUnnamedHoldOfAProjectOnlyItsIssuesName(t *testing.T) {
	t.Parallel()
	st := censusStore(t)
	recordBoot(t, st, censusOther)
	execAll(t, st, `insert into leader (project, epoch) values ('`+censusOther+`', 1)`)
	takeHoldKeyUnnamed(t, st, censusOther)
	execAll(t, st, `delete from leader where project = '`+censusOther+`'`, `delete from daemon_boot where project = '`+censusOther+`'`)
	if census := checkStatus(t, precheckRead(t, st, precheckProject), CheckWriterCensus); census.Status != UpgradeClean {
		t.Fatalf("while the store names %s nowhere, the census is %q; want clean, as for a foreign application's lock", censusOther, census.Status)
	}
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('`+censusOther+`-1', '`+censusOther+`-1', '`+censusOther+`', 'an issue of another project', 'implementing', 1, 'todo', '`+censusOther+`-1', 1)`)

	precheck := precheckRead(t, st, precheckProject)

	where := "while a session that names no daemon holds the key of " + censusOther + ", which only the issues name"
	assertUnknownCensus(t, precheck, where)
	assertCensusFinding(t, precheck, where, censusUnnamedHoldCondition, 1, []string{censusOther})
	assertNoCensusFinding(t, precheck, "with no boot or leader row of "+censusOther+" and no writer gate held", censusUnreadCondition, censusUnnamedWriterCondition)
}
