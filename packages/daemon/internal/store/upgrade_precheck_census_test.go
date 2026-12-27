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
		if finding.Rows != int64(len(finding.Projects)) || len(finding.Issues) != 0 {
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
		UpgradeUnknown, PrecheckErrorWriterUnknown, nil)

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
		UpgradeUnknown, PrecheckErrorWriterUnknown, nil)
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
		UpgradeUnknown, PrecheckErrorWriterUnknown, nil)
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
		UpgradeUnknown, PrecheckErrorWriterUnknown, nil)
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
