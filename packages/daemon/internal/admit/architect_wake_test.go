package admit

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const architectWakeGeneration = 2

var (
	pastTheHandshake   = workflow.StrandedReleaseWake + time.Minute
	insideTheHandshake = workflow.StrandedReleaseWake - time.Minute
	pastTheGate        = workflow.ArchitectGateWake + 30*time.Minute
	insideTheGate      = workflow.ArchitectGateWake - 30*time.Minute
)

type architectWakeFixture struct {
	key            string
	generation     uint64
	stands         phase.Phase
	status         string
	awaiting       *record.Awaiting
	carried        bool
	registered     bool
	admittedAt     time.Time
	entry          int64
	raisedAt       time.Time
	claimed        bool
	state          supervise.ClaimState
	given          int64
	lastReady      time.Time
	task           bool
	queuedAt       time.Time
	confirmed      bool
	interrupted    bool
	taskGeneration uint64
	taskEntry      int64
	firstQueuedAt  time.Time
}

func architectWakeRoot(key string) architectWakeFixture {
	return architectWakeFixture{key: key, generation: architectWakeGeneration, stands: phase.Admitted, status: "in_progress",
		admittedAt: fixedNow, entry: seededEntry, raisedAt: fixedNow, claimed: true, state: supervise.StateIdle,
		given: seededEntry, task: true, queuedAt: fixedNow, confirmed: true}
}

func seedArchitectWakeRoot(t *testing.T, pool *pgxpool.Pool, f architectWakeFixture) {
	t.Helper()
	ctx := context.Background()
	putIssue(t, pool, record.Issue{Key: f.key, Tree: f.key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: "the root " + f.key, Phase: f.stands, Generation: f.generation, Awaiting: f.awaiting,
		Status: f.status, DispatchStatus: f.status, Rank: f.key, HandedOver: true, LastDispatchSeq: 1})
	seedLifecycle(t, pool, f.key)
	takeSlotAt(t, pool, f.key, f.admittedAt)
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		if f.carried {
			if err := records.PutHandedOverRoot(ctx, tx, record.HandedOverRoot{Issue: f.key, Generation: f.generation}); err != nil {
				t.Fatalf("record %s as a root a hand-over created: %v", f.key, err)
			}
		}
		if f.registered {
			if err := records.PutGate(ctx, tx, record.DesignGate{Issue: f.key, ArtifactID: "artifact-" + f.key, LatestVersion: 1}); err != nil {
				t.Fatalf("record the design gate %s registered: %v", f.key, err)
			}
		}
	})
	if f.entry != 0 {
		putArchitectRow(t, pool, f.key, f.entry, f.raisedAt)
	}
	if !f.claimed {
		return
	}
	token := putWorkerClaim(t, pool, f.key, f.key, claim.RoleArchitect, f.generation, f.state, "")
	if f.given != 0 {
		markGivenEntry(t, pool, token, f.given)
	}
	if !f.lastReady.IsZero() {
		if _, err := pool.Exec(ctx, `update claims set last_ready = $2 where token = $1`, string(token), f.lastReady); err != nil {
			t.Fatalf("record when the agent of the claim %s was last ready: %v", token, err)
		}
	}
	if f.task {
		generation, entry := f.generation, f.entry
		if f.taskGeneration != 0 {
			generation = f.taskGeneration
		}
		if f.taskEntry != 0 {
			entry = f.taskEntry
		}
		putArchitectTask(t, pool, token, generation, entry, f.queuedAt, f.confirmed, f.interrupted)
		if !f.firstQueuedAt.IsZero() {
			putArchitectHandshake(t, pool, token, entry, generation, f.firstQueuedAt, time.Time{})
		}
	}
}

func takeSlotAt(t *testing.T, pool *pgxpool.Pool, key string, at time.Time) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		held, err := records.Slots(context.Background(), tx)
		if err != nil {
			t.Fatalf("list slots: %v", err)
		}
		if err := records.PutSlot(context.Background(), tx, record.Slot{Issue: key, Index: len(held), AdmittedAt: at}); err != nil {
			t.Fatalf("put the slot of %s: %v", key, err)
		}
	})
}

func putArchitectTask(t *testing.T, pool *pgxpool.Pool, token claim.Token, generation uint64, entry int64, queued time.Time,
	confirmed, interrupted bool,
) {
	t.Helper()
	var at *time.Time
	if confirmed {
		took := queued.Add(time.Minute)
		at = &took
	}
	if _, err := pool.Exec(context.Background(), `insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at,
		generation, phase, entry, confirmed_at, interrupted) values ($1, 'outbox:21', 'Carry the tree on.', $2, $3, '', $4, $5, $6)`,
		string(token), queued, int64(generation), entry, at, interrupted); err != nil {
		t.Fatalf("record the task the architect claim %s holds: %v", token, err)
	}
}

func putArchitectHandshake(t *testing.T, pool *pgxpool.Pool, token claim.Token, entry int64, generation uint64, queued, confirmed time.Time) {
	t.Helper()
	var at *time.Time
	if !confirmed.IsZero() {
		at = &confirmed
	}
	if _, err := pool.Exec(context.Background(), `update claims set handshake_entry = $2, handshake_generation = $3, handshake_queued_at = $4,
		handshake_confirmed_at = $5 where token = $1`, string(token), entry, int64(generation), queued, at); err != nil {
		t.Fatalf("record the handshake of entry %d of the claim %s as first queued at %s and confirmed at %v: %v",
			entry, token, queued, at, err)
	}
}

func architectWakes(t *testing.T, pool *pgxpool.Pool, root string) []string {
	t.Helper()
	var reasons []string
	for _, row := range controllerNotices(t, pool) {
		if notice := row.payload.(record.ControllerNotice); row.issue == root && notice.Kind == record.ArchitectStalledNotice {
			reasons = append(reasons, notice.Reason)
		}
	}
	return reasons
}

func architectWakeMarks(t *testing.T, pool *pgxpool.Pool, root string, generation uint64) []record.ArchitectStallArm {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select arm from architect_stalled_notices
		where issue = $1 and tree = $1 and generation = $2 order by arm`, root, int64(generation))
	if err != nil {
		t.Fatalf("list the arms %s is marked told for: %v", root, err)
	}
	defer rows.Close()
	var arms []record.ArchitectStallArm
	for rows.Next() {
		var arm string
		if err := rows.Scan(&arm); err != nil {
			t.Fatalf("read an arm %s is marked told for: %v", root, err)
		}
		arms = append(arms, record.ArchitectStallArm(arm))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list the arms %s is marked told for: %v", root, err)
	}
	return arms
}

type stallReports struct {
	t      *testing.T
	pool   *pgxpool.Pool
	logged bytes.Buffer
}

func recordStallReports(t *testing.T, pool *pgxpool.Pool, a *Admission) *stallReports {
	r := &stallReports{t: t, pool: pool}
	a.log = slog.New(slog.NewJSONHandler(&r.logged, nil))
	return r
}

func (r *stallReports) of(root string) []string {
	r.t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(r.logged.Bytes()))
	var reasons []string
	for decoder.More() {
		var line struct {
			Issue  string `json:"issue"`
			Arm    string `json:"arm"`
			Reason string `json:"reason"`
		}
		if err := decoder.Decode(&line); err != nil {
			r.t.Fatal(err)
		}
		if line.Issue != root {
			continue
		}
		switch line.Arm {
		case "architect-took-nothing":
			reasons = append(reasons, record.ArchitectTookNothing.Words()+": "+line.Reason)
		case "architect-unreachable":
			reasons = append(reasons, record.ArchitectClaimUnreachable.Words()+": "+line.Reason)
		}
	}
	rows, err := r.pool.Query(r.t.Context(), `select payload->>'reason' from outbox where issue = $1
		and kind = 'notice' and payload->>'kind' = 'design-gate-overdue' order by id`, root)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var reason string
		if err := rows.Scan(&reason); err != nil {
			r.t.Fatal(err)
		}
		reasons = append(reasons, record.ArchitectSlowBeforeGate.Words()+": "+reason)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return reasons
}

func (r *stallReports) assert(root string, arms []record.ArchitectStallArm, why string) {
	r.t.Helper()
	if wakes := architectWakes(r.t, r.pool, root); len(wakes) != 0 {
		r.t.Fatalf("the controller received stalls on %s: %q", root, wakes)
	}
	reasons := r.of(root)
	if len(reasons) != len(arms) {
		r.t.Fatalf("stall reports on %s = %q, want one for each of %v: %s", root, reasons, arms, why)
	}
	for i, arm := range arms {
		if !strings.HasPrefix(reasons[i], arm.Words()+":") || !strings.Contains(reasons[i], root) {
			r.t.Errorf("stall report %d on %s = %q, want it to name %s and its %s: %s", i, root, reasons[i], root, arm, why)
		}
	}
}

func assertNoArchitectWakes(t *testing.T, pool *pgxpool.Pool, root string) {
	t.Helper()
	if reasons := architectWakes(t, pool, root); len(reasons) != 0 {
		t.Fatalf("controller notices for %s = %q, want none", root, reasons)
	}
}

func assertDesignGateOverdue(t *testing.T, pool *pgxpool.Pool, root string, count int, why string) []record.Notice {
	t.Helper()
	notices := gateNotices(t, pool, root, record.DesignGateOverdueNotice)
	if len(notices) != count {
		t.Fatalf("overdue design notices for %s = %+v, want %d: %s", root, notices, count, why)
	}
	for _, notice := range notices {
		if notice.Role != claim.RoleArchitect {
			t.Errorf("overdue design gate notice for %s targets %q, want the root's architect: %s", root, notice.Role, why)
		}
	}
	return notices
}

func TestArchitectHandshakeStallsStayVisibleWithoutControllerNotices(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		arm      record.ArchitectStallArm
		change   func(*architectWakeFixture)
		why      string
		restarts bool
	}{
		{
			name: "the architect took nothing", arm: record.ArchitectTookNothing,
			change: func(f *architectWakeFixture) {
				f.queuedAt, f.confirmed = fixedNow.Add(-pastTheHandshake), false
			},
			why: "the task of its entry has stood queued to the claim past the bound with no turn confirming it, and the daemon writes no second start while it stands",
		},
		{
			name: "the architect's claim failed", arm: record.ArchitectClaimUnreachable,
			change: func(f *architectWakeFixture) {
				f.state, f.task = supervise.StateFailed, false
			},
			why: "the claim failed and no queued start can reach it",
		},
		{
			name: "the root holds no architect claim at all", arm: record.ArchitectClaimUnreachable,
			change: func(f *architectWakeFixture) {
				f.claimed, f.task = false, false
				f.raisedAt = fixedNow.Add(-pastTheHandshake)
			},
			why:      "its entry is overdue and no claim was ever created",
			restarts: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			registerController(t, pool)
			admission := quiet(t, 1)
			reports := recordStallReports(t, pool, admission)
			const root = "LEGION-820"
			fixture := architectWakeRoot(root)
			tc.change(&fixture)
			seedArchitectWakeRoot(t, pool, fixture)

			if arms := architectStallArmsOf(t, pool, admission, root); !slices.Equal(arms, []record.ArchitectStallArm{tc.arm}) {
				t.Fatalf("the state's reading of %s names the arms %v before any pass, want the one %s: %s", root, arms, tc.arm, tc.why)
			}
			applySweep(t, pool, admission, "wake-1")
			if fixture.state == supervise.StateFailed {
				ageUnattemptedArchitectStarts(t, pool, root)
			}
			for _, pass := range []string{"wake-2", "wake-3"} {
				applySweep(t, pool, admission, pass)
			}

			reports.assert(root, []record.ArchitectStallArm{tc.arm}, tc.why)
			assertNoArchitectWakes(t, pool, root)
			if marks := architectWakeMarks(t, pool, root, architectWakeGeneration); len(marks) != 0 {
				t.Fatalf("stall marks for %s = %v, want none: %s", root, marks, tc.why)
			}
			if tc.restarts {
				if reason := reports.of(root)[0]; !strings.Contains(reason, "the daemon wrote the start of its architect again in the same transaction as this report") ||
					strings.Contains(reason, "no start of one queued in the last") {
					t.Fatalf("the report on %s = %q, want it to say the first pass wrote the start again: %s", root, reason, tc.why)
				}
				if starts := architectStartsOf(t, pool, root); len(starts) != 1 {
					t.Fatalf("the architect starts of %s = %+v, want the one the first pass wrote", root, starts)
				}
			}
		})
	}
}

func TestStateListsBothArchitectHandshakeStalls(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	registerController(t, pool)
	admission := quiet(t, 1)
	reports := recordStallReports(t, pool, admission)
	const root = "LEGION-821"
	fixture := architectWakeRoot(root)
	fixture.state, fixture.confirmed = supervise.StateFailed, false
	fixture.queuedAt = fixedNow.Add(-pastTheHandshake)
	seedArchitectWakeRoot(t, pool, fixture)

	applySweep(t, pool, admission, "two-arms-1")
	reports.assert(root, []record.ArchitectStallArm{record.ArchitectTookNothing}, "the failed launch's recheck is still pending")
	ageUnattemptedArchitectStarts(t, pool, root)
	applySweep(t, pool, admission, "two-arms-2")

	assertNoArchitectWakes(t, pool, root)
	want := []record.ArchitectStallArm{record.ArchitectTookNothing, record.ArchitectClaimUnreachable}
	reports.assert(root, want, "the failed claim and its unconfirmed task are two facts")
	if arms := architectStallArmsOf(t, pool, admission, root); !slices.Equal(arms, want) {
		t.Fatalf("stall arms for %s = %v, want %v", root, arms, want)
	}
}

func TestArchitectDesignStallTellsOnlyTheRootArchitect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		controller bool
	}{
		{name: "with a controller", controller: true},
		{name: "without a controller"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			if tc.controller {
				registerController(t, pool)
			}
			admission := quiet(t, 2)
			const slow, untaken = "LEGION-820", "LEGION-821"
			fixture := architectWakeRoot(slow)
			since := fixedNow.Add(-workflow.ArchitectGateWake - 2*time.Minute)
			fixture.admittedAt, fixture.raisedAt, fixture.queuedAt = since, since, since
			seedArchitectWakeRoot(t, pool, fixture)
			fixture = architectWakeRoot(untaken)
			fixture.queuedAt, fixture.confirmed = fixedNow.Add(-pastTheHandshake), false
			seedArchitectWakeRoot(t, pool, fixture)

			want := []record.ArchitectStallArm{record.ArchitectSlowBeforeGate}
			if arms := architectStallArmsOf(t, pool, admission, slow); !slices.Equal(arms, want) {
				t.Fatalf("state names %v for %s, want %v", arms, slow, want)
			}
			if !entrySweepGateOpens(t, pool, admission) {
				t.Error("the entry sweep did not open for the root with no design-gate step registered")
			}
			applySweep(t, pool, admission, "overdue-design-1")
			applySweep(t, pool, admission, "overdue-design-2")

			notices := gateNotices(t, pool, slow, record.DesignGateOverdueNotice)
			if len(notices) != 1 || notices[0].Role != claim.RoleArchitect {
				t.Errorf("outbox notices for %s = %+v; want one overdue design gate notice for its architect", slow, notices)
			} else if !strings.HasPrefix(notices[0].Reason, slow+" has waited more than 90 minutes (since "+since.UTC().Format(time.RFC3339)+")") {
				t.Errorf("outbox reason for %s = %q; want the recorded admission time and the root", slow, notices[0].Reason)
			}
			if wakes := architectWakes(t, pool, slow); len(wakes) != 0 {
				t.Errorf("controller notices for %s = %q; want none for its overdue design gate", slow, wakes)
			}
			if marks := architectWakeMarks(t, pool, slow, architectWakeGeneration); !slices.Equal(marks, want) {
				t.Errorf("stall marks for %s = %v; want %v", slow, marks, want)
			}
			assertNoArchitectWakes(t, pool, untaken)
			if marks := architectWakeMarks(t, pool, untaken, architectWakeGeneration); len(marks) != 0 {
				t.Errorf("stall marks for %s = %v, want none", untaken, marks)
			}
			if entrySweepGateOpens(t, pool, admission) {
				t.Error("the entry sweep still opens after the notice was queued")
			}
		})
	}
}

func TestDesignGateReminderGivesTheActionForTheProjectsGate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		gate            config.DesignGate
		requestApproval bool
	}{
		{name: "no steps", gate: config.DesignGateOff},
		{name: "gates the spec", gate: config.DesignGateRootIssues, requestApproval: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmissionWithGate(t, 1, tc.gate, nil)
			const root = "LEGION-820"
			fixture := architectWakeRoot(root)
			since := fixedNow.Add(-pastTheGate)
			fixture.admittedAt, fixture.raisedAt, fixture.queuedAt = since, since, since
			seedArchitectWakeRoot(t, pool, fixture)

			applySweep(t, pool, admission, "remind-overdue-design")

			notice := assertDesignGateOverdue(t, pool, root, 1, tc.name)[0]
			if notice.TreeGeneration != architectWakeGeneration {
				t.Errorf("notice targets run %d, want run %d", notice.TreeGeneration, architectWakeGeneration)
			}
			if asks := strings.Contains(notice.Reason, "dispatch request-approval"); asks != tc.requestApproval {
				t.Errorf("notice instructs how to request approval = %t, want %t: %q", asks, tc.requestApproval, notice.Reason)
			}
			if !tc.requestApproval && !strings.Contains(notice.Reason, "current spec") {
				t.Errorf("notice gives no instruction to register the current spec: %q", notice.Reason)
			}
		})
	}
}

func TestATaskItsRowSupersededRaisesNoTookNothingWakeAndTheRowsEntryIsSent(t *testing.T) {
	t.Parallel()
	const resumed = "A person answered your ask ask-q; read it."
	answered := &record.Awaiting{Ask: "ask-q", Since: seqMark(10), AnsweredBy: record.AnsweredByAsk, AnsweredDetail: "ask-q"}
	for _, tc := range []struct {
		name     string
		change   func(*architectWakeFixture)
		resume   bool
		awaiting *record.Awaiting
		want     []record.ArchitectStallArm
		sent     int64
		names    string
		why      string
	}{
		{
			name: "the task of the run before the root's re-admission",
			change: func(f *architectWakeFixture) {
				f.entry, f.given = seededEntry+1, seededEntry
				f.taskGeneration, f.taskEntry = architectWakeGeneration-1, seededEntry
			},
			sent: seededEntry + 1,
			why: "re-admission ended the run that task is of, so the start of the row's entry takes its place, and the claim was " +
				"never queued the row's entry to take",
		},
		{
			name: "the task of the entry below a resume's entry", resume: true, awaiting: answered,
			change: func(f *architectWakeFixture) { f.stands = phase.Planning },
			sent:   seededEntry + 1, names: "ask-q",
			why: "the resume's entry keeps the root in the reach past admitted until its claim is given it, and the task of the " +
				"entry before is one that entry has moved past",
		},
		{
			name: "the task of the row's own entry", change: func(*architectWakeFixture) {},
			want: []record.ArchitectStallArm{record.ArchitectTookNothing},
			why:  "the claim was given the row's entry and took nothing of it, so the sweep writes nothing and the wake is the one thing left",
		},
		{
			name: "a root past admitted whose row's entry the derivation raised", resume: true,
			change: func(f *architectWakeFixture) { f.stands = phase.Planning },
			why: "a root past admitted under its own power is outside the reach when no resume's entry is owed, so no task of it " +
				"was the sweep's to send",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			registerController(t, pool)
			admission := quiet(t, 1)
			reports := recordStallReports(t, pool, admission)
			const root = "LEGION-826"
			fixture := architectWakeRoot(root)
			fixture.queuedAt, fixture.confirmed = fixedNow.Add(-pastTheHandshake), false
			tc.change(&fixture)
			seedArchitectWakeRoot(t, pool, fixture)
			if tc.resume {
				inTx(t, pool, func(tx pgx.Tx) {
					if err := record.NewStore().PutPhase(context.Background(), tx, record.PhaseRow{Issue: root, Role: claim.RoleArchitect,
						Claim: architectToken(t, root), Entry: seededEntry + 1, EntryTask: resumed,
						EntryAwaiting: tc.awaiting, EntryRaisedAt: fixedNow.Add(-pastTheHandshake)}); err != nil {
						t.Fatalf("raise the architect's entry of %s above the entry its claim was given: %v", root, err)
					}
				})
			}

			if arms := architectStallArmsOf(t, pool, admission, root); !slices.Equal(arms, tc.want) {
				t.Fatalf("the state's reading of %s names the arms %v, want %v: %s", root, arms, tc.want, tc.why)
			}
			applySweep(t, pool, admission, "superseded-1")
			applySweep(t, pool, admission, "superseded-2")
			reports.assert(root, tc.want, tc.why)

			starts := architectStartsOf(t, pool, root)
			if tc.sent == 0 {
				if len(starts) != 0 {
					t.Fatalf("the architect starts of %s = %+v, want none: %s", root, starts, tc.why)
				}
				return
			}
			if len(starts) != 1 {
				t.Fatalf("the architect starts of %s after two passes = %+v, want the one start of entry %d: %s", root, starts, tc.sent, tc.why)
			}
			start := starts[0]
			sent := startText(t, pool, root, config.DesignGateRootIssues, start)
			if start.Entry != tc.sent || start.Generation != architectWakeGeneration || sent == "" ||
				!strings.Contains(sent, tc.names) {
				t.Fatalf("the architect start of %s = entry %d of generation %d carrying %q, want the work of entry %d of generation %d naming %q: %s",
					root, start.Entry, start.Generation, sent, tc.sent, architectWakeGeneration, tc.names, tc.why)
			}
		})
	}
}

func TestAnArchitectWakeIsNotRaisedForARootThatCannotHearItsEntry(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	registerController(t, pool)
	admission := quiet(t, 2)
	reports := recordStallReports(t, pool, admission)
	const deaf, heard = "LEGION-822", "LEGION-823"
	for _, key := range []string{deaf, heard} {
		fixture := architectWakeRoot(key)
		fixture.queuedAt, fixture.confirmed = fixedNow.Add(-pastTheHandshake), false
		if key == deaf {
			fixture.status = "backlog"
		}
		seedArchitectWakeRoot(t, pool, fixture)
	}

	applySweep(t, pool, admission, "cannot-hear")

	reports.assert(deaf, nil, "the root has left the workflow")
	reports.assert(heard, []record.ArchitectStallArm{record.ArchitectTookNothing},
		"this root differs from the quiet one in its Dispatch status alone, so the status is what the first arm reads")
}

func TestNoArchitectWakeIsRaisedForARootThatIsMovingAlong(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*architectWakeFixture)
		why    string
	}{
		{
			name: "an architect that confirmed inside the bound",
			change: func(f *architectWakeFixture) {
				f.queuedAt = fixedNow.Add(-insideTheHandshake)
			},
			why: "a turn of the claim took the task, so the architect took what it was sent",
		},
		{
			name: "a gate registered inside the gate bound",
			change: func(f *architectWakeFixture) {
				f.registered = true
				f.admittedAt, f.raisedAt, f.queuedAt = fixedNow.Add(-pastTheGate), fixedNow.Add(-pastTheGate), fixedNow.Add(-pastTheGate)
			},
			why: "the gate arm reads a root with no step of its design gate registered, and this root registered one",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			registerController(t, pool)
			admission := quiet(t, 1)
			reports := recordStallReports(t, pool, admission)
			const root = "LEGION-824"
			fixture := architectWakeRoot(root)
			tc.change(&fixture)
			seedArchitectWakeRoot(t, pool, fixture)

			applySweep(t, pool, admission, "quiet-1")
			applySweep(t, pool, admission, "quiet-2")

			reports.assert(root, nil, tc.why)
		})
	}
}

func TestTheTookNothingArchitectWakeCountsATakenBackTaskFromTheRelaunchedAgentsReady(t *testing.T) {
	t.Parallel()
	queued := fixedNow.Add(-40 * time.Minute)
	for _, tc := range []struct {
		name      string
		state     supervise.ClaimState
		lastReady time.Time
		want      []record.ArchitectStallArm
		why       string
	}{
		{
			name: "a claim the relaunch is still launching", state: supervise.StateLaunching, lastReady: queued.Add(-time.Minute),
			why: "the architect worked the task until the let-go, and the relaunched agent cannot take it yet",
		},
		{
			name: "a relaunched claim whose agent was ready past the bound", state: supervise.StateReady,
			lastReady: fixedNow.Add(-pastTheHandshake), want: []record.ArchitectStallArm{record.ArchitectTookNothing},
			why: "the relaunched agent could take the task for longer than the bound and no turn confirmed it",
		},
		{
			name: "a relaunched claim whose agent was ready inside the bound", state: supervise.StateReady,
			lastReady: fixedNow.Add(-insideTheHandshake),
			why:       "the relaunched agent has been able to take the task for less than the bound",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			registerController(t, pool)
			admission := quiet(t, 1)
			reports := recordStallReports(t, pool, admission)
			const root = "LEGION-829"
			fixture := architectWakeRoot(root)
			fixture.state, fixture.lastReady = tc.state, tc.lastReady
			fixture.raisedAt, fixture.queuedAt, fixture.confirmed, fixture.interrupted = queued, queued, false, true
			seedArchitectWakeRoot(t, pool, fixture)

			if arms := architectStallArmsOf(t, pool, admission, root); !slices.Equal(arms, tc.want) {
				t.Fatalf("the state's reading of %s names the arms %v, want %v: %s", root, arms, tc.want, tc.why)
			}
			applySweep(t, pool, admission, "taken-back-1")
			applySweep(t, pool, admission, "taken-back-2")

			reports.assert(root, tc.want, tc.why)
			if len(tc.want) == 0 {
				return
			}
			if reason, ready := reports.of(root)[0], tc.lastReady.UTC().Format(time.RFC3339); !strings.Contains(reason, ready) {
				t.Fatalf("stall report on %s = %q, want the relaunched agent's ready at %s", root, reason, ready)
			}
		})
	}
}

func TestTheTookNothingArchitectWakeCountsFromTheEntrysFirstQueueing(t *testing.T) {
	t.Parallel()
	resent := fixedNow.Add(-5 * time.Minute)
	for _, tc := range []struct {
		name  string
		first time.Time
		want  []record.ArchitectStallArm
		why   string
	}{
		{
			name: "an entry first queued fifteen minutes ago", first: fixedNow.Add(-15 * time.Minute),
			want: []record.ArchitectStallArm{record.ArchitectTookNothing},
			why:  "the entry's task was first queued past the bound and no turn has confirmed a task of it since",
		},
		{
			name: "an entry first queued nine minutes ago", first: fixedNow.Add(-9 * time.Minute),
			why: "the entry's task was first queued inside the bound",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			registerController(t, pool)
			admission := quiet(t, 1)
			reports := recordStallReports(t, pool, admission)
			const root = "LEGION-830"
			fixture := architectWakeRoot(root)
			fixture.queuedAt, fixture.confirmed, fixture.firstQueuedAt = resent, false, tc.first
			seedArchitectWakeRoot(t, pool, fixture)

			if arms := architectStallArmsOf(t, pool, admission, root); !slices.Equal(arms, tc.want) {
				t.Fatalf("the state's reading of %s names the arms %v, want %v: %s", root, arms, tc.want, tc.why)
			}
			applySweep(t, pool, admission, "first-queued-1")
			applySweep(t, pool, admission, "first-queued-2")
			reports.assert(root, tc.want, tc.why)
			if starts := architectStartsOf(t, pool, root); len(starts) != 0 {
				t.Fatalf("the architect starts of %s = %+v, want none: its claim was given the entry its row names", root, starts)
			}
			if len(tc.want) == 0 {
				return
			}
			reason := reports.of(root)[0]
			if first := tc.first.UTC().Format(time.RFC3339); !strings.Contains(reason, "first queued to the architect's claim of "+root+" at "+first) {
				t.Fatalf("the wake of %s = %q, want it to name %s, when the entry's task was first queued", root, reason, first)
			}
		})
	}
}

func TestTheUnreachableClaimArchitectWakeIsRaisedOnlyWhereNoQueuedStartRelaunchesTheClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		state    supervise.ClaimState
		queued   uint64
		ran      bool
		attempts int
		lease    time.Duration
		awaiting *record.Awaiting
		woken    bool
		says     string
		stranded bool
		why      string
	}{
		{name: "a retired claim with a start of its run queued", state: supervise.StateRetired, queued: architectWakeGeneration,
			why: "the queued start relaunches the retired claim on its kept session"},
		{name: "a retired claim with no start queued", state: supervise.StateRetired, woken: true, stranded: true,
			says: "no start of its run queued in the last 10m0s waits to relaunch it",
			why:  "nothing the daemon has queued will relaunch the retired claim"},
		{name: "a retired claim with a start of an earlier run queued", state: supervise.StateRetired, queued: architectWakeGeneration - 1,
			woken: true, stranded: true, says: "no start of its run queued in the last 10m0s waits to relaunch it",
			why: "a start of the run before reaches no claim of this run"},
		{name: "a failed claim with a start of its run queued", state: supervise.StateFailed, queued: architectWakeGeneration,
			why: "the queued start relaunches the failed claim on its kept session"},
		{name: "a failed claim with no start queued", state: supervise.StateFailed, woken: true, stranded: true,
			says: "no start of its run queued in the last 10m0s waits to relaunch it",
			why:  "nothing the daemon has queued will relaunch the failed claim"},
		{name: "a retired claim of a root waiting on a person", state: supervise.StateRetired,
			awaiting: &record.Awaiting{Ask: "ask-q", Since: seqMark(10)}, woken: true,
			says: "The root waits on a person, and the daemon queues the next start of its architect when that wait is answered.",
			why: "the root is in the workflow and no start the daemon has queued relaunches the retired claim, while workflow.Stranded " +
				"leaves the claim out because the answer to the wait will start it"},
		{name: "a failed claim of a root waiting on a person", state: supervise.StateFailed,
			awaiting: &record.Awaiting{Ask: "ask-q", Since: seqMark(10)}, woken: true,
			says: "The root waits on a person, and the daemon queues the next start of its architect when that wait is answered.",
			why: "the root is in the workflow and no start the daemon has queued relaunches the failed claim, while workflow.Stranded " +
				"leaves the claim out because the answer to the wait will start it"},
		{name: "a retired claim whose start is in its first run against it", state: supervise.StateRetired,
			queued: architectWakeGeneration, ran: true, lease: time.Minute,
			why: "the outbox records the start on the claim before it relaunches the claim, so that start is still the daemon's next move"},
		{name: "a failed claim whose start is in its first run against it", state: supervise.StateFailed,
			queued: architectWakeGeneration, ran: true, lease: time.Minute,
			why: "the outbox records the start on the claim before it relaunches the claim, so that start is still the daemon's next move"},
		{name: "a failed claim whose start no run has ended yet, though it stands as the claim's last start", state: supervise.StateFailed,
			queued: architectWakeGeneration, ran: true,
			why: "no run of the start has ended without success, so nothing says it failed against the claim, and it was queued inside the bound"},
		{name: "a retired claim whose start the outbox is running now, after an earlier run of it waited", state: supervise.StateRetired,
			queued: architectWakeGeneration, ran: true, attempts: 1, lease: time.Minute,
			why: "a lane holds the start under a live lease, so the outbox is relaunching the claim now, whatever the earlier run that waited added to its attempts"},
		{name: "a failed claim whose own start has run against it and left it failed", state: supervise.StateFailed,
			queued: architectWakeGeneration, ran: true, attempts: 3, woken: true,
			says: "The start of its run has run against it and left it failed",
			why: "the outbox only runs that start again on its backoff, which cures nothing, so the arm shows in state, " +
				"while Stranded leaves the claim out because that start will run again"},
		{name: "a failed claim whose own start left it failed, under the lapsed lease of a lane that died", state: supervise.StateFailed,
			queued: architectWakeGeneration, ran: true, attempts: 3, lease: -5 * time.Minute, woken: true,
			says: "The start of its run has run against it and left it failed",
			why: "a lapsed lease holds nothing, as the outbox's own due predicate reads it, so that start is one the outbox only runs " +
				"again on its backoff, which cures nothing; Stranded leaves the claim out because that start will run again"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := migratedPool(t)
			registerController(t, pool)
			admission := quiet(t, 1)
			reports := recordStallReports(t, pool, admission)
			const root = "LEGION-825"
			fixture := architectWakeRoot(root)
			fixture.state, fixture.task = tc.state, false
			if tc.awaiting != nil {
				fixture.stands, fixture.awaiting = phase.AwaitingPerson, tc.awaiting
			}
			seedArchitectWakeRoot(t, pool, fixture)
			token := architectToken(t, root)
			if tc.queued != 0 {
				inTx(t, pool, func(tx pgx.Tx) {
					row, err := record.NewOutboxRow(root, record.SuperviseRequest{Op: "start", Tree: root, Role: claim.RoleArchitect,
						Generation: tc.queued, Task: seededArchitectTask(root), Entry: seededEntry}, fixedNow)
					if err != nil {
						t.Fatalf("build the architect start of %s at generation %d: %v", root, tc.queued, err)
					}
					if err := record.NewStore().Enqueue(ctx, tx, row); err != nil {
						t.Fatalf("queue the architect start of %s at generation %d: %v", root, tc.queued, err)
					}
					if !tc.ran {
						return
					}
					var startRow int64
					if err := tx.QueryRow(ctx, `select max(id) from outbox where issue = $1 and kind = 'supervise'`, root).Scan(&startRow); err != nil {
						t.Fatalf("read the start row of %s: %v", root, err)
					}
					if _, err := tx.Exec(ctx, `update outbox set attempts = $1 where id = $2`, tc.attempts, startRow); err != nil {
						t.Fatalf("record %d unsuccessful runs of start row %d: %v", tc.attempts, startRow, err)
					}
					if tc.lease != 0 {
						if _, err := tx.Exec(ctx, `update outbox set lease_token = 'lane', lease_until = now() + make_interval(secs => $2) where id = $1`,
							startRow, tc.lease.Seconds()); err != nil {
							t.Fatalf("lease start row %d to a lane until %s from now: %v", startRow, tc.lease, err)
						}
					}
					if _, err := tx.Exec(ctx, `update claims set last_start_row = $1 where token = $2`, startRow, string(token)); err != nil {
						t.Fatalf("record start row %d as the last start that ran against %s: %v", startRow, token, err)
					}
				})
			}

			claims := storedClaims(t, pool)
			var named []supervise.Claim
			inTx(t, pool, func(tx pgx.Tx) {
				var err error
				named, err = workflow.Stranded(ctx, tx, record.NewStore(), testProject, nil, claims, nil, fixedNow)
				if err != nil {
					t.Fatalf("read the stranded claims: %v", err)
				}
			})
			stranded := len(named) == 1 && named[0].Token == token
			if stranded != tc.stranded || (!stranded && len(named) != 0) {
				t.Fatalf("the stranded claims = %+v, want the %s architect claim of %s named = %t: %s", named, tc.state, root, tc.stranded, tc.why)
			}
			var want []record.ArchitectStallArm
			if tc.woken {
				want = []record.ArchitectStallArm{record.ArchitectClaimUnreachable}
			}
			if arms := architectStallArmsOf(t, pool, admission, root); !slices.Equal(arms, want) {
				t.Fatalf("the state's reading of %s names the arms %v, want %v: %s", root, arms, want, tc.why)
			}

			applySweep(t, pool, admission, "unreachable-1")
			if !tc.woken {
				reports.assert(root, nil, tc.why)
				return
			}
			if tc.state == supervise.StateFailed && tc.queued == 0 && tc.awaiting == nil {
				ageUnattemptedArchitectStarts(t, pool, root)
			}
			applySweep(t, pool, admission, "unreachable-2")
			reports.assert(root, []record.ArchitectStallArm{record.ArchitectClaimUnreachable}, tc.why)
			if reasons := reports.of(root); !strings.Contains(reasons[0], tc.says) {
				t.Errorf("the wake of %s = %q, want it to say %q: %s", root, reasons[0], tc.says, tc.why)
			}
		})
	}
}

func TestTheUnreachableClaimArchitectWakeIsRaisedForAStartQueuedPastTheBoundThatNeverRan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		age   time.Duration
		woken bool
	}{
		{name: "queued 11 minutes ago", age: 11 * time.Minute, woken: true},
		{name: "queued 9 minutes ago", age: 9 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := migratedPool(t)
			registerController(t, pool)
			admission := quiet(t, 1)
			reports := recordStallReports(t, pool, admission)
			const root = "LEGION-827"
			fixture := architectWakeRoot(root)
			fixture.state, fixture.task = supervise.StateFailed, false
			seedArchitectWakeRoot(t, pool, fixture)
			inTx(t, pool, func(tx pgx.Tx) {
				row, err := record.NewOutboxRow(root, record.SuperviseRequest{Op: "start", Tree: root, Role: claim.RoleArchitect,
					Generation: architectWakeGeneration, Task: seededArchitectTask(root), Entry: seededEntry}, fixedNow)
				if err != nil {
					t.Fatalf("build the architect start of %s: %v", root, err)
				}
				if err := record.NewStore().Enqueue(ctx, tx, row); err != nil {
					t.Fatalf("queue the architect start of %s: %v", root, err)
				}
				if _, err := tx.Exec(ctx, `update outbox set created_at = now() - make_interval(secs => $1) where issue = $2 and kind = 'supervise'`,
					tc.age.Seconds(), root); err != nil {
					t.Fatalf("date the architect start of %s %s before now: %v", root, tc.age, err)
				}
			})

			var want []record.ArchitectStallArm
			if tc.woken {
				want = []record.ArchitectStallArm{record.ArchitectClaimUnreachable}
			}
			if arms := architectStallArmsOf(t, pool, admission, root); !slices.Equal(arms, want) {
				t.Fatalf("the state's reading of %s names the arms %v with its start %s, want %v", root, arms, tc.name, want)
			}
			applySweep(t, pool, admission, "owed-1")
			applySweep(t, pool, admission, "owed-2")
			reports.assert(root, want,
				"a start that has stood owed past the bound without running is no next move, so the failed claim is the arm's case")
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestTheArchitectWakeBoundStartsAgainWhenARootIsReadmitted(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	registerController(t, pool)
	admission := quiet(t, 1)
	reports := recordStallReports(t, pool, admission)
	const root = "LEGION-826"
	fixture := architectWakeRoot(root)
	fixture.generation = architectWakeGeneration
	fixture.admittedAt, fixture.raisedAt, fixture.queuedAt = fixedNow.Add(-pastTheGate), fixedNow.Add(-pastTheGate), fixedNow.Add(-pastTheGate)
	seedArchitectWakeRoot(t, pool, fixture)

	applySweep(t, pool, admission, "readmit-1")
	reports.assert(root, []record.ArchitectStallArm{record.ArchitectSlowBeforeGate},
		"the root stood at admitted past the bound with nothing registered")

	readmitted := issue(t, pool, root)
	readmitted.Generation = architectWakeGeneration + 1
	putIssue(t, pool, readmitted)
	if _, err := pool.Exec(context.Background(), `update issues set tree_generation = generation where key = $1`, root); err != nil {
		t.Fatalf("raise the tree's run of %s with its re-admission: %v", root, err)
	}
	takeSlotAt(t, pool, root, fixedNow)
	putArchitectRow(t, pool, root, seededEntry+1, fixedNow)
	markGivenEntry(t, pool, architectToken(t, root), seededEntry+1)

	applySweep(t, pool, admission, "readmit-2")
	reports.assert(root, []record.ArchitectStallArm{record.ArchitectSlowBeforeGate},
		"the re-admitted run is inside its own bound, so the first run's wake is still the only one")

	takeSlotAt(t, pool, root, fixedNow.Add(-pastTheGate))
	putArchitectRow(t, pool, root, seededEntry+1, fixedNow.Add(-pastTheGate))

	applySweep(t, pool, admission, "readmit-3")
	reports.assert(root, []record.ArchitectStallArm{record.ArchitectSlowBeforeGate, record.ArchitectSlowBeforeGate},
		"the new admission's entry gets one report after its own bound")
	if marks := architectWakeMarks(t, pool, root, architectWakeGeneration+1); len(marks) != 1 {
		t.Fatalf("the arms the re-admitted %s is marked told for = %v, want the gate arm once for the new run", root, marks)
	}
}

func TestTheGateArchitectWakeIsNotRaisedForARootAHandoverCarriedIn(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	registerController(t, pool)
	admission := quiet(t, 1)
	reports := recordStallReports(t, pool, admission)
	const root = "LEGION-827"
	fixture := architectWakeRoot(root)
	fixture.stands, fixture.carried, fixture.status = phase.Implementing, true, "in_progress"
	fixture.admittedAt, fixture.raisedAt, fixture.queuedAt = fixedNow.Add(-pastTheGate), fixedNow.Add(-pastTheGate), fixedNow.Add(-pastTheGate)
	seedArchitectWakeRoot(t, pool, fixture)

	applySweep(t, pool, admission, "handover-1")
	applySweep(t, pool, admission, "handover-2")

	reports.assert(root, nil, "the gate arm reads a root standing at admitted, not implementing")
	inTx(t, pool, func(tx pgx.Tx) {
		reached, err := workflow.ArchitectAtWork(context.Background(), tx, record.NewStore(), issue(t, pool, root),
			record.PhaseEntry{}, record.RoleRun{})
		if err != nil || !reached {
			t.Fatalf("the architect reach over the carried root = %t, %v, want the root inside it: the quiet above must be the arm's own reading", reached, err)
		}
	})
}

func TestTheGateArchitectWakeReadsTheLaterOfTheAdmissionAndTheEntryRaised(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	registerController(t, pool)
	admission := quiet(t, 1)
	reports := recordStallReports(t, pool, admission)
	const root = "LEGION-828"
	fixture := architectWakeRoot(root)
	fixture.admittedAt = fixedNow.Add(-6 * time.Hour)
	fixture.raisedAt, fixture.queuedAt = fixedNow.Add(-insideTheGate), fixedNow.Add(-insideTheGate)
	seedArchitectWakeRoot(t, pool, fixture)

	applySweep(t, pool, admission, "answered-1")
	reports.assert(root, nil, "the resumed entry is inside its own bound even though the slot is older")

	putArchitectRow(t, pool, root, seededEntry, fixedNow.Add(-pastTheGate))

	applySweep(t, pool, admission, "answered-2")
	applySweep(t, pool, admission, "answered-3")
	reports.assert(root, []record.ArchitectStallArm{record.ArchitectSlowBeforeGate},
		"the root has now stood its own 90 minutes since the work came back to it, and the wake is told once")
}

func TestArchitectHandshakeStallOpensTheEntrySweepGateOnceToLog(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	registerController(t, pool)
	admission := quiet(t, 2)
	reports := recordStallReports(t, pool, admission)
	const stalled, moving = "LEGION-840", "LEGION-841"
	fixture := architectWakeRoot(stalled)
	fixture.queuedAt, fixture.confirmed = fixedNow.Add(-pastTheHandshake), false
	seedArchitectWakeRoot(t, pool, fixture)
	seedArchitectWakeRoot(t, pool, architectWakeRoot(moving))

	if !entrySweepGateOpens(t, pool, admission) {
		t.Fatalf("the sweep did not open to log %s's stall", stalled)
	}
	applySweep(t, pool, admission, "gate-1")
	reports.assert(stalled, []record.ArchitectStallArm{record.ArchitectTookNothing}, "the sweep reports the stall")
	reports.assert(moving, nil, "the architect took its task")
	if entrySweepGateOpens(t, pool, admission) {
		t.Fatalf("the gate after the wake of %s was told answers yes: the sweep would apply a fact a minute for a stall already told", stalled)
	}
}

func TestRegisteringAControllerDoesNotReopenAReportedStall(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	var logged bytes.Buffer
	admission := newAdmission(t, 1, slog.New(slog.NewJSONHandler(&logged, nil)))
	const root = "LEGION-842"
	fixture := architectWakeRoot(root)
	fixture.queuedAt, fixture.confirmed = fixedNow.Add(-pastTheHandshake), false
	seedArchitectWakeRoot(t, pool, fixture)

	if !entrySweepGateOpens(t, pool, admission) {
		t.Fatal("the sweep owes a stall log even without a controller")
	}
	applySweep(t, pool, admission, "unregistered-1")
	applySweep(t, pool, admission, "unregistered-2")
	if entrySweepGateOpens(t, pool, admission) {
		t.Fatal("the logged stall no longer justifies a sweep with no controller registered")
	}
	if reasons := architectWakes(t, pool, root); len(reasons) != 0 {
		t.Fatalf("the architect wakes of %s = %q, want none: no controller is registered to read one", root, reasons)
	}
	if marks := architectWakeMarks(t, pool, root, architectWakeGeneration); len(marks) != 0 {
		t.Fatalf("the arms %s is marked told for = %v, want none: a mark written while no controller ran would keep the arm "+
			"from being told in this run", root, marks)
	}
	if arms := architectStallArmsOf(t, pool, admission, root); !slices.Equal(arms, []record.ArchitectStallArm{record.ArchitectTookNothing}) {
		t.Fatalf("the state's reading of %s names %v while no controller is registered, want the arm that holds: the reading "+
			"tells nobody, and names an arm whether or not anybody was told", root, arms)
	}

	registerController(t, pool)
	if entrySweepGateOpens(t, pool, admission) {
		t.Fatal("registering a controller reopened the reported stall")
	}
	applySweep(t, pool, admission, "registered-1")
	applySweep(t, pool, admission, "registered-2")
	assertStallLog(t, &logged, root, "architect-took-nothing", 1)
	assertNoStallPost(t, pool, root)
	if wakes := architectWakes(t, pool, root); len(wakes) != 0 {
		t.Fatalf("registering a controller sent an old stall to it: %v", wakes)
	}
	if entrySweepGateOpens(t, pool, admission) {
		t.Fatalf("the gate after the wake of %s was told answers yes: the sweep would apply a fact a minute for a stall already told", root)
	}
}

func entrySweepGateOpens(t *testing.T, pool *pgxpool.Pool, admission *Admission) bool {
	t.Helper()
	ctx := context.Background()
	var owed bool
	if err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		owed, err = admission.OwesEntryWork(ctx, tx)
		return err
	}); err != nil {
		t.Fatalf("ask the entry sweep's gate: %v", err)
	}
	return owed
}

func architectStallArmsOf(t *testing.T, pool *pgxpool.Pool, admission *Admission, root string) []record.ArchitectStallArm {
	t.Helper()
	ctx := context.Background()
	var arms []record.ArchitectStallArm
	if err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		held, err := admission.ArchitectStallArms(ctx, tx)
		arms = held[root]
		return err
	}); err != nil {
		t.Fatalf("read the architect-stalled arms of %s: %v", root, err)
	}
	return arms
}
