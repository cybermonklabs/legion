package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const operatorPauseAfterTheUpgrade = `insert into project_pauses (project, began_at, by_kind, by_session, reason, holds_controller)
	values ('INVPAUSE', now(), 'operator', '', 'the operator paused it after the upgrade', true)`

// The downgrade to 6ca8f1c4 refuses while a pause the upgraded store opened holds the controller,
// and changes no row, no epoch and no version: a logical dump of the store reads the same. Its
// control is the same store with that pause ended, which downgrades.
func TestTheDowngradeTo6ca8f1c4RefusesAnOpenPauseThatHoldsTheControllerAndWritesNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		end    bool
		status string
	}{
		{name: "the pause is open", status: UpgradeRefused},
		{name: "the pause has ended", end: true, status: Downgraded},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const project = "INVPAUSE"
			st, dsn := convertedOldStore(t, project)
			execAll(t, st, operatorPauseAfterTheUpgrade)
			if row.end {
				execAll(t, st, `update project_pauses set ended_at = now(), ended_by_kind = 'operator', ended_by_session = ''`)
			}
			data, schema := logicalDump(t, dsn, "--data-only"), logicalDump(t, dsn, "--schema-only")
			epochs, versions := rowsAsText(t, st, "select project || ' ' || epoch from leader order by project"), schemaVersionRows(t, st)

			result := downgradeOf(t, st, project)

			if result.Status != row.status {
				t.Fatalf("the downgrade = %+v, want status %s", result, row.status)
			}
			if row.end {
				return
			}
			if conditions := findingConditions(result); len(conditions) != 1 || !strings.Contains(conditions[0], "pause holds the controller") {
				t.Errorf("the refusal names %q, want only the open pause that holds the controller", conditions)
			}
			if logicalDump(t, dsn, "--data-only") != data || logicalDump(t, dsn, "--schema-only") != schema {
				t.Error("a logical dump of the store changed across the refused downgrade, want it the same")
			}
			if got := rowsAsText(t, st, "select project || ' ' || epoch from leader order by project"); !slices.Equal(got, epochs) {
				t.Errorf("the epochs read %v after the refusal, want %v", got, epochs)
			}
			if got := schemaVersionRows(t, st); !slices.Equal(got, versions) {
				t.Errorf("schema_version records %d versions after the refusal, want the %d it held", len(got), len(versions))
			}
		})
	}
}

// The check before the compatibility image refuses a store that records a version the image does
// not embed, naming it, and writes nothing; its control, the same converted store with no such
// version, is clean.
func TestTheDowngradeToCompatRefusesAVersionTheImageDoesNotEmbedAndWritesNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		extra  bool
		status string
	}{
		{name: "a version the image lacks", extra: true, status: UpgradeRefused},
		{name: "every version the image embeds", status: UpgradeClean},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const project = "INVCOMPAT"
			st, dsn := convertedOldStore(t, project)
			if row.extra {
				execAll(t, st, "insert into schema_version (version) values ("+strconv.Itoa(unembeddedVersion)+")")
			}
			data, schema := logicalDump(t, dsn, "--data-only"), logicalDump(t, dsn, "--schema-only")
			var result StoreDowngrade
			if err := pg.TransactRaw(testwait.Context(t), st.Pool(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
				func(ctx context.Context, tx pgx.Tx) error {
					result = CheckDowngradeToCompat(ctx, tx, project)
					return nil
				}); err != nil {
				t.Fatalf("the read-only transaction: %v", err)
			}

			if result.Status != row.status {
				t.Fatalf("the check before the compatibility image = %+v, want %s", result, row.status)
			}
			if row.extra && !slices.Equal(result.Lacking, []int64{unembeddedVersion}) {
				t.Errorf("the check names %v as lacking, want only %d", result.Lacking, unembeddedVersion)
			}
			if !row.extra && len(result.Findings) != 0 {
				t.Errorf("the clean check names %v", findingConditions(result))
			}
			if logicalDump(t, dsn, "--data-only") != data || logicalDump(t, dsn, "--schema-only") != schema {
				t.Error("a logical dump changed across the check, want it the same")
			}
		})
	}
}

// A store that records a version this build does not embed is unknown to the downgrade, which
// writes nothing; a recorded version it cannot reverse is never passed over.
func TestTheDowngradeTo6ca8f1c4IsUnknownWhereAVersionHasNoWayBack(t *testing.T) {
	t.Parallel()
	const project = "INVUNKNOWN"
	st, dsn := convertedOldStore(t, project)
	execAll(t, st, "insert into schema_version (version) values ("+strconv.Itoa(unembeddedVersion)+")")
	data := logicalDump(t, dsn, "--data-only")

	result := downgradeOf(t, st, project)

	if result.Status != UpgradeUnknown || len(result.Findings) != 1 || result.Findings[0].Migration != unembeddedVersion {
		t.Fatalf("the downgrade = %+v, want unknown naming only %d", result, unembeddedVersion)
	}
	if logicalDump(t, dsn, "--data-only") != data {
		t.Error("a logical dump changed across the unknown downgrade, want it the same")
	}
}

const verifyingPlan = `insert into issues (key, tree, project, title, phase, issue_state, generation, status, rank, last_dispatch_seq)
	values ('LEGION-209', 'LEGION-209', 'legion', 'a verifying issue', 'verifying', 'verifying', 1, 'in_progress', 'B', 1)`

const carriedPlan = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
	values ('LEGION-210', 'LEGION-210', 'legion', 'a carried change', 'implementing', 1, 'in_progress', 'C', 1)`

// Each condition of 6ca8f1c4 that the store holds refuses the downgrade before any write, named:
// the logical dump reads the same. The control row seeds nothing: its converted store holds the
// import the conversion staged for its active issue and sent nowhere, which refuses nothing and
// stays standing, and it downgrades.
func TestEachConditionThe6ca8f1c4DaemonCannotKeepRefusesTheDowngrade(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project, condition string
		seed                     []string
		hold, writer             string
	}{
		{name: "nothing it cannot keep", project: "INVREFNONE"},
		{name: "a start that needs a newer plugin", project: "INVREFFLOOR", condition: "plugin contract above 411",
			seed: []string{`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ('supervise', 'LEGION-208',
				'{"op":"start","tree":"LEGION-208","role":"tester","generation":1,"minPluginContract":412}', 0, now(), '')`}},
		{name: "a claim's start work that needs a newer plugin", project: "INVREFSTARTFLOOR", condition: "plugin contract above 411",
			seed: []string{`update claims set start_obligation = start_obligation || '{"minPluginContract": 412}'
				where token = 'legion-legion-legion-208-tester'`}},
		{name: "verifying over a task that is no longer the sink", project: "INVREFSINK", condition: "no longer its plan's sink",
			seed: []string{verifyingPlan,
				`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
					values ('LEGION-209', 1, 1, 'owner', 'artifact-209', 'architect', now())`,
				`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, pass, verifying_over) values
					('LEGION-209', 1, 'a', 1, 'Build it.', '{}', 'done', 1, true),
					('LEGION-209', 1, 'b', 1, 'Add to it.', '{a}', 'done', 1, false)`}},
		{name: "a carried change before its gate", project: "INVREFCARRY", condition: "carried change has not opened its gate",
			seed: []string{carriedPlan,
				`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at, carried_task_attestations)
					values ('LEGION-210', 1, 1, 'owner', 'artifact-210', 'architect', now(), true)`,
				`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, pass) values
					('LEGION-210', 1, 'a', 1, 'Build it.', '{}', 'passed', 1),
					('LEGION-210', 1, 'b', 1, 'Test it.', '{a}', 'waiting', 1)`}},
		{name: "task custody the engine took", project: "INVREFTASK", condition: "task engine wrote task work",
			seed: []string{`insert into task_issue_custody (issue) values ('LEGION-208')`}},
		{name: "an import sent to Dispatch", project: "INVREFIMPORT", condition: "task engine wrote task work",
			seed: []string{`update task_workflow_imports set payload = jsonb_build_object('import_id', import_id) where issue = 'LEGION-208'`}},
		{name: "an effect not reconciled", project: "INVREFEFFECT", condition: "not reconciled",
			seed: []string{`insert into effect_reconciliations (conversion_id, operation, project, issue, reason)
				select conversion_id, 'notice', 'LEGION', 'LEGION-208', 'a notice may have been sent' from upgrade_cutover`}},
		{name: "a lossy version applied with no capture", project: "INVREFCAPTURE", condition: inverseUncapturedCondition,
			seed: []string{`update upgrade_cutover set capture = capture || '{"20261225235259": "unavailable_history"}'`}},
		{name: "the project's own daemon", project: "INVREFOWN", condition: retireHoldCondition, hold: "INVREFOWN"},
		{name: "the project's own writer gate", project: "INVREFWRITER", condition: retireWriterCondition, writer: "INVREFWRITER"},
		{name: "another project's daemon", project: "INVREFOTHER", condition: censusHoldCondition, hold: "INVREFELSE"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st, dsn := convertedOldStore(t, row.project, killedProjectIssue, killedProjectClaim)
			execAll(t, st, row.seed...)
			if row.hold != "" {
				takeHeld(t, st, row.hold, holderOptions())
			}
			if row.writer != "" {
				takeWriterGate(t, st, row.writer)
			}
			data := logicalDump(t, dsn, "--data-only")

			result := downgradeOf(t, st, row.project)

			if row.condition == "" {
				if result.Status != Downgraded {
					t.Fatalf("the downgrade with nothing seeded = %+v, want %s", result, Downgraded)
				}
				if got := oneRow(t, st, `select count(*)::text from task_workflow_imports
					where issue = 'LEGION-208' and payload is null and receipt is null and imported_at is null`); got != "1" {
					t.Errorf("the store holds %s staged imports of LEGION-208 after the downgrade, want the one the conversion staged", got)
				}
				return
			}
			if result.Status != UpgradeRefused || !slices.ContainsFunc(findingConditions(result), func(condition string) bool {
				return strings.Contains(condition, row.condition)
			}) {
				t.Fatalf("the downgrade = %+v, want refused naming %q", result, row.condition)
			}
			if logicalDump(t, dsn, "--data-only") != data {
				t.Error("a logical dump changed across the refused downgrade, want it the same")
			}
		})
	}
}

const pendingSlotReservation = `insert into admission_slot_reservations (issue, tree, generation, dispatch_revision, slot_index, reserved_at)
	values ('LEGION-208', 'LEGION-208', 1, 1, 0, now())`

// A pending admission slot reservation, which the way back of 20261226171259 refuses, refuses the
// downgrade in its read-only check, naming the version and the reservation's issue, beside every
// other condition the store holds, and writes nothing: the dumps, the epochs and the version rows
// read the same. Its control is the same store with the reservation cleared, which downgrades and
// reads otherwise.
func TestAPendingAdmissionSlotReservationRefusesTheDowngradeBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	const condition = "admission slot reservations are still pending, which the way back of 20261226171259 refuses"
	for _, row := range []struct {
		name, project  string
		pause, cleared bool
	}{
		{name: "a pending admission slot reservation", project: "INVRESERVED"},
		{name: "a pending reservation beside an open pause", project: "INVRESERVEDPAUSE", pause: true},
		{name: "control: the reservation cleared", project: "INVRESERVEDCLEARED", cleared: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st, dsn := convertedOldStore(t, row.project, killedProjectIssue, killedProjectClaim)
			execAll(t, st, pendingSlotReservation)
			if row.pause {
				execAll(t, st, operatorPauseAfterTheUpgrade)
			}
			if row.cleared {
				execAll(t, st, `delete from admission_slot_reservations`)
			}
			before := storeAsItStands(t, st, dsn)

			result := downgradeOf(t, st, row.project)

			if row.cleared {
				if result.Status != Downgraded {
					t.Fatalf("the downgrade with the reservation cleared = %+v, want %s", result, Downgraded)
				}
				if storeAsItStands(t, st, dsn) == before {
					t.Error("the store reads the same after the downgrade that ran, so the comparison below could not fail")
				}
				return
			}
			if result.Status != UpgradeRefused || result.Error != nil {
				t.Fatalf("the downgrade = %+v, want refused", result)
			}
			at := slices.IndexFunc(result.Findings, func(finding UpgradeFinding) bool { return finding.Condition == condition })
			if at < 0 || result.Findings[at].Migration != 20261226171259 || result.Findings[at].Rows != 1 ||
				!slices.Equal(result.Findings[at].Issues, []string{"LEGION-208"}) {
				t.Errorf("the refused downgrade names %+v, want the reservation of LEGION-208 under 20261226171259", result.Findings)
			}
			if row.pause && !slices.ContainsFunc(findingConditions(result), func(named string) bool { return strings.Contains(named, "pause holds the controller") }) {
				t.Errorf("the refused downgrade names %q, want the open pause beside the reservation", findingConditions(result))
			}
			if after := storeAsItStands(t, st, dsn); after != before {
				t.Error("the dumps, the epochs or the version rows changed across the refused downgrade, want each the same")
			}
		})
	}
}

type unchangedStore struct{ data, schema, epochs, versions string }

func storeAsItStands(t *testing.T, st *Store, dsn string) unchangedStore {
	t.Helper()
	return unchangedStore{
		data: logicalDump(t, dsn, "--data-only"), schema: logicalDump(t, dsn, "--schema-only"),
		epochs:   strings.Join(rowsAsText(t, st, "select project || ' ' || epoch from leader order by project"), ","),
		versions: strings.Join(schemaVersionRows(t, st), ","),
	}
}

func refusedNaming(t *testing.T, result StoreDowngrade, condition string) {
	t.Helper()
	if result.Status != UpgradeRefused || !slices.ContainsFunc(findingConditions(result), func(named string) bool {
		return strings.Contains(named, condition)
	}) {
		t.Fatalf("the downgrade = %+v, want refused naming %q", result, condition)
	}
}

const heldClaimsStart = `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
	(2001, 'supervise', 'LEGION-208', '{"op":"start","tree":"LEGION-208","role":"tester","generation":1}', 0, now(), '')`

// A standing hold that names the start it owes refuses the downgrade before any write, naming the
// hold: the dumps, the epochs and the version rows read the same. Once an operator's resume
// consumes the hold through ConsumeClaimHold, the same store downgrades and leaves the claim's
// start queued for 6ca8f1c4 to run.
func TestAStandingHoldThatOwesAStartRefusesTheDowngradeUntilAResumeConsumesIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		consume bool
	}{
		{name: "the hold stands"},
		{name: "a resume consumed the hold", consume: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const project = "INVOWED"
			st, dsn := convertedOldStore(t, project, killedProjectIssue, killedProjectClaim, heldClaimsStart)
			if got := oneRow(t, st, `select owed_start_row::text from claim_holds where token = 'legion-legion-legion-208-tester'`); got != "2001" {
				t.Fatalf("the conversion's hold owes start %s, want 2001", got)
			}
			if row.consume {
				if taken, err := ConsumeClaimHold(t.Context(), st.Pool(), ConsumeClaimHoldRequest{Token: "legion-legion-legion-208-tester",
					By: HoldByOperator, Session: "ses_operator", ConsumptionID: "resume-1", OutOfWorkflow: record.OutOfWorkflow}); err != nil || !taken.Consumed {
					t.Fatalf("the operator's resume of the held claim = %+v, %v, want the hold consumed", taken, err)
				}
			}
			before := storeAsItStands(t, st, dsn)

			result := downgradeOf(t, st, project)

			if row.consume {
				if result.Status != Downgraded {
					t.Fatalf("the downgrade after the resume = %+v, want %s", result, Downgraded)
				}
				if got := oneRow(t, st, `select c.state || ' ' || (select count(*) from outbox o where o.id = 2001)::text
					from claims c where c.token = 'legion-legion-legion-208-tester'`); got != "queued 1" {
					t.Errorf("the resumed claim reads %q, want queued with its start 2001 still queued", got)
				}
				return
			}
			refusedNaming(t, result, "a standing claim hold names a start it owes")
			if after := storeAsItStands(t, st, dsn); after != before {
				t.Error("the dumps, the epochs or the version rows changed across the refused downgrade, want each the same")
			}
		})
	}
}

const otherProjectIssue = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
	values ('OTHER-5', 'OTHER-5', 'other', 'another project''s issue', 'implementing', 1, 'in_progress', 'Z', 1)`

const fencedStartOf = `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
	(3001, '%s', '%s', '{"op":"start","tree":"%s","role":"tester","generation":1%s}', 0, now(), '')`

func fencedRow(kind, issue, fence string) string {
	return fmt.Sprintf(fencedStartOf, kind, issue, issue, fence)
}

// The downgrade's guard reads the roundFence key alone, so these rows carry it with a placeholder
// value. A fenced start still owed anywhere in the database refuses the downgrade to 6ca8f1c4,
// which takes the whole database back, naming the class, with the dumps, the epochs and the
// version rows the same; a fenced start of the project refuses the check before the compatibility
// image, whose decoder knows no roundFence either. Once the start ran and its lease finished it,
// as record's finishLease deletes a delivered row, both proceed. A start without roundFence and a
// row of another kind refuse nothing.
func TestAFencedStartStillOwedRefusesTheDowngrade(t *testing.T) {
	t.Parallel()
	const fence = `,"roundFence":{"round":3}`
	for _, row := range []struct {
		name                  string
		seed                  []string
		refused, compatRefuse bool
	}{
		{name: "a fenced start of the project", seed: []string{fencedRow("supervise", "LEGION-208", fence)}, refused: true, compatRefuse: true},
		{name: "a fenced start of another resident project", seed: []string{otherProjectIssue, fencedRow("supervise", "OTHER-5", fence)},
			refused: true},
		{name: "the fenced start ran and its lease finished it", seed: []string{fencedRow("supervise", "LEGION-208", fence),
			`update outbox set lease_token = 'lease-3001', lease_until = now() + interval '1 minute' where id = 3001`,
			`delete from outbox where id = 3001 and lease_token = 'lease-3001'`}},
		{name: "a start without roundFence", seed: []string{fencedRow("supervise", "LEGION-208", "")}},
		{name: "a row of another kind", seed: []string{fencedRow("notice", "LEGION-208", fence)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const project = "LEGION"
			st, dsn := convertedOldStore(t, project, killedProjectIssue)
			execAll(t, st, row.seed...)
			before := storeAsItStands(t, st, dsn)
			var compat StoreDowngrade
			if err := pg.TransactRaw(testwait.Context(t), st.Pool(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
				func(ctx context.Context, tx pgx.Tx) error {
					compat = CheckDowngradeToCompat(ctx, tx, project)
					return nil
				}); err != nil {
				t.Fatalf("the read-only transaction: %v", err)
			}

			result := downgradeOf(t, st, project)

			if row.compatRefuse {
				refusedNaming(t, compat, fencedStartClass)
			} else if compat.Status != UpgradeClean {
				t.Errorf("with %s the compat check = %+v, want clean", row.name, compat)
			}
			if !row.refused {
				if result.Status != Downgraded {
					t.Fatalf("with %s the downgrade = %+v, want %s", row.name, result, Downgraded)
				}
				return
			}
			refusedNaming(t, result, fencedStartClass)
			if after := storeAsItStands(t, st, dsn); after != before {
				t.Error("the dumps, the epochs or the version rows changed across the refused downgrade, want each the same")
			}
		})
	}
}

const (
	checkStartCapture       = "testdata/check-start-capture.json"
	checkStartCaptureSHA256 = "28b31602ca2f7081fbb2f1a5bd701ceaac686a59e7b0fc0f699c6f1777e6cd92"
)

type capturedCheckStarts struct {
	Armed, Marked json.RawMessage
	Issue         string
}

func readCheckStartCapture(t *testing.T) capturedCheckStarts {
	t.Helper()
	raw, err := os.ReadFile(checkStartCapture)
	if err != nil {
		t.Fatalf("read %s: %v", checkStartCapture, err)
	}
	if sum := sha256.Sum256(raw); hex.EncodeToString(sum[:]) != checkStartCaptureSHA256 {
		t.Fatalf("%s hashes to %x, want %s, the bytes this test pins", checkStartCapture, sum, checkStartCaptureSHA256)
	}
	var capture capturedCheckStarts
	if err := json.Unmarshal(raw, &capture); err != nil || len(capture.Armed) == 0 || len(capture.Marked) == 0 || capture.Issue == "" {
		t.Fatalf("%s holds no armed and marked start of an issue (%v)", checkStartCapture, err)
	}
	return capture
}

// The two fenced starts of a check start in testdata/check-start-capture.json, armed before its
// mark and marked after it, each refuse the downgrade to 6ca8f1c4 while queued, for the project
// they belong to and for another project of the same database, naming the class, with the dumps,
// the epochs and the version rows the same. Once the ordinary finish retires the row, as record's
// finishLease deletes it, the downgrade proceeds.
func TestTheCapturedFencedStartsRefuseTheDowngradeUntilTheirFinish(t *testing.T) {
	t.Parallel()
	capture := readCheckStartCapture(t)
	project := strings.SplitN(capture.Issue, "-", 2)[0]
	issue := `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('` + capture.Issue + `', '` + capture.Issue + `', '` + strings.ToLower(project) + `', 'a protected merge', 'implementing', 8, 'in_progress', 'A', 1)`
	for _, payload := range []struct {
		name string
		body json.RawMessage
	}{{"armed", capture.Armed}, {"marked", capture.Marked}} {
		for _, row := range []struct {
			name, project string
			finished      bool
		}{
			{name: "its own project", project: project},
			{name: "another project", project: "LEGION"},
			{name: "after its finish", project: project, finished: true},
		} {
			t.Run(payload.name+" "+row.name, func(t *testing.T) {
				t.Parallel()
				st, dsn := convertedOldStore(t, row.project, issue)
				execAll(t, st, `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error)
					values (4001, 'supervise', '`+capture.Issue+`', '`+strings.ReplaceAll(string(payload.body), "'", "''")+`', 0, now(), '')`)
				if row.finished {
					execAll(t, st, `update outbox set lease_token = 'lease-4001', lease_until = now() + interval '1 minute' where id = 4001`,
						`delete from outbox where id = 4001 and lease_token = 'lease-4001'`)
				}
				before := storeAsItStands(t, st, dsn)

				result := downgradeOf(t, st, row.project)

				if row.finished {
					if result.Status != Downgraded {
						t.Fatalf("the downgrade after the finish = %+v, want %s", result, Downgraded)
					}
					return
				}
				refusedNaming(t, result, fencedStartClass)
				if after := storeAsItStands(t, st, dsn); after != before {
					t.Error("the dumps, the epochs or the version rows changed across the refused downgrade, want each the same")
				}
			})
		}
	}
}

// A condition the 6ca8f1c4 daemon cannot keep, written after the downgrade's read-only check and
// before its locks, refuses the downgrade under its locks, which writes nothing: the dumps, the
// epochs and the version rows read as they read once that condition was written. Its control is
// the same downgrade with nothing written there, which downgrades.
func TestAConditionWrittenBeforeTheLocksRefusesTheDowngradeUnderThem(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project string
		write         bool
	}{
		{name: "an open pause written before the locks", project: "INVRECHECK", write: true},
		{name: "control: nothing written", project: "INVRECHECKNONE"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st, dsn := convertedOldStore(t, row.project, killedProjectIssue, killedProjectClaim)
			var once sync.Once
			var written unchangedStore
			fired := false
			onConversionStage(t, row.project, func(_ context.Context, _ *upgradeConversion, stage string) {
				if stage != "inverse:attempt" || !row.write {
					return
				}
				once.Do(func() {
					fired = true
					execAll(t, st, operatorPauseAfterTheUpgrade)
					written = storeAsItStands(t, st, dsn)
				})
			})

			result := downgradeOf(t, st, row.project)

			if !row.write {
				if result.Status != Downgraded {
					t.Fatalf("the downgrade with nothing written before its locks = %+v, want %s", result, Downgraded)
				}
				return
			}
			if !fired {
				t.Fatal("the downgrade never reached its locked transaction, so nothing was written before its locks")
			}
			refusedNaming(t, result, "pause holds the controller")
			if after := storeAsItStands(t, st, dsn); after != written {
				t.Error("the dumps, the epochs or the version rows changed across the downgrade refused under its locks, want each the same")
			}
		})
	}
}

const (
	heldTaskIssue  = "LEGION-630"
	heldClaimToken = "legion-legion-legion-631-tester"
)

var standingHoldSeed = []string{
	`insert into issues (key, tree, project, title, phase, held_from, generation, status, rank, last_dispatch_seq) values
		('LEGION-630', 'LEGION-630', 'legion', 'a held task', 'held', 'implementing', 1, 'in_progress', 'A', 1),
		('LEGION-631', 'LEGION-631', 'legion', 'a held claim', 'implementing', null, 1, 'in_progress', 'B', 1)`,
	`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-630', 1, 1, 'owner', 'artifact-630', 'architect', now())`,
	`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, hold_reason, running_kind, position, pass)
		values ('LEGION-630', 1, 'a', 1, 'Build it.', '{}', 'held', '', 'step', 1, 1)`,
	`insert into plan_steps (issue, generation, task, position, role, type) values ('LEGION-630', 1, 'a', 1, 'implementer', 'implementation')`,
	`insert into issue_holds (issue, held_at) values ('LEGION-630', '2026-12-21T09:00:00Z')`,
	`insert into claims (token, project, tree, issue, role, generation, tree_epoch, session, session_file, state, launch_failures,
		prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry, suspended_by, stopped_at)
		values ('` + heldClaimToken + `', 'legion', 'LEGION-631', 'LEGION-631', 'tester', 1, 7, 'ses-h', '', 'suspended',
			0, 0, 0, 0, 1, 3, 'operator', '2026-12-20T10:00:00Z')`,
}

// A hold standing at the downgrade that the downgrade cannot put back refuses it before any write,
// naming the hold's issue: a person hold on a task a later plan version gave again, and a claim
// hold whose claim moved to a new generation. The dumps, the epochs and the version rows read the
// same. The control is the same store with both holds as the conversion wrote them, which
// downgrades with the task held and the claim suspended by the operator again.
func TestAStandingHoldTheDowngradeCannotPutBackRefusesIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project, issue string
		edit                 []string
	}{
		{name: "a person hold on a task a later plan version gave again", project: "INVHOLDPLAN", issue: heldTaskIssue, edit: []string{
			`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
				values ('LEGION-630', 1, 2, 'owner', 'artifact-630-2', 'architect', now())`,
			`update plan_tasks set plan_version = 2 where issue = 'LEGION-630' and task = 'a'`}},
		{name: "a claim hold whose claim moved to a new generation", project: "INVHOLDCLAIM", issue: "LEGION-631", edit: []string{
			`update claims set generation = 2 where token = '` + heldClaimToken + `'`}},
		{name: "control: both holds as the conversion wrote them", project: "INVHOLDNONE"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st, dsn := convertedOldStore(t, row.project, standingHoldSeed...)
			if got := oneRow(t, st, `select (select count(*) from person_holds where consumed_at is null and issue = 'LEGION-630' and task = 'a')::text
				|| ' ' || (select count(*) from claim_holds where consumed_at is null and token = $1)::text`, heldClaimToken); got != "1 1" {
				t.Fatalf("the conversion's standing person and claim holds read %q, want one of each", got)
			}
			execAll(t, st, row.edit...)
			before := storeAsItStands(t, st, dsn)

			result := downgradeOf(t, st, row.project)

			if row.edit == nil {
				if result.Status != Downgraded {
					t.Fatalf("the downgrade with both holds as the conversion wrote them = %+v, want %s", result, Downgraded)
				}
				if got := oneRow(t, st, `select (select state from plan_tasks where issue = 'LEGION-630' and task = 'a') || ' ' ||
					(select state || ' ' || suspended_by from claims where token = $1)`, heldClaimToken); got != "held suspended operator" {
					t.Errorf("after the downgrade the held task and the held claim read %q, want the task held and the claim suspended by the operator", got)
				}
				return
			}
			refusedNaming(t, result, "cannot put back")
			if !slices.ContainsFunc(result.Findings, func(finding UpgradeFinding) bool { return slices.Contains(finding.Issues, row.issue) }) {
				t.Errorf("the refusal %+v names no finding of %s", result.Findings, row.issue)
			}
			if after := storeAsItStands(t, st, dsn); after != before {
				t.Error("the dumps, the epochs or the version rows changed across the refused downgrade, want each the same")
			}
		})
	}
}

// A standing hold the downgrade chose to put back, whose claim or task a way back left where the
// restores do not put the hold back, refuses the downgrade inside its transaction after the ways
// back, naming the hold's issue, and writes nothing: the dumps, the epochs and the version rows read
// the same. A project release marks the claim an operator suspended stopped after the conversion,
// so the way back of 20261225235301 suspends it by project_release, which the 6ca8f1c4 boot starts
// again; a trigger makes the held task of LEGION-704 refuse to be held again, as a way back that
// moved the task would. The control is the same store with neither, which downgrades with the
// claim suspended by the operator and the task held.
func TestAHoldTheRestoresDidNotPutBackRefusesTheDowngradeAndWritesNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project, issue string
		edit                 []string
	}{
		{name: "the held claim marked stopped by a project release", project: "INVHOLDMOVED", issue: "LEGION-701", edit: []string{
			`update claims set release_stopped = true where token = '` + heldByOperator + `'`}},
		{name: "the held task a trigger keeps from being held again", project: "INVHOLDTASK", issue: "LEGION-704", edit: []string{
			`create function inverse_test_keeps_the_task() returns trigger language plpgsql as $$ begin return null; end $$`,
			`create trigger inverse_test_keeps_the_task before update on plan_tasks for each row
				when (new.issue = 'LEGION-704' and new.task = 'a' and new.state = 'held') execute function inverse_test_keeps_the_task()`}},
		{name: "control: the held claim and task as the conversion left them", project: "INVHOLDKEPT"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st, dsn := convertedOldStore(t, row.project, holdScopeSeed...)
			execAll(t, st, row.edit...)
			var mu sync.Mutex
			var reached []string
			onConversionStage(t, row.project, func(_ context.Context, _ *upgradeConversion, stage string) {
				mu.Lock()
				reached = append(reached, stage)
				mu.Unlock()
			})
			before := storeAsItStands(t, st, dsn)

			result := downgradeOf(t, st, row.project)

			mu.Lock()
			stages := slices.Clone(reached)
			mu.Unlock()
			if row.edit == nil {
				if result.Status != Downgraded {
					t.Fatalf("the downgrade with the held claim and task as the conversion left them = %+v, want %s", result, Downgraded)
				}
				if got := oneRow(t, st, `select (select state || ' ' || suspended_by from claims where token = $1) || ' ' ||
					(select state from plan_tasks where issue = 'LEGION-704' and task = 'a')`, heldByOperator); got != "suspended operator held" {
					t.Errorf("after the downgrade the held claim and task read %q, want the claim suspended by the operator and the task held", got)
				}
				if !slices.Contains(stages, "inverse:fenced") {
					t.Errorf("the downgrade reached %v, want its epoch fence among them, so the check below that a refusal fences nothing could fail", stages)
				}
				if storeAsItStands(t, st, dsn) == before {
					t.Error("the store reads the same after the downgrade that ran, so the comparison below could not fail")
				}
				return
			}
			if result.Status != UpgradeRefused || result.Error != nil || len(result.Findings) != 1 ||
				result.Findings[0].Rows != 1 || !slices.Equal(result.Findings[0].Issues, []string{row.issue}) {
				t.Fatalf("the downgrade = %+v, want refused with one finding of the one hold of %s", result, row.issue)
			}
			waysBackRan := slices.Contains(stages, "inverse:reversed:"+strconv.FormatInt(versionClaimSuspensionRemoved, 10))
			if !waysBackRan || slices.Contains(stages, "inverse:fenced") {
				t.Errorf("the refused downgrade reached %v, want the way back of %d run and no epoch fenced", stages, versionClaimSuspensionRemoved)
			}
			if after := storeAsItStands(t, st, dsn); after != before {
				t.Error("the dumps, the epochs or the version rows changed across the refused downgrade, want each the same")
			}
		})
	}
}

// A downgrade whose census cannot tell whether another project's writer is gone answers unknown
// with writer_unknown and one finding naming that project, and writes nothing. Its control is the
// same store once that project's writer is retired, which downgrades.
func TestADowngradeTheCensusCannotReadNamesTheProject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project string
		retire        bool
	}{
		{name: "another project's writer is not retired", project: "INVUNREAD"},
		{name: "control: that writer is retired", project: "INVUNREADRETIRED", retire: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st, dsn := convertedOldStore(t, row.project)
			execAll(t, st, `insert into daemon_boot (project, started_at, stopped_at) values ('`+censusOther+`', now(), now())`)
			if row.retire {
				if retired := retirementOf(t, st, censusOther); retired.Status != WriterRetired {
					t.Fatalf("the retirement of %s = %+v, want retired", censusOther, retired)
				}
			}
			before := storeAsItStands(t, st, dsn)

			result := downgradeOf(t, st, row.project)

			if row.retire {
				if result.Status != Downgraded {
					t.Fatalf("the downgrade once %s is retired = %+v, want %s", censusOther, result, Downgraded)
				}
				return
			}
			if result.Status != UpgradeUnknown || result.Error == nil || *result.Error != PrecheckErrorWriterUnknown {
				t.Fatalf("the downgrade = %+v, want unknown with %s", result, PrecheckErrorWriterUnknown)
			}
			if len(result.Findings) != 1 || !slices.Equal(result.Findings[0].Projects, []string{censusOther}) {
				t.Errorf("the unknown downgrade names %+v, want one finding naming %s", result.Findings, censusOther)
			}
			if after := storeAsItStands(t, st, dsn); after != before {
				t.Error("the dumps, the epochs or the version rows changed across the unknown downgrade, want each the same")
			}
		})
	}
}

// A downgrade whose census meets a lock no recorded daemon names answers unknown with
// writer_unknown and one finding saying which lock, and writes nothing: a writer gate under a key no
// project the store records owns, and the hold key of a retired project taken by a session that
// names no daemon. Its control is the same store with no such lock, which downgrades.
func TestADowngradeTheCensusCannotReadNamesTheUnnamedLock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project, condition string
		projects                 []string
		lock                     func(t *testing.T, st *Store)
	}{
		{name: "a writer gate no recorded project owns", project: "INVUNNAMEDWRITER", condition: inverseUnnamedWriterCondition,
			lock: func(t *testing.T, st *Store) { takeWriterGate(t, st, "INVNOSUCHWRITER") }},
		{name: "a retired project's hold key taken unnamed", project: "INVUNNAMEDHOLD", condition: inverseUnnamedHoldCondition,
			projects: []string{censusOther}, lock: func(t *testing.T, st *Store) { takeHoldKeyUnnamed(t, st, censusOther) }},
		{name: "control: no such lock", project: "INVUNNAMEDNONE"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st, dsn := convertedOldStore(t, row.project)
			execAll(t, st, `insert into daemon_boot (project, started_at, stopped_at) values ('`+censusOther+`', now(), now())`)
			if retired := retirementOf(t, st, censusOther); retired.Status != WriterRetired {
				t.Fatalf("the retirement of %s = %+v, want retired", censusOther, retired)
			}
			if row.lock == nil {
				if result := downgradeOf(t, st, row.project); result.Status != Downgraded {
					t.Fatalf("the downgrade with no unnamed lock = %+v, want %s", result, Downgraded)
				}
				return
			}
			row.lock(t, st)
			before := storeAsItStands(t, st, dsn)

			result := downgradeOf(t, st, row.project)

			if result.Status != UpgradeUnknown || result.Error == nil || *result.Error != PrecheckErrorWriterUnknown {
				t.Fatalf("the downgrade = %+v, want unknown with %s", result, PrecheckErrorWriterUnknown)
			}
			if len(result.Findings) != 1 || result.Findings[0].Condition != row.condition || result.Findings[0].Rows != 1 ||
				!slices.Equal(result.Findings[0].Projects, row.projects) {
				t.Errorf("the unknown downgrade names %+v, want one finding of %q naming %v", result.Findings, row.condition, row.projects)
			}
			if after := storeAsItStands(t, st, dsn); after != before {
				t.Error("the dumps, the epochs or the version rows changed across the unknown downgrade, want each the same")
			}
		})
	}
}

// An unknown downgrade that names no condition prints an empty list of findings, as every other
// answer of the store commands does; its control, a check that names one, prints that one.
func TestAnUnknownDowngradePrintsAListOfFindings(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		check inverseCheck
		want  string
	}{
		{check: inverseCheck{code: PrecheckErrorWriterUnknown}, want: `"findings":[]`},
		{check: inverseCheck{code: PrecheckErrorWriterUnknown, unknown: []UpgradeFinding{{Condition: "x", Issues: []string{}}}},
			want: `"findings":[{"migration":0,"condition":"x","rows":0,"issues":[]}]`},
	} {
		printed, err := json.Marshal(row.check.result("LEGION"))
		if err != nil || !strings.Contains(string(printed), row.want) {
			t.Errorf("the unknown downgrade prints %s (%v), want %s", printed, err, row.want)
		}
	}
}

// A recorded version this build embeds with no way back, no step of the downgrade's own and no
// entry among the versions that stand for 6ca8f1c4 leaves the downgrade unknown, naming it, rather
// than passing over it. Its control is the same plan over the versions that stand for 6ca8f1c4
// (rollbackTargetStanding), where that version stands and nothing is unknown.
func TestAnEmbeddedVersionWithNoWayBackLeavesTheDowngradeUnknown(t *testing.T) {
	t.Parallel()
	const version = 20261224023049
	if _, err := migrations.WayBack(version); err == nil {
		t.Fatalf("%d carries a way back, so this check cannot reach the version with none", version)
	}
	st, _ := convertedOldStore(t, "INVNOWAYBACK")
	var recorded []int64
	if err := pg.TransactRaw(testwait.Context(t), st.Pool(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
		func(ctx context.Context, tx pgx.Tx) error {
			var err error
			recorded, err = recordedNewestFirstOf(ctx, tx)
			return err
		}); err != nil {
		t.Fatalf("read the versions the store records: %v", err)
	}
	known, wayBack, err := rollbackKnown()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, row := range []struct {
		name     string
		standing map[int64]string
		unknown  bool
	}{
		{name: "no version left standing", standing: map[int64]string{}, unknown: true},
		{name: "control: the versions that stand for 6ca8f1c4", standing: rollbackTargetStanding(RollbackTo6ca8f1c4)},
	} {
		plan, unknown := inversePlanOf(rollbackSteps(recorded, RollbackTargetVersions(RollbackTo6ca8f1c4),
			rollbackTargetRetained(RollbackTo6ca8f1c4), row.standing, known, wayBack))
		named := slices.ContainsFunc(unknown, func(finding UpgradeFinding) bool {
			return finding.Migration == version && finding.Condition == inverseNoWayBackCondition
		})
		if row.unknown {
			if !named || slices.ContainsFunc(plan.steps, func(step inverseStep) bool { return step.version == version }) {
				t.Errorf("%s: the plan reads %d as unknown %t, with steps %+v; want it unknown and no step of it", row.name, version, named, plan.steps)
			}
			continue
		}
		if len(unknown) != 0 || !slices.Contains(plan.standing, version) {
			t.Errorf("%s: the plan leaves %v standing and reads %+v unknown, want %d standing and nothing unknown", row.name, plan.standing, unknown, version)
		}
	}
}

// The downgrade to 6ca8f1c4 plans each version the store records as the rollback to 6ca8f1c4 does
// (RollbackPlan): a version the rollback takes back by its header's way back is a step of the
// downgrade that runs that way back, a version that stands for 6ca8f1c4 stays standing, and a
// version the rollback cannot take back leaves the downgrade unknown, naming it. The repair
// migration alone is the downgrade's own step, which retires it rather than running its header's
// way back. The store records a version this build does not embed beside the converted ones, so
// the plan holds each of the three actions and the comparison is over none of them empty.
func TestTheDowngradePlansEachRecordedVersionAsTheRollbackTo6ca8f1c4Does(t *testing.T) {
	t.Parallel()
	const ahead = 29991231235959
	st, _ := convertedOldStore(t, "INVROLLBACKPLAN")
	execAll(t, st, fmt.Sprintf(`insert into schema_version (version) values (%d)`, ahead))
	var rollback []RollbackStep
	var plan inversePlan
	var unknown []UpgradeFinding
	if err := pg.TransactRaw(testwait.Context(t), st.Pool(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
		func(ctx context.Context, tx pgx.Tx) error {
			var err error
			if rollback, err = RollbackPlan(ctx, tx, RollbackTo6ca8f1c4); err != nil {
				return err
			}
			plan, unknown, err = planInverse(ctx, tx)
			return err
		}); err != nil {
		t.Fatalf("plan the rollback and the downgrade: %v", err)
	}
	actions := map[RollbackAction]int{}
	for _, step := range rollback {
		actions[step.Action]++
	}
	if actions[RollbackWayBack] == 0 || actions[RollbackStanding] == 0 || actions[RollbackUnknown] == 0 {
		t.Fatalf("the rollback plan of the store holds %v; want each action, so each is compared", actions)
	}
	if problems := downgradePlanProblems(rollback, plan, unknown); len(problems) != 0 {
		t.Errorf("the downgrade plans the store otherwise than the rollback to 6ca8f1c4:\n%s", strings.Join(problems, "\n"))
	}
}

func downgradePlanProblems(rollback []RollbackStep, plan inversePlan, unknown []UpgradeFinding) []string {
	var problems []string
	for _, step := range rollback {
		at := slices.IndexFunc(plan.steps, func(planned inverseStep) bool { return planned.version == step.Version })
		standing := slices.Contains(plan.standing, step.Version)
		named := slices.ContainsFunc(unknown, func(finding UpgradeFinding) bool { return finding.Migration == step.Version })
		var wayBack string
		if at >= 0 {
			wayBack = plan.steps[at].wayBack
		}
		switch {
		case step.Version == migrations.UpgradeRepair:
			if at < 0 || wayBack != "" || standing || named {
				problems = append(problems, fmt.Sprintf("%d: the downgrade's own step %t (way back %q), standing %t, unknown %t; want its own step alone",
					step.Version, at >= 0, wayBack, standing, named))
			}
		case step.Action == RollbackWayBack:
			if want := inTransaction(step.WayBack) + "\n" + inverseSupplements[step.Version]; at < 0 || wayBack != want || standing || named {
				problems = append(problems, fmt.Sprintf("%d: the rollback runs its way back; the downgrade's step %t (way back %q), standing %t, unknown %t",
					step.Version, at >= 0, wayBack, standing, named))
			}
		case step.Action == RollbackStanding:
			if at >= 0 || !standing || named {
				problems = append(problems, fmt.Sprintf("%d: the rollback leaves it standing; the downgrade's step %t, standing %t, unknown %t",
					step.Version, at >= 0, standing, named))
			}
		default:
			if at >= 0 || standing || !named {
				problems = append(problems, fmt.Sprintf("%d: the rollback cannot take it back (%s); the downgrade's step %t, standing %t, unknown %t",
					step.Version, step.Reason, at >= 0, standing, named))
			}
		}
	}
	if planned := len(plan.steps) + len(plan.standing) + len(unknown); planned != len(rollback) {
		problems = append(problems, fmt.Sprintf("the downgrade plans %d versions; the rollback plans %d", planned, len(rollback)))
	}
	return problems
}
