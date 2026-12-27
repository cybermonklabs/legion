package store

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const suspensionIssue = "PROOF-1"

const suspensionOther = "PROOF-2"

func lossyStore(t *testing.T) *Store {
	t.Helper()
	st := notConverted(t, storeBefore(t, int(versionIdleReleaseRemoved)-1))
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

// A store whose rows the upgrade rewrites without losing stored work migrates: the rows are
// reported, each under its own class, and no class refuses. The version this build does not embed,
// which keeps the store from converting, leaves the precheck unknown with the schema code, as the
// boot is.
func TestAStoreWhoseRowsTheUpgradeRewritesWithoutLossUpgrades(t *testing.T) {
	t.Parallel()
	st := lossyStore(t)
	execAll(t, st,
		claimSeed("legion-proof-proof-2-implementer", suspensionOther, "suspended", ", suspended_by, step_suspended", ", 'daemon', true"),
		outboxSeed("supervise", suspensionOther, `{"op":"start","exitWake":true}`),
		`insert into pod_wake_backstops (project, issue, role, due_at) values ('proof', '`+suspensionOther+`', 'implementer', now())`)

	precheck := precheckRead(t, st, precheckProject)
	check := checkStatus(t, precheck, CheckSuspensionPreservation)
	if found := findingsBesideTheUnembeddedVersion(precheck); check.Status != UpgradeClean || len(found) != 0 {
		t.Fatalf("over a store the upgrade rewrites without loss the preservation check is %q with %+v; want %q and no finding",
			check.Status, found, UpgradeClean)
	}
	wantTheBootsAnswerOverTheUnembeddedVersion(t, precheck, "unknown", "schema")
	for _, class := range []struct {
		version int64
		name    string
	}{
		{versionClaimSuspensionRemoved, "claim.suspended.daemon"},
		{versionClaimSuspensionRemoved, "claim.suspended.step_suspended"},
		{versionClaimSuspensionRemoved, "wake.exit_start"},
		{versionIdleReleaseRemoved, "wake.backstop_armed"},
	} {
		notes := notesOfClass(precheck, class.version, class.name)
		if len(notes) != 2 || notes[0].Rows != 1 || !slices.Equal(notes[0].Issues, []string{suspensionOther}) {
			t.Fatalf("%s reports %+v; want one row of %s in the workflow", class.name, notes, suspensionOther)
		}
	}
	if _, err := st.migrate(t.Context(), migrationsThrough(t, int(versionUnownedReleaseRemoved))); err != nil {
		t.Fatalf("run the migrations of every reported class: %v", err)
	}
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

// A class is read only while its own migration is pending: with the version that holds it
// recorded, the same row is neither refused nor reported.
func TestOnlyThePendingVersionsAreRead(t *testing.T) {
	t.Parallel()
	st := lossyStore(t)
	execAll(t, st, claimSeed("legion-proof-proof-1-implementer", suspensionIssue, "suspended", ", suspended_by", ", 'operator'"))

	precheck := precheckRead(t, st, precheckProject)
	if check := checkStatus(t, precheck, CheckSuspensionPreservation); check.Status != UpgradeRefused {
		t.Fatalf("with a claim the operator stopped and %d pending the preservation check is %q; want %q",
			versionSuspensionRemoved, check.Status, UpgradeRefused)
	}
	for _, finding := range findingsBesideTheUnembeddedVersion(precheck) {
		if finding.Migration != versionSuspensionRemoved {
			t.Fatalf("the precheck refuses migration %d over %+v; want only %d", finding.Migration, finding, versionSuspensionRemoved)
		}
	}
	wantTheBootsAnswerOverTheUnembeddedVersion(t, precheck, "refused", "")

	execAll(t, st, fmt.Sprintf(`insert into schema_version (version) values (%d)`, versionSuspensionRemoved))

	skipped := precheckRead(t, st, precheckProject)
	check := checkStatus(t, skipped, CheckSuspensionPreservation)
	if found := findingsBesideTheUnembeddedVersion(skipped); check.Status != UpgradeClean || len(found) != 0 {
		t.Fatalf("with %d recorded the same claim leaves the preservation check %q with %+v; want %q and no finding",
			versionSuspensionRemoved, check.Status, found, UpgradeClean)
	}
	wantTheBootsAnswerOverTheUnembeddedVersion(t, skipped, "unknown", "schema")
	if notes := notesOfClass(skipped, versionSuspensionRemoved, "claim.suspended.operator"); len(notes) != 0 {
		t.Fatalf("with %d recorded its classes still report %+v; want none", versionSuspensionRemoved, notes)
	}
	recorded := rowsAsText(t, st, `select version::text from schema_version order by version`)
	for _, version := range skipped.SuspensionVersions {
		applied := slices.Contains(recorded, strconv.FormatInt(version.Migration, 10))
		if version.Applied != applied {
			t.Fatalf("version %d reads applied %t; schema_version records it %t", version.Migration, version.Applied, applied)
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

// The recheck inside a version's own migration transaction reads that version's refusing classes,
// and reads nothing for a version no check guards.
func TestARecheckInTheMigrationTransactionReadsTheVersionItIsAbout(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := lossyStore(t)

	clean, err := recheckOf(t, st, ctx, versionSuspensionRemoved)
	if err != nil || clean.Stops() {
		t.Fatalf("the recheck of a store with no claim the operator stopped is %q (%v); want it clean", clean.Status, err)
	}
	another, err := recheckOf(t, st, ctx, int64(claimStartObligationVersion))
	if err != nil || another.Stops() || len(another.Checks) != 0 {
		t.Fatalf("the recheck of a version no check guards is %q with %d checks (%v); want clean with none",
			another.Status, len(another.Checks), err)
	}

	execAll(t, st, claimSeed("legion-proof-proof-1-implementer", suspensionIssue, "suspended", ", suspended_by", ", 'operator'"))

	refused, err := recheckOf(t, st, ctx, versionSuspensionRemoved)
	if err != nil || refused.Status != UpgradeRefused || len(findingsOf(refused, versionSuspensionRemoved)) == 0 {
		t.Fatalf("the recheck over a claim the operator stopped is %q with %+v (%v); want %q with its findings",
			refused.Status, refused.Findings, err, UpgradeRefused)
	}
	if len(refused.Reported) != 0 {
		t.Fatalf("the recheck reports %+v; want it to read the refusing classes alone", refused.Reported)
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
	if _, err := tx.Exec(ctx, claimSeed("legion-proof-proof-1-implementer", suspensionIssue, "suspended", ", suspended_by", ", 'operator'")); err != nil {
		t.Fatalf("write the suspended claim: %v", err)
	}

	answered := make(chan UpgradePrecheck, 1)
	failed := make(chan error, 1)
	go func() {
		precheck, err := recheckOf(t, st, context.WithoutCancel(ctx), versionSuspensionRemoved)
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

type boundedRecheck struct {
	precheck UpgradePrecheck
	after    string
	took     time.Duration
}

// The recheck waits for a writer of what it reads no longer than its bound, and then answers
// unknown with the timeout code, so a boot behind a writer that does not end stops with a reason
// rather than at the migration's own bound. It hands the migration's own SQL back the lock bound
// the transaction had. The control is the same recheck with no writer, which answers clean.
func TestARecheckWaitsForAWriterNoLongerThanItsBound(t *testing.T) {
	t.Parallel()
	const own = "7s"
	for _, row := range []struct {
		name   string
		writer bool
	}{
		{name: "a writer holds claims", writer: true},
		{name: "no writer"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			st := lossyStore(t)
			if row.writer {
				tx, err := sessionOn(t, st.Pool().Config().ConnConfig, "a writer that does not end").Begin(ctx)
				if err != nil {
					t.Fatalf("begin the writer's transaction: %v", err)
				}
				for _, statement := range []string{`set local idle_in_transaction_session_timeout = 0`,
					claimSeed("legion-proof-proof-1-implementer", suspensionIssue, "suspended", ", suspended_by", ", 'operator'")} {
					if _, err := tx.Exec(ctx, statement); err != nil {
						t.Fatalf("hold the suspended claim uncommitted: %v", err)
					}
				}
			}
			answered := make(chan boundedRecheck, 1)
			go func() {
				var got boundedRecheck
				session, err := st.PG().Session(ctx)
				if err != nil {
					answered <- got
					return
				}
				defer session.Release(context.WithoutCancel(ctx))
				_ = session.Migrate(ctx, func(ctx context.Context, tx *pg.MigrationTx) error {
					if !row.writer {
						if _, err := tx.Exec(ctx, "set local lock_timeout = '"+own+"'"); err != nil {
							return err
						}
					}
					began := time.Now()
					got.precheck = RecheckUpgradeVersion(ctx, tx, precheckProject, versionSuspensionRemoved)
					got.took = time.Since(began)
					if !row.writer {
						return tx.QueryRow(ctx, "select current_setting('lock_timeout')").Scan(&got.after)
					}
					return nil
				})
				answered <- got
			}()

			got := testwait.ReceiveWithin(t, recheckLockTimeout+30*time.Second, "the recheck to answer",
				"the recheck waited past its bound for the writer", answered)
			if !row.writer {
				if got.precheck.Stops() || got.after != own {
					t.Fatalf("the recheck with no writer is %q and leaves the lock bound %q; want it clean and the bound %q back",
						got.precheck.Status, got.after, own)
				}
				return
			}
			if got.precheck.Status != UpgradeUnknown || got.precheck.Error == nil || *got.precheck.Error != PrecheckErrorTimeout {
				t.Fatalf("the recheck behind a writer that does not end is %q with error %v; want %q with %q",
					got.precheck.Status, got.precheck.Error, UpgradeUnknown, PrecheckErrorTimeout)
			}
			if got.took < recheckLockTimeout {
				t.Fatalf("the recheck gave up on the writer after %s, before its bound of %s", got.took, recheckLockTimeout)
			}
		})
	}
}
