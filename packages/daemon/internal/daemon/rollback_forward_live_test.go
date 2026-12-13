//go:build e2e

// The runs of the rollback proof that a build of this change makes, before and after the release
// before it runs on the same database (rollback_live_test.go, which says how
// scripts/e2e/rollback-notices.sh drives them).
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The files the wrapper names: where the precondition read writes the project's unresolved
// attempts, one line each, and where the drain keeps what the roll-forward compares.
const (
	rollbackPreconditionEnv = "LEGION_E2E_ROLLBACK_PRECONDITION"
	rollbackSnapshotEnv     = "LEGION_E2E_ROLLBACK_SNAPSHOT"
)

// rollbackLaunches is how many launches the seed writes of each claim after its first, each of
// which moves its generation and mints a new boot token.
const rollbackLaunches = 2

// rollbackSeedAt is the moment every seeded fact is dated from.
var rollbackSeedAt = time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

// rollbackAttemptKinds names the attempt the seed leaves on each claim of the root, by its role:
// the shapes the wrapper's precondition must read (pending, queued, reserved) and the terminal
// shapes it must not (canceled by a failed claim, completed).
var rollbackAttemptKinds = map[claim.Role]string{
	claim.RoleImplementer: "pending",
	claim.RolePlanner:     "queued",
	claim.RoleArchitect:   "reserved",
	claim.RoleTester:      "canceled",
	claim.RoleReviewer:    "completed",
}

// rollbackSnapshot is what the drain leaves for the roll-forward to compare: each claim's attempt
// as its row stands, its committed allowance pair and its reach record.
type rollbackSnapshot struct {
	Attempts   map[claim.Token]rollbackAttemptRow `json:"attempts"`
	Allowances map[claim.Token]rollbackAllowance  `json:"allowances"`
	Reach      map[claim.Token]supervise.Reach    `json:"reach"`
}

type rollbackAttemptRow struct {
	ID               string `json:"id"`
	Phase            string `json:"phase"`
	Continuation     string `json:"continuation"`
	DispatchSequence int64  `json:"dispatchSequence"`
}

type rollbackAllowance struct {
	At         time.Time `json:"at"`
	Generation uint64    `json:"generation"`
}

// rollbackLocator is the process a seeded launch records: the tmux runtime's locator shape.
func rollbackLocator(token claim.Token, generation uint64) *runtime.Locator {
	return &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token,
		Incarnation: fmt.Sprintf("%d:%d", 41000+generation, 900000+generation),
		Tmux:        &runtime.TmuxLocator{Window: "@1", Pane: fmt.Sprintf("%%%d", generation)}}
}

// readClaim is token's claim as the store holds it, failing the test where it holds none.
func (p *rollbackProof) readClaim(token claim.Token) supervise.Claim {
	p.t.Helper()
	held, found, err := p.st.ReadClaim(context.Background(), token)
	if err != nil || !found {
		p.t.Fatalf("read claim %s: found %t, %v", token, found, err)
	}
	return held
}

// attemptRows is every relaunch attempt row of the project, by its claim.
func (p *rollbackProof) attemptRows() map[claim.Token]rollbackAttemptRow {
	p.t.Helper()
	rows, err := p.st.Pool().Query(context.Background(), `select claim_token, attempt_id, phase, continuation, dispatch_sequence
		from claim_relaunch_attempts where project = $1 order by claim_token`, p.project)
	if err != nil {
		p.t.Fatalf("read the relaunch attempts: %v", err)
	}
	defer rows.Close()
	attempts := map[claim.Token]rollbackAttemptRow{}
	for rows.Next() {
		var token string
		var row rollbackAttemptRow
		if err := rows.Scan(&token, &row.ID, &row.Phase, &row.Continuation, &row.DispatchSequence); err != nil {
			p.t.Fatalf("read the relaunch attempts: %v", err)
		}
		attempts[claim.Token(token)] = row
	}
	if err := rows.Err(); err != nil {
		p.t.Fatalf("read the relaunch attempts: %v", err)
	}
	return attempts
}

// seedAttempt leaves the attempt kind names on c, through the store's own attempt transactions
// and claim writes, and answers the claim as it then stands.
func (p *rollbackProof) seedAttempt(c supervise.Claim, kind string, at time.Time) supervise.Claim {
	p.t.Helper()
	ctx := context.Background()
	id := "rollback-" + kind + "-" + randomSuffix(p.t)[:6]
	plan, err := runtime.NewRelaunchStopPlan(runtime.RelaunchStopPlanData{AttemptID: id, Target: *c.Locator, Role: c.Role,
		Generation: c.Generation, Backend: runtime.BackendOmp, StopGrace: 10 * time.Second, TmuxServer: "/state/tmux.sock"})
	if err != nil {
		p.t.Fatalf("plan the %s attempt of %s: %v", kind, c.Token, err)
	}
	attempt, err := supervise.NewRelaunchAttempt(id, c, plan, "Envoy cannot reach the session", at)
	if err != nil {
		p.t.Fatalf("the %s attempt of %s: %v", kind, c.Token, err)
	}
	confirmed := func(what string, w supervise.AttemptWrite, err error) supervise.AttemptWrite {
		p.t.Helper()
		if err != nil || !w.Confirmed() {
			p.t.Fatalf("%s the %s attempt of %s = %+v, %v", what, kind, c.Token, w, err)
		}
		return w
	}
	w, err := p.st.BeginRelaunchAttempt(ctx, c, attempt)
	w = confirmed("begin", w, err)
	w, err = p.st.DispatchRelaunchAttempt(ctx, c.Token, id, "dispatch-"+id, w.Attempt.Plan)
	w = confirmed("dispatch", w, err)
	if kind == "pending" {
		return p.readClaim(c.Token)
	}
	ended := c
	ended.State, ended.Locator, ended.ProcessBackend = supervise.StateLaunching, nil, supervise.ProcessBackend{}
	w, err = p.st.SettleRelaunchAttempt(ctx, c.Token, id, supervise.EndedRelaunch{Expected: supervise.RelaunchStandingOf(c),
		Observation: runtime.Observation{Locator: *c.Locator, Kind: runtime.Gone, At: at.Add(time.Minute)}, Next: ended, Continue: true, At: at.Add(time.Minute)})
	w = confirmed("end", w, err)
	settled := *w.Claim
	switch kind {
	case "queued":
		return settled
	case "canceled":
		settled.State = supervise.StateFailed
		if err := p.st.PutClaim(ctx, settled); err != nil {
			p.t.Fatalf("fail %s over its queued continuation: %v", c.Token, err)
		}
		return p.readClaim(c.Token)
	}
	reserved := settled
	reserved.Generation++
	reserved.BootTokenHash = supervise.HashBootToken(fmt.Sprintf("%s-%d", c.Token, reserved.Generation))
	w, err = p.st.SettleRelaunchAttempt(ctx, c.Token, id, supervise.ReservedRelaunch{Expected: supervise.RelaunchStandingOf(settled),
		Next: reserved, Generation: reserved.Generation, At: at.Add(2 * time.Minute)})
	w = confirmed("reserve", w, err)
	if kind == "reserved" {
		return *w.Claim
	}
	started := *w.Claim
	started.Locator = rollbackLocator(c.Token, started.Generation)
	started.ProcessBackend = supervise.ProcessBackend{Backend: runtime.BackendOmp, Generation: started.Generation, Incarnation: started.Locator.Incarnation}
	started.State = supervise.StateRegistered
	started.ContinuedFence = &supervise.ContinuedFence{AttemptID: id, ReservationGeneration: started.Generation,
		SuccessorGeneration: started.Generation, SuccessorIncarnation: started.Locator.Incarnation}
	if err := p.st.PutClaim(ctx, started); err != nil {
		p.t.Fatalf("start the reserved continuation of %s: %v", c.Token, err)
	}
	return p.readClaim(c.Token)
}

// The seed: a daemon of this change's release migrates the database the release before recorded
// and ran on, reads back each claim it recorded, launches each twice more, and writes every fact
// this change adds with something in it: reach records, a committed relaunch allowance, an activity
// report, process provenance, a role message held for a session with its stored copy, and a relaunch
// attempt of each shape. It queues a canary tick for the release before to deliver.
func TestARollbackSeedIsWrittenByTheNewerReleaseLive(t *testing.T) {
	p := newRollbackProof(t)
	ctx := context.Background()
	p.step("this release migrates the database the release before recorded", func() {
		before, err := p.st.SchemaVersion(ctx)
		if err != nil {
			t.Fatalf("read the schema version: %v", err)
		}
		applied, err := p.st.Migrate(ctx)
		if err != nil {
			t.Fatalf("migrate: %v", err)
		}
		version, err := p.st.SchemaVersion(ctx)
		if err != nil {
			t.Fatalf("read the schema version: %v", err)
		}
		p.note("from version %d, applied %d migrations; the schema is at version %d", before, applied, version)
		if applied == 0 {
			t.Fatalf("this release applied no migration over the release before's database")
		}
	})
	claims := map[claim.Token]supervise.Claim{}
	p.step("it reads back each claim the release before recorded, with no reach record", func() {
		for _, c := range rollbackClaims {
			token := p.token(c)
			held := p.readClaim(token)
			if held.Reach != (supervise.Reach{}) {
				t.Fatalf("%s reads back with the reach record %+v, want none", token, held.Reach)
			}
			claims[token] = held
			p.note("%s: %s at generation %d", token, held.State, held.Generation)
		}
	})
	p.step("two launches of each claim, each running claim with its process and its provenance", func() {
		for _, c := range rollbackClaims {
			launched := claims[p.token(c)]
			if !c.child && c.role == claim.RoleReviewer {
				launched.State = supervise.StateReady
				launched.Session, launched.SessionFile = "ses-"+string(launched.Token), "/sessions/"+string(launched.Token)+".jsonl"
			}
			for range rollbackLaunches {
				launched.Generation++
				launched.BootTokenHash = supervise.HashBootToken(fmt.Sprintf("%s-%d", launched.Token, launched.Generation))
				if _, attempted := rollbackAttemptKinds[c.role]; attempted && !c.child {
					launched.Locator = rollbackLocator(launched.Token, launched.Generation)
					launched.ProcessBackend = supervise.ProcessBackend{Backend: runtime.BackendOmp,
						Generation: launched.Generation, Incarnation: launched.Locator.Incarnation}
				}
				if !c.child && c.role == claim.RoleImplementer {
					launched.LastRelaunch, launched.LastRelaunchGeneration = rollbackSeedAt.Add(-25*time.Minute), launched.Generation
				}
				if err := p.st.PutClaim(ctx, launched); err != nil {
					t.Fatalf("launch %s at generation %d: %v", launched.Token, launched.Generation, err)
				}
			}
			claims[launched.Token] = p.readClaim(launched.Token)
			held := claims[launched.Token]
			p.note("%s: %s at generation %d, provenance %+v, allowance %s/%d", held.Token, held.State, held.Generation,
				held.ProcessBackend, clockAt(held.LastRelaunch), held.LastRelaunchGeneration)
		}
	})
	p.step("reach records and an activity report", func() {
		for _, c := range rollbackClaims {
			if c.child {
				continue
			}
			held := claims[p.token(c)]
			reach := supervise.Reach{Session: held.Session, FirstReady: rollbackSeedAt.Add(-time.Hour), Since: rollbackSeedAt.Add(-30 * time.Minute),
				LastSeen: rollbackSeedAt.Add(-50 * time.Minute)}
			if c.role == claim.RoleImplementer {
				reach.Relaunched, reach.RelaunchedAt = true, held.LastRelaunch
			}
			if known, err := p.st.PutClaimReach(ctx, held.Token, reach); err != nil || !known {
				t.Fatalf("write the reach record of %s: known %t, %v", held.Token, known, err)
			}
		}
		merger := claims[p.token(rollbackClaim{false, claim.RoleMerger, supervise.StateLaunching})]
		report := claim.SessionActivity{At: rollbackSeedAt.Add(-5 * time.Minute), BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}}}
		if stored, err := p.st.PutClaimActivity(ctx, merger.Token, merger.Generation, report, rollbackSeedAt); err != nil || !stored {
			t.Fatalf("write the activity report of %s: stored %t, %v", merger.Token, stored, err)
		}
		activity, found, err := p.st.ClaimActivity(ctx, merger.Token, merger.Generation)
		p.note("%s's activity report: %+v (found %t, %v)", merger.Token, activity, found, err)
	})
	p.step("a relaunch attempt of each shape", func() {
		for _, c := range rollbackClaims {
			kind, attempted := rollbackAttemptKinds[c.role]
			if !attempted || c.child {
				continue
			}
			held := p.seedAttempt(claims[p.token(c)], kind, rollbackSeedAt.Add(-20*time.Minute))
			p.note("%s: %s attempt %+v, the claim %s at generation %d", held.Token, kind, p.attemptRows()[held.Token], held.State, held.Generation)
		}
		if got := len(p.attemptRows()); got != len(rollbackAttemptKinds) {
			t.Fatalf("the project holds %d relaunch attempt rows, want %d", got, len(rollbackAttemptKinds))
		}
	})
	p.step("a role message held for its session with its stored copy, and a canary tick", func() {
		implementer := p.token(rollbackClaim{false, claim.RoleImplementer, supervise.StateWorking})
		held, err := record.NewOutboxRow(p.root(), record.RoleMessage{Role: string(implementer), Body: rollbackHeldMessage}, time.Now().UTC())
		if err != nil {
			t.Fatalf("build the held role message: %v", err)
		}
		tick, err := record.NewOutboxRow(p.cfg.Project, record.ControllerNotice{Kind: record.TickNotice}, time.Now().UTC())
		if err != nil {
			t.Fatalf("build the canary tick: %v", err)
		}
		session := "ses-" + string(implementer)
		if err := store.Transact(ctx, p.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if err := p.records.Enqueue(ctx, tx, held); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `update outbox set held_at = $2, held_session = $3, held_step = $4::jsonb,
				stored_for = $3, stored_generation = $5 where issue = $1 and payload->>'body' = $6`,
				p.root(), rollbackSeedAt.Add(-10*time.Minute), session, `{"task":"seeded","kind":"delivery","position":1,"phase":"implementing"}`,
				int64(p.readClaim(implementer).Generation), rollbackHeldMessage); err != nil {
				return err
			}
			return p.records.Enqueue(ctx, tx, tick)
		}); err != nil {
			t.Fatalf("queue the held role message and the canary tick: %v", err)
		}
		for _, row := range p.rows([]string{rollbackCanaryKind, rollbackHeldMessage}) {
			p.note("row %d: kind %s, notice %s", row.id, row.kind, row.noticeKind)
		}
	})
}

// The precondition read, which the wrapper runs once this release is halted and before it would
// start the release before: every attempt of the project that is still pending or owns a queued
// or reserved continuation, one line each in the file the wrapper names.
func TestTheRollbackPreconditionReadsTheProjectsUnresolvedAttemptsLive(t *testing.T) {
	p := newRollbackProof(t)
	path := os.Getenv(rollbackPreconditionEnv)
	if path == "" {
		t.Fatalf("%s names no file for the precondition's answer; scripts/e2e/rollback-notices.sh sets it", rollbackPreconditionEnv)
	}
	p.step("the project's unresolved relaunch attempts", func() {
		unresolved, err := p.st.UnresolvedRelaunchAttempts(context.Background(), p.project)
		if err != nil {
			t.Fatalf("the precondition read: %v", err)
		}
		var lines []string
		for _, a := range unresolved {
			lines = append(lines, fmt.Sprintf("%s %s %s", a.Target.Claim, a.Phase, a.Continuation.State))
		}
		sort.Strings(lines)
		for _, line := range lines {
			p.note("unresolved: %s", line)
		}
		body := strings.Join(lines, "\n")
		if body != "" {
			body += "\n"
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatalf("write the precondition's answer: %v", err)
		}
	})
}

// The drain: this release starts on the database, settles and drains the attempts the seed left,
// begins no new one, and is halted. What it leaves is kept for the roll-forward to compare.
func TestTheNewerReleaseDrainsItsRelaunchAttemptsLive(t *testing.T) {
	p := newRollbackProof(t)
	ctx := context.Background()
	snapshotPath := os.Getenv(rollbackSnapshotEnv)
	if snapshotPath == "" {
		t.Fatalf("%s names no file for the drain's snapshot; scripts/e2e/rollback-notices.sh sets it", rollbackSnapshotEnv)
	}
	p.step("this release settles and drains every unresolved attempt", func() {
		p.rt.ScriptContinueRelaunchStop(fake.ContinueResult{Kind: runtime.RelaunchStopEnded}, fake.ContinueResult{Kind: runtime.RelaunchStopEnded},
			fake.ContinueResult{Kind: runtime.RelaunchStopEnded})
		p.boot()
		var unresolved []supervise.RelaunchAttempt
		if !testwait.Holds(10*time.Minute, 2*time.Second, func() bool {
			var err error
			unresolved, err = p.st.UnresolvedRelaunchAttempts(ctx, p.project)
			return err == nil && len(unresolved) == 0
		}) {
			t.Fatalf("attempts still unresolved after 10 minutes: %+v", unresolved)
		}
		if begun := p.rt.CallsOf("PrepareRelaunchStop"); len(begun) != 0 {
			t.Fatalf("the drain began %d new attempts: %+v", len(begun), begun)
		}
		for token, row := range p.attemptRows() {
			p.note("%s: %+v", token, row)
		}
	})
	p.step("it is halted, and what it left is kept", func() {
		p.d.stop()
		snapshot := rollbackSnapshot{Attempts: p.attemptRows(), Allowances: map[claim.Token]rollbackAllowance{}, Reach: map[claim.Token]supervise.Reach{}}
		for _, c := range rollbackClaims {
			held := p.readClaim(p.token(c))
			snapshot.Allowances[held.Token] = rollbackAllowance{At: held.LastRelaunch, Generation: held.LastRelaunchGeneration}
			reach, err := p.st.ClaimReach(ctx, held.Token)
			if err != nil {
				t.Fatalf("read the reach record of %s: %v", held.Token, err)
			}
			snapshot.Reach[held.Token] = reach
		}
		encoded, err := json.MarshalIndent(snapshot, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(snapshotPath, encoded, 0o600); err != nil {
			t.Fatalf("write the drain's snapshot: %v", err)
		}
	})
}

// The activity rollback: the statement the activity-date migration's header names for a
// rollback, read from that file and run while every daemon is halted, puts each launch's session
// time back in the column the release before orders reports by.
func TestTheActivityRollbackStatementRestoresTheSessionOrderLive(t *testing.T) {
	p := newRollbackProof(t)
	ctx := context.Background()
	merger := p.token(rollbackClaim{false, claim.RoleMerger, supervise.StateLaunching})
	sentAt := time.Now().UTC().Add(-5 * time.Minute).Truncate(time.Microsecond)
	p.step("a report from a session clock behind the daemon", func() {
		held := p.readClaim(merger)
		report := claim.SessionActivity{At: sentAt, BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}}}
		if stored, err := p.st.PutClaimActivity(ctx, merger, held.Generation, report, time.Now().UTC()); err != nil || !stored {
			t.Fatalf("write the activity report of %s: stored %t, %v", merger, stored, err)
		}
	})
	p.step("the documented statement runs", func() {
		statement := activityRollbackStatement(t)
		p.note("the statement: %s", statement)
		if _, err := p.st.Pool().Exec(ctx, statement); err != nil {
			t.Fatalf("run the activity rollback statement: %v", err)
		}
	})
	p.step("the release before's ordering column holds the session's time", func() {
		var activityAt time.Time
		if err := p.st.Pool().QueryRow(ctx, "select activity_at from claims where token = $1", string(merger)).Scan(&activityAt); err != nil {
			t.Fatalf("read the activity of %s: %v", merger, err)
		}
		if !activityAt.Equal(sentAt) {
			t.Fatalf("%s's activity_at is %s after the statement, want the session's %s", merger, activityAt, sentAt)
		}
	})
}

// activityRollbackStatement is the SQL paragraph the activity-date migration's header names for a
// rollback: its comment lines after the paragraph that says to run it, up to the first statement.
func activityRollbackStatement(t *testing.T) string {
	t.Helper()
	path := filepath.Join(proofCheckoutRoot(t), "packages", "daemon", "internal", "store", "migrations", "20261213214850_claim_activity_sent_at.up.sql")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var paragraphs [][]string
	var current []string
	for _, line := range strings.Split(string(data), "\n") {
		text, comment := strings.CutPrefix(line, "--")
		if !comment {
			break
		}
		text = strings.TrimSpace(text)
		if text == "" {
			paragraphs, current = append(paragraphs, current), nil
			continue
		}
		current = append(current, text)
	}
	paragraphs = append(paragraphs, current)
	last := strings.Join(paragraphs[len(paragraphs)-1], " ")
	if !strings.HasSuffix(last, ";") {
		t.Fatalf("%s's header ends with no SQL way back: %q", path, last)
	}
	return last
}

// The roll-forward: once the release before has run on the drained database and stopped, a daemon
// of this change's release starts on it again. Every attempt row and reach record the drain left is
// still there; no stale process provenance describes another launch; the daemon begins no attempt,
// queues no continuation again and moves no allowance; and its log names no decode failure.
func TestARolledForwardDaemonDeliversTheNoticesTheRollbackLeftLive(t *testing.T) {
	p := newRollbackProof(t)
	ctx := context.Background()
	var snapshot rollbackSnapshot
	p.step("the drain's rows and records are retained across the release before", func() {
		data, err := os.ReadFile(os.Getenv(rollbackSnapshotEnv))
		if err != nil {
			t.Fatalf("read the drain's snapshot from %s: %v", rollbackSnapshotEnv, err)
		}
		if err := json.Unmarshal(data, &snapshot); err != nil {
			t.Fatalf("decode the drain's snapshot: %v", err)
		}
		p.compareWithDrain(snapshot, "after the release before")
	})
	p.step("this release's daemon starts on the same database, begins no attempt and moves no allowance", func() {
		p.boot()
		time.Sleep(3 * liveSettle)
		if begun := p.rt.CallsOf("PrepareRelaunchStop"); len(begun) != 0 {
			t.Errorf("the roll-forward began %d attempts: %+v", len(begun), begun)
		}
		p.compareWithDrain(snapshot, "after the roll-forward")
		if unresolved, err := p.st.UnresolvedRelaunchAttempts(ctx, p.project); err != nil || len(unresolved) != 0 {
			t.Errorf("the roll-forward reads unresolved attempts %+v, %v; want none", unresolved, err)
		}
	})
	p.step("no process provenance describes a launch other than the claim's own", func() {
		for _, c := range rollbackClaims {
			held := p.readClaim(p.token(c))
			if held.ProcessBackend != (supervise.ProcessBackend{}) &&
				(held.ProcessBackend.Generation != held.Generation || held.Locator == nil || held.ProcessBackend.Incarnation != held.Locator.Incarnation) {
				t.Errorf("%s at generation %d keeps the provenance %+v of another launch", held.Token, held.Generation, held.ProcessBackend)
			}
		}
	})
	p.step("its log names no decode failure", func() { p.noDecodeFailure() })
	p.step("the claims of each state", func() {
		p.d.state()
		p.noteClaims()
	})
	p.step("it stops", func() { p.d.stop() })
}

// compareWithDrain holds every attempt row, allowance pair and reach record to what the drain left.
func (p *rollbackProof) compareWithDrain(snapshot rollbackSnapshot, when string) {
	p.t.Helper()
	ctx := context.Background()
	attempts := p.attemptRows()
	if len(attempts) != len(snapshot.Attempts) {
		p.t.Errorf("%s the project holds %d attempt rows, the drain left %d", when, len(attempts), len(snapshot.Attempts))
	}
	for token, row := range snapshot.Attempts {
		if attempts[token] != row {
			p.t.Errorf("%s %s's attempt is %+v, the drain left %+v", when, token, attempts[token], row)
		}
	}
	for token, allowance := range snapshot.Allowances {
		held := p.readClaim(token)
		if !held.LastRelaunch.Equal(allowance.At) || held.LastRelaunchGeneration != allowance.Generation {
			p.t.Errorf("%s %s's allowance is %s/%d, the drain left %s/%d", when, token, clockAt(held.LastRelaunch), held.LastRelaunchGeneration,
				clockAt(allowance.At), allowance.Generation)
		}
	}
	for token, reach := range snapshot.Reach {
		got, err := p.st.ClaimReach(ctx, token)
		if err != nil {
			p.t.Fatalf("read the reach record of %s: %v", token, err)
		}
		if !reflectReach(got, reach) {
			p.t.Errorf("%s %s's reach record is %+v, the drain left %+v", when, token, got, reach)
		}
	}
	p.note("%s: %d attempt rows, %d allowances and %d reach records as the drain left them", when, len(attempts), len(snapshot.Allowances), len(snapshot.Reach))
}

// reflectReach compares two reach records by their instants, which a JSON round trip keeps but
// whose locations it does not.
func reflectReach(a, b supervise.Reach) bool {
	return a.Session == b.Session && a.FirstReady.Equal(b.FirstReady) && a.Since.Equal(b.Since) && a.LastSeen.Equal(b.LastSeen) &&
		a.RefusedAt.Equal(b.RefusedAt) && a.SuspensionHeldAt.Equal(b.SuspensionHeldAt) && a.Relaunched == b.Relaunched &&
		a.RelaunchedAt.Equal(b.RelaunchedAt)
}
