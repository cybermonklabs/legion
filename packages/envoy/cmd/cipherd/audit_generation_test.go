package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// rotationRun is one run of the binary's audit-generation rotate: its exit and what it wrote.
type rotationRun struct {
	exit           int
	stdout, stderr string
}

// rotate runs binary's audit-generation rotate with args after the subcommand's two words, on
// databaseURL and with only the database setting a serving broker could not start on.
func rotate(t *testing.T, binary, databaseURL string, args ...string) rotationRun {
	t.Helper()
	run := runRotation(t, migrationCommand(t, binary, databaseURL, append([]string{auditGenerationCommand, auditGenerationRotateCommand}, args...)...))
	t.Logf("audit-generation rotate %s exited %d; stdout %q; stderr %q", strings.Join(args, " "), run.exit, run.stdout, run.stderr)
	return run
}

// runRotation runs cmd to its end and answers its exit and output.
func runRotation(t *testing.T, cmd *exec.Cmd) rotationRun {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	return rotationRun{exit: exitCodeOf(t, cmd.Run()), stdout: stdout.String(), stderr: stderr.String()}
}

// refused fails t unless run exited want with nothing on standard output and one line on standard
// error.
func (run rotationRun) refused(t *testing.T, what string, want int) {
	t.Helper()
	if run.exit != want || run.stdout != "" || strings.Count(run.stderr, "\n") != 1 || !strings.HasSuffix(run.stderr, "\n") {
		t.Errorf("%s exited %d with stdout %q and stderr %q; want exit %d, no output and one line naming why", what, run.exit, run.stdout, run.stderr, want)
	}
}

// rotated fails t unless run exited 0 with one JSON line saying result, generation and
// predecessor, and nothing on standard error.
func (run rotationRun) rotated(t *testing.T, what string, result store.RotationResult, generation, predecessor uuid.UUID) {
	t.Helper()
	want, _ := json.Marshal(rotationLine{Result: result, Generation: generation.String(), Predecessor: predecessor.String()})
	if run.exit != exitRotated || run.stdout != string(want)+"\n" || run.stderr != "" {
		t.Errorf("%s exited %d with stdout %q and stderr %q; want exit 0 and the one line %s", what, run.exit, run.stdout, run.stderr, want)
	}
}

// TestTheRotationExitsTellTheCallerWhatChanged drives each exit of the binary's
// `audit-generation rotate` against a real database, with only BROKER_DATABASE_URL set beside
// serving settings no broker could start on: 2 for every malformed use and a missing database
// setting, 1 for a database it cannot reach, 4 for the initial generation and, after a rotation,
// for a predecessor, 0 for a rotation and for its retry (already-active), 3 for a fence another
// writer holds past the five-second lock_timeout, and 5 for a COMMIT whose answer the command
// never got, twice. Each time the rotation's backend waits at its COMMIT on a test-held lock,
// through a deferred constraint trigger the test installs on its own database. First that backend
// is terminated there, so the COMMIT never applies: a retry of the same UUID rotates, and a
// second retry answers already-active. Then a rotation runs through the PostgreSQL wire relay
// (pgrelay), which is armed to lose that backend's COMMIT answer before the test lets the COMMIT
// go on: the server applies it, the command reads no answer and exits 5, the registry names the
// UUID, and a retry of the same UUID answers already-active. Every refusal leaves the generations
// as they were.
func TestTheRotationExitsTellTheCallerWhatChanged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	binary := buildBroker(t)
	databaseURL := storetest.URL(t)
	migrationURL := storetest.MigrationURL(t, databaseURL)
	st, err := store.Open(ctx, storetest.AdminURL(t, databaseURL))
	if err != nil {
		t.Fatal(err)
	}
	// A cleanup, not a defer: Close waits for every checked-out connection, so it must run after
	// the cleanups that roll back the held writer and holders, also when a Fatal ends the test.
	t.Cleanup(st.Close)
	generations := func() string {
		t.Helper()
		var state string
		if err := st.Pool.QueryRow(ctx, `select r.active::text || ' ' || r.rotation::text || ' ' ||
				(select string_agg(g.id::text || ':' || g.state, ',' order by g.created_at, g.id) from audit_generations g) || ' ' ||
				(select count(*)::text from audit_export_cursor)
			from audit_generation_registry r`).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	var initial uuid.UUID
	if err := st.Pool.QueryRow(ctx, `select active from audit_generation_registry`).Scan(&initial); err != nil {
		t.Fatal(err)
	}
	first, second := uuid.New(), uuid.New()

	start := generations()
	for _, args := range [][]string{{}, {first.String(), "extra"}, {"not-a-uuid"}, {uuid.Nil.String()}} {
		rotate(t, binary, databaseURL, args...).refused(t, "rotate "+strings.Join(args, " "), exitRotationUsage)
	}
	for _, args := range [][]string{{auditGenerationCommand}, {auditGenerationCommand, "seal", first.String()}} {
		runRotation(t, migrationCommand(t, binary, databaseURL, args...)).refused(t, strings.Join(args, " "), exitRotationUsage)
	}
	rotate(t, binary, "", first.String()).refused(t, "rotate with no BROKER_DATABASE_URL", exitRotationUsage)
	rotate(t, binary, "postgres://broker@127.0.0.1:1/broker?sslmode=disable&connect_timeout=5", first.String()).
		refused(t, "rotate against a database it cannot reach", exitRotationFailed)
	restricted := rotate(t, binary, databaseURL, first.String())
	restricted.refused(t, "rotate as the serving LOGIN", exitRotationFailed)
	if !strings.Contains(restricted.stderr, "cipher migration bootstrap required:") || !strings.Contains(restricted.stderr, "cannot SET ROLE cipher_migrate") {
		t.Errorf("serving LOGIN rotation did not refuse prepared migration authority: %s", restricted.stderr)
	}
	rotate(t, binary, migrationURL, initial.String()).refused(t, "rotate to the initial generation", exitRotationNotFresh)
	if after := generations(); after != start {
		t.Fatalf("the refused runs changed the generations from %s to %s", start, after)
	}

	rotate(t, binary, migrationURL, first.String()).rotated(t, "the first rotation", store.Rotated, first, initial)
	rotate(t, binary, migrationURL, first.String()).rotated(t, "its retry", store.AlreadyActive, first, initial)
	rotate(t, binary, migrationURL, initial.String()).refused(t, "rotate to a predecessor", exitRotationNotFresh)
	rotated := generations()

	// 3: a writer holds an append, so the fence's lock wait runs out.
	writer, err := st.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Rollback(context.Background()) })
	if err := store.AppendAudit(ctx, writer, audit.TokenLogin{Actor: "launcher:held", CredentialID: "held", Service: "s", Subject: "sub",
		KeyThumbprint: "tp", Expires: time.Now().Add(time.Hour), TokenExpires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	rotate(t, binary, migrationURL, second.String()).refused(t, "rotate behind a held fence", exitRotationFenceTimeout)
	if err := writer.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if after := generations(); after != rotated {
		t.Fatalf("the timed-out rotation changed the generations from %s to %s", rotated, after)
	}

	// 5: the rotation's COMMIT waits on a lock the test holds, through a deferred trigger the
	// test installs on its own database. With no holder the trigger takes the lock and goes on.
	for _, statement := range []string{
		`create schema rotation_test; create function rotation_test.commit_waits() returns trigger language plpgsql as $$
		begin
			perform set_config('lock_timeout', '0', true);
			perform pg_advisory_xact_lock(7123005);
			return null;
		end $$`,
		`create constraint trigger rotation_commit_waits after insert on audit_generations
			deferrable initially deferred for each row execute function rotation_test.commit_waits()`,
	} {
		if _, err := st.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	// atCommit takes the lock, starts a rotation to fresh on databaseAt, and answers once that
	// rotation's backend waits behind the lock at its COMMIT: the holder, the running command and
	// its output, and the backend's pid.
	type heldRotation struct {
		holder         pgx.Tx
		cmd            *exec.Cmd
		stdout, stderr *bytes.Buffer
		backend        uint32
	}
	atCommit := func(databaseAt string, fresh uuid.UUID) heldRotation {
		t.Helper()
		holder, err := st.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { holder.Rollback(context.Background()) })
		if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(7123005)`); err != nil {
			t.Fatal(err)
		}
		held := heldRotation{holder: holder, stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}}
		held.cmd = migrationCommand(t, binary, databaseAt, auditGenerationCommand, auditGenerationRotateCommand, fresh.String())
		held.cmd.Stdout, held.cmd.Stderr = held.stdout, held.stderr
		if err := held.cmd.Start(); err != nil {
			t.Fatal(err)
		}
		held.backend = storetest.AwaitLockWaiters(t, st.Pool, holder, 1)[0]
		var query string
		if err := st.Pool.QueryRow(ctx, `select query from pg_stat_activity where pid = $1`, int32(held.backend)).Scan(&query); err != nil || !strings.EqualFold(strings.TrimSpace(query), "commit") {
			t.Fatalf("the backend waiting behind the test's lock runs %q, %v; want the rotation's COMMIT", query, err)
		}
		return held
	}
	exited := func(held heldRotation) rotationRun {
		t.Helper()
		return rotationRun{exit: exitCodeOf(t, held.cmd.Wait()), stdout: held.stdout.String(), stderr: held.stderr.String()}
	}

	// The backend is terminated at its COMMIT, which therefore never applies.
	held := atCommit(migrationURL, second)
	var terminated bool
	if err := st.Pool.QueryRow(ctx, `select pg_terminate_backend($1)`, int32(held.backend)).Scan(&terminated); err != nil || !terminated {
		t.Fatalf("terminate the rotation's backend: %t, %v", terminated, err)
	}
	cut := exited(held)
	t.Logf("the rotation whose backend was terminated at COMMIT exited %d; stderr %q", cut.exit, cut.stderr)
	cut.refused(t, "a rotation whose COMMIT got no answer", exitRotationOutcomeUnknown)
	if err := held.holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if after := generations(); after != rotated {
		t.Fatalf("the cut COMMIT, which a terminated backend never applied, changed the generations from %s to %s", rotated, after)
	}
	rotate(t, binary, migrationURL, second.String()).rotated(t, "the retry after the terminated COMMIT", store.Rotated, second, first)
	rotate(t, binary, migrationURL, second.String()).rotated(t, "its retry", store.AlreadyActive, second, first)

	// The COMMIT applies and its answer is lost on the wire: the relay is armed on the waiting
	// backend before the lock is let go.
	server, err := url.Parse(migrationURL)
	if err != nil {
		t.Fatal("the test database's URL does not parse")
	}
	relay := pgrelay.Start(t, server.Host)
	relayed, err := relay.URL(migrationURL)
	if err != nil {
		t.Fatal(err)
	}
	third := uuid.New()
	held = atCommit(relayed, third)
	lost, err := relay.Arm(held.backend, pgrelay.CommitAnswer)
	if err != nil {
		t.Fatalf("arm the relay on the rotation's backend %d: %v", held.backend, err)
	}
	if err := held.holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "the relay's cut of the rotation's COMMIT answer", lost); got.PID != held.backend || got.Kind != pgrelay.CommitAnswer || got.Dropped == 0 {
		t.Fatalf("the relay reported the cut %+v; want backend %d's COMMIT answer dropped", got, held.backend)
	}
	answerless := exited(held)
	t.Logf("the rotation whose applied COMMIT's answer the relay dropped exited %d; stdout %q; stderr %q", answerless.exit, answerless.stdout, answerless.stderr)
	answerless.refused(t, "a rotation whose applied COMMIT's answer was lost", exitRotationOutcomeUnknown)
	var active, predecessor uuid.UUID
	if err := st.Pool.QueryRow(ctx, `select r.active, g.predecessor from audit_generation_registry r join audit_generations g on g.id = r.active`).Scan(&active, &predecessor); err != nil {
		t.Fatal(err)
	}
	t.Logf("after the lost answer the registry names %s, whose predecessor is %s", active, predecessor)
	if active != third || predecessor != second {
		t.Fatalf("after the lost answer the active generation is %s after %s; want the COMMIT applied: %s after %s", active, predecessor, third, second)
	}
	rotate(t, binary, migrationURL, third.String()).rotated(t, "the retry after the lost answer", store.AlreadyActive, third, second)

	for _, statement := range []string{`drop trigger rotation_commit_waits on audit_generations`, `drop schema rotation_test cascade`} {
		if _, err := st.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
}
