package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatsstream"
)

func unauthenticatedToken(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "operator-token")
	if err := os.WriteFile(path, []byte("unused by the unauthenticated test server"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func addPurgeCopyStream(t *testing.T, js nats.JetStreamContext, denyPurge bool) {
	t.Helper()
	if _, err := js.AddStream(&nats.StreamConfig{
		Name: purgeCopyStream, Subjects: []string{purgeCopySubjects},
		Storage: nats.FileStorage, Retention: nats.LimitsPolicy, DenyDelete: true, DenyPurge: denyPurge,
	}); err != nil {
		t.Fatal(err)
	}
}

func addPurgeCopyConsumer(t *testing.T, js nats.JetStreamContext) {
	t.Helper()
	if _, err := js.AddConsumer(purgeCopyStream, &nats.ConsumerConfig{
		Durable: purgeCopyDurable, AckPolicy: nats.AckExplicitPolicy, FilterSubject: purgeCopySubjects,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTheCIPurgeCommandWritesItsGapRowBeforeItPurges(t *testing.T) {
	for _, tc := range []struct {
		name                             string
		denyPurge, denyGap               bool
		wantCode, wantGaps, wantMessages int
	}{
		{"success", false, false, 0, 1, 1},
		{"purge refused", true, false, 1, 1, 3},
		{"gap write refused", false, true, 1, 0, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := storetest.Open(t)
			_, url := testnats.Start(t)
			conn := testnats.Connect(t, url)
			defer conn.Close()
			js, err := conn.JetStream()
			if err != nil {
				t.Fatal(err)
			}
			addPurgeCopyStream(t, js, tc.denyPurge)
			addPurgeCopyConsumer(t, js)
			for range 3 {
				if _, err := js.Publish(purgeCopySubject, []byte("event")); err != nil {
					t.Fatal(err)
				}
			}
			if tc.denyGap {
				_, err = db.Pool.Exec(context.Background(), `create function reject_ci_purge_gap() returns trigger language plpgsql as $$ begin raise exception 'gap rejected'; end $$; create trigger reject_ci_purge_gap before insert on ci_event_gaps for each row execute function reject_ci_purge_gap()`)
				if err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.Pool.Exec(context.Background(), `insert into projects (key, name, default_assignee) values ('PURGE', 'PURGE', 'alice');
				insert into issues (key, project_key, number, title, status, created_by, rank)
					values ('PURGE-1', 'PURGE', 1, 'PURGE-1', 'todo', '{"kind":"system","id":"test"}', 'PURGE-1');
				insert into pull_request_heads (repo, number, head_sha, state, issue_key)
					values ('o/r', 1, repeat('ab', 20), 'open', 'PURGE-1');
				delete from check_states_owed`); err != nil {
				t.Fatal(err)
			}
			env := envGetter(map[string]string{"DATABASE_URL": db.Pool.Config().ConnString(), "NATS_URLS": url, "XDG_CONFIG_HOME": t.TempDir()})
			var out, errOut bytes.Buffer
			code := runSubcommand(context.Background(), []string{"ci-purge", "--seq", "3", "--token-file", unauthenticatedToken(t)}, env, &out, &errOut)
			if code != tc.wantCode {
				t.Fatalf("code %d, stdout %s, stderr %s; want %d", code, &out, &errOut, tc.wantCode)
			}
			var gaps int
			if err := db.Pool.QueryRow(context.Background(), `select count(*) from ci_event_gaps`).Scan(&gaps); err != nil {
				t.Fatal(err)
			}
			if gaps != tc.wantGaps {
				t.Fatalf("gap rows %d, want %d", gaps, tc.wantGaps)
			}
			if gaps > 0 {
				var first, last int64
				if err := db.Pool.QueryRow(context.Background(), `select first_seq, last_seq from ci_event_gaps`).Scan(&first, &last); err != nil {
					t.Fatal(err)
				}
				if first != 1 || last != 2 {
					t.Fatalf("gap %d..%d, want 1..2", first, last)
				}
			}
			var marks int
			if err := db.Pool.QueryRow(context.Background(), `select count(*) from check_states_owed where issue_key = 'PURGE-1'`).Scan(&marks); err != nil {
				t.Fatal(err)
			}
			if (marks > 0) != (tc.wantGaps > 0) {
				t.Fatalf("PURGE-1 holds %d marks after %d gap rows; want its open head marked owed exactly where a gap row was written", marks, gaps)
			}
			info, err := js.StreamInfo(purgeCopyStream)
			if err != nil {
				t.Fatal(err)
			}
			if info.State.Msgs != uint64(tc.wantMessages) {
				t.Fatalf("stream holds %d messages, want %d", info.State.Msgs, tc.wantMessages)
			}
		})
	}
}

func TestCIPurgeRefusesMissingConsumerAndAcceptsEmptyConsumer(t *testing.T) {
	db := storetest.Open(t)
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	addPurgeCopyStream(t, js, false)
	token := unauthenticatedToken(t)
	env := envGetter(map[string]string{"DATABASE_URL": db.Pool.Config().ConnString(), "NATS_URLS": url, "XDG_CONFIG_HOME": t.TempDir()})
	run := func() (int, string) {
		var out, errOut bytes.Buffer
		code := runSubcommand(context.Background(), []string{"ci-purge", "--all", "--token-file", token}, env, &out, &errOut)
		return code, out.String() + errOut.String()
	}
	if code, output := run(); code == 0 {
		t.Fatalf("missing consumer: code %d, %s", code, output)
	}
	if _, err := js.AddConsumer(purgeCopyStream, &nats.ConsumerConfig{
		Durable: purgeCopyDurable, AckPolicy: nats.AckExplicitPolicy, FilterSubject: "envoy.ci.copies.o.r.>",
	}); err != nil {
		t.Fatal(err)
	}
	if code, output := run(); code != 1 || !strings.Contains(output, "does not filter") {
		t.Fatalf("misconfigured consumer: code %d, %s", code, output)
	}
	if err := js.DeleteConsumer(purgeCopyStream, purgeCopyDurable); err != nil {
		t.Fatal(err)
	}
	addPurgeCopyConsumer(t, js)
	if code, output := run(); code != 0 || !strings.Contains(output, "no pending") {
		t.Fatalf("empty consumer: code %d, %s", code, output)
	}
	ack, err := js.Publish(purgeCopySubject, []byte("read before purge"))
	if err != nil {
		t.Fatal(err)
	}
	sub, err := js.PullSubscribe(purgeCopySubjects, "", nats.Bind(purgeCopyStream, purgeCopyDurable))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	ctx := testnats.Context(t)
	msgs, err := sub.Fetch(1, nats.Context(ctx))
	if err != nil || len(msgs) != 1 {
		t.Fatalf("fetch the stored copy: count=%d, err=%v", len(msgs), err)
	}
	if err := msgs[0].AckSync(nats.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	consumer, err := js.ConsumerInfo(purgeCopyStream, purgeCopyDurable, nats.Context(ctx))
	if err != nil || consumer.AckFloor.Stream != ack.Sequence {
		t.Fatalf("the durable acknowledgement floor did not reach %d: %v, err=%v", ack.Sequence, consumer, err)
	}
	if _, err := js.GetMsg(purgeCopyStream, ack.Sequence, nats.Context(ctx)); err != nil {
		t.Fatalf("the acknowledged copy should still be stored under Limits retention: %v", err)
	}
	if code, output := run(); code != 0 || !strings.Contains(output, "no pending") {
		t.Fatalf("acknowledged but still stored: code %d, %s", code, output)
	}
	var count int
	if err := db.Pool.QueryRow(context.Background(), `select count(*) from ci_event_gaps`).Scan(&count); err != nil || count != 0 {
		t.Fatal(fmt.Sprintf("gaps %d: %v", count, err))
	}
}

// envoy-dispatch ci-purge starts the process's Log before it connects to NATS (writesLines), so a
// coded answer it handles has its line: a copy stream with no dispatch-ci answers its read of
// dispatch-ci 10014, and the process writes that answer's line before it exits 1.
func TestCIPurgeWritesTheLineOfACodedAnswer(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-dispatch", serverTag)
	db := storetest.Open(t)
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = js.AddStream(&nats.StreamConfig{Name: testnatsstream.NotificationsStream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	addPurgeCopyStream(t, js, false)
	home := t.TempDir()
	command := exec.Command(binary, "ci-purge", "--all", "--token-file", unauthenticatedToken(t))
	command.Dir = home
	command.Env = []string{"HOME=" + home, "XDG_CONFIG_HOME=" + home, "DATABASE_URL=" + databaseURLOf(t, db), "NATS_URLS=" + url}
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	_ = command.Run()
	if code := command.ProcessState.ExitCode(); code != 1 {
		t.Fatalf("envoy-dispatch ci-purge exited %d, want 1:\nstdout %s\nstderr %s", code, &stdout, &stderr)
	}
	var answers int
	for _, line := range eventLinesOf(stderr.String()) {
		f := line.fields
		if f["event"] == "envoy.jetstream_api_error" && f["program"] == "dispatch" && f["family"] == "CONSUMER.INFO" &&
			f["code"] == float64(10014) && f["caller"] == "CIPurgeOperator.InspectCIPurge" {
			answers++
		}
	}
	if answers != 1 {
		t.Fatalf("envoy-dispatch ci-purge wrote %d lines of dispatch-ci's 10014 answer, want 1:\n%s", answers, &stderr)
	}
}

func TestCIPurgeBoundsThePurgeToTheInspectedStream(t *testing.T) {
	for _, cutoff := range []uint64{0, 100} {
		t.Run(fmt.Sprint(cutoff), func(t *testing.T) {
			_, url := testnats.Start(t)
			conn := testnats.Connect(t, url)
			defer conn.Close()
			js, err := conn.JetStream()
			if err != nil {
				t.Fatal(err)
			}
			addPurgeCopyStream(t, js, false)
			addPurgeCopyConsumer(t, js)
			if _, err := js.Publish(purgeCopySubject, []byte("before")); err != nil {
				t.Fatal(err)
			}
			operator, err := envoybustest.ConnectCIPurgeOperator([]string{url}, "unused on this server", natsgrant.OperatorInbox)
			if err != nil {
				t.Fatal(err)
			}
			defer operator.Close()
			plan, err := operator.InspectCIPurge(context.Background(), cutoff)
			if err != nil {
				t.Fatal(err)
			}
			if plan.Cutoff != 2 || plan.Gap == nil || plan.Gap.First != 1 || plan.Gap.Last != 1 || plan.At.IsZero() {
				t.Fatalf("plan = %+v; want cutoff 2, gap 1..1 and the server's time", plan)
			}
			if _, err := js.Publish(purgeCopySubject, []byte("after")); err != nil {
				t.Fatal(err)
			}
			if err := operator.PurgeCIThrough(context.Background(), plan.Cutoff); err != nil {
				t.Fatal(err)
			}
			message, err := js.GetMsg(purgeCopyStream, 2)
			if err != nil || string(message.Data) != "after" {
				t.Fatalf("new message = %v, %v", message, err)
			}
		})
	}
}

func TestCIPurgeRecordsOneGapFromTheFirstPendingCopy(t *testing.T) {
	db := storetest.Open(t)
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	addPurgeCopyStream(t, js, false)
	addPurgeCopyConsumer(t, js)
	for _, subject := range []string{purgeCopySubject, "envoy.ci.copies.o.r.workflow_job.completed", purgeCopySubject, "envoy.ci.copies.o.r.workflow_run.completed", purgeCopySubject} {
		if _, err := js.Publish(subject, []byte("event")); err != nil {
			t.Fatal(err)
		}
	}
	ctx := testnats.Context(t)
	sub, err := js.PullSubscribe(purgeCopySubjects, "", nats.Bind(purgeCopyStream, purgeCopyDurable))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	msgs, err := sub.Fetch(1, nats.Context(ctx))
	if err != nil || len(msgs) != 1 {
		t.Fatalf("fetch sequence 1: count=%d, err=%v", len(msgs), err)
	}
	if err := msgs[0].AckSync(nats.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	info, err := js.ConsumerInfo(purgeCopyStream, purgeCopyDurable)
	if err != nil || info.AckFloor.Stream != 1 {
		t.Fatalf("consume exactly sequence 1: info=%+v, err=%v", info, err)
	}
	firstPending, err := js.GetMsg(purgeCopyStream, 2)
	if err != nil {
		t.Fatal(err)
	}
	env := envGetter(map[string]string{"DATABASE_URL": db.Pool.Config().ConnString(), "NATS_URLS": url, "XDG_CONFIG_HOME": t.TempDir()})
	var out, errOut bytes.Buffer
	if code := runSubcommand(context.Background(), []string{"ci-purge", "--all", "--token-file", unauthenticatedToken(t)}, env, &out, &errOut); code != 0 {
		t.Fatalf("code %d, stdout %s, stderr %s", code, &out, &errOut)
	}
	var first, last int64
	var from time.Time
	var unmeasured bool
	if err := db.Pool.QueryRow(ctx, `select first_seq, last_seq, gap_from, unmeasured from ci_event_gaps`).Scan(&first, &last, &from, &unmeasured); err != nil {
		t.Fatal(err)
	}
	if first != 2 || last != 5 || !from.Equal(firstPending.Time.Truncate(time.Microsecond)) {
		t.Fatalf("gap %d..%d from %s, want 2..5 from %s", first, last, from, firstPending.Time)
	}
	if unmeasured {
		t.Errorf("the purge recorded its gap of copies 2..5 as unmeasured, want measured: a covered loss range may clear it")
	}
	var count int
	if err := db.Pool.QueryRow(ctx, `select count(*) from ci_event_gaps`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("gap count = %d, err=%v; want 1", count, err)
	}
}

// TestCIPurgeWaitsForTheCopyLanesWatchOnTheLaneLockAndKeepsEveryObservation pins ci-purge's place
// among the copy lane's writers (C-w of the design's 4.4). The copy lane's watch takes the lane
// (cievents.TakeCILane, the lane lock first) before its position row and its gap rows, and holds it
// to its commit. Here a transaction does what the watch does up to its gap insert and stays open:
// the watch's own pause hook is the delivery package's, out of reach of this package. ci-purge then
// waits on an advisory lock with the watch's backend among its blockers, while it holds no lock on
// ci_event_positions, so the wait is the lane lock's. Once the watch commits, ci-purge records its
// whole range beside the watch's row 3..4 and the replaced consumer's marker at 2: rows may overlap,
// and no row takes another's copies away.
// Mutant: the lane lock never waits (pg_try_advisory_xact_lock in cievents.LockCILane): ci-purge
// ends while the watch holds the lane; fails.
func TestCIPurgeWaitsForTheCopyLanesWatchOnTheLaneLockAndKeepsEveryObservation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := storetest.Open(t)
	const epoch = 7
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := db.Pool.Exec(ctx, `insert into ci_event_positions (durable, worker, last_applied_seq, last_applied_published_at, last_commit_at, stream_epoch)
		values ($1, 0, 1, $2, $2, $3)`, bus.DispatchCICopiesPosition, at.Add(-time.Hour), epoch); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, unmeasured)
		values ($1, 2, 2, $2, $2, true)`, epoch, at.Add(-3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	watch, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = watch.Rollback(context.Background()) }()
	var pw int32
	if err := watch.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pw); err != nil {
		t.Fatal(err)
	}
	if _, err := cievents.TakeCILane(ctx, watch, cievents.CILaneWriter{Writer: cievents.CILaneIntake, Generation: cievents.CILaneGeneration}); err != nil {
		t.Fatalf("the watch's take of the copy lane: %v", err)
	}
	if _, err := watch.Exec(ctx, `select 1 from ci_event_positions where durable = $1 and worker = 0 for update`, bus.DispatchCICopiesPosition); err != nil {
		t.Fatal(err)
	}
	if _, err := watch.Exec(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, unmeasured)
		values ($1, 3, 4, $2, $2, false)`, epoch, at.Add(-2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	broker := &purgeLaneBroker{plan: bus.CIPurgePlan{Epoch: epoch, Cutoff: 6, At: at, ConsumerCreated: at.Add(-time.Hour),
		Gap: &bus.CIPurgeGap{First: 2, Last: 5, From: at.Add(-time.Minute)}}}
	type result struct {
		code        int
		out, errOut string
	}
	done := make(chan result, 1)
	go func() {
		var out, errOut bytes.Buffer
		code := runCIPurge(ctx, db.Pool, broker, 0, &out, &errOut)
		done <- result{code, out.String(), errOut.String()}
	}()
	var purge int32
	var lock string
	var readErr error
	early := false
	testwait.Until(t, fmt.Sprintf("ci-purge to wait for a lock behind the watch's backend %d", pw), func() (string, bool) {
		if readErr = watch.QueryRow(ctx, `select coalesce(max(w.pid), 0), coalesce(max(w.locktype), '') from pg_locks w
			where not w.granted and $1 = any(pg_blocking_pids(w.pid))`, pw).Scan(&purge, &lock); readErr != nil {
			return readErr.Error(), true
		}
		if purge == 0 && len(done) > 0 {
			early = true
			return "ci-purge ended", true
		}
		return fmt.Sprintf("backend %d waiting on a lock of type %s", purge, lock), purge != 0
	})
	if readErr != nil {
		t.Fatalf("read ci-purge's lock wait: %v", readErr)
	}
	switch {
	case early:
		t.Errorf("ci-purge ended while the watch held the CI copy lane, want it to wait for the lane lock behind the watch's backend %d", pw)
	case lock != "advisory":
		t.Errorf("ci-purge's backend %d waits behind the watch's backend %d on a lock of type %s, want the CI copy lane's advisory lock", purge, pw, lock)
	default:
		var positionLocks int
		if err := watch.QueryRow(ctx, `select count(*) from pg_locks where pid = $1 and locktype = 'relation' and relation = 'ci_event_positions'::regclass`,
			purge).Scan(&positionLocks); err != nil {
			t.Fatal(err)
		}
		if positionLocks != 0 {
			t.Errorf("ci-purge's backend %d holds %d locks on ci_event_positions while it waits, want none: its wait must be the lane lock's alone", purge, positionLocks)
		}
	}
	if err := watch.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	r := testwait.Receive(t, "ci-purge to end", done)
	if r.code != 0 {
		t.Fatalf("code %d, stdout %s, stderr %s", r.code, r.out, r.errOut)
	}
	var rows string
	if err := db.Pool.QueryRow(ctx, `select string_agg(first_seq || '..' || last_seq || case when unmeasured then '?' else '' end
		|| case when operator_purge then 'o' else '' end, ' ' order by first_seq, last_seq, operator_purge) from ci_event_gaps`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if want := "2..2? 2..5o 3..4"; rows != want {
		t.Errorf("after the purge of 2..5 the gap rows are %q, want %q: the purge records its whole range beside the watch's row and the marker", rows, want)
	}
}

// The purge's wait for the CI copy lane (recordCIPurgeGap, through cievents.TakeCILane and
// cievents.LockCILane) lifts the role's default statement_timeout for that statement alone, as each
// lock-only wait of the server does: the copy lane's watch holds the lane across its read of the
// hub, which can outlast that default. The holder takes the lane lock in another transaction
// (cievents.LockCILane), as the watch does first.
// Mutants: the lane lock taken by a plain Exec (the wait ends at the 200 ms default; fails);
// recordCIPurgeGap takes no lane (the wait never queues; fails).
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheCIPurgesWaitForTheCopyLaneWaitsPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	plan := bus.CIPurgePlan{Epoch: 7, Cutoff: 6, At: at, Gap: &bus.CIPurgeGap{First: 2, Last: 5, From: at.Add(-time.Minute)}}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{{
		Name: "the CI copy lane (recordCIPurgeGap)",
		Hold: cievents.LockCILane,
		Wait: func(ctx context.Context, tx pgx.Tx) error {
			_, err := recordCIPurgeGap(ctx, tx, plan, func(context.Context, bus.CIPurgePlan) error { return nil })
			return err
		},
	}})
}

type purgeOutputFunc func([]byte) (int, error)

func (f purgeOutputFunc) Write(p []byte) (int, error) { return f(p) }

func TestCIPurgeRefusesRecreatedStreamOrConsumerAfterRecordingItsGap(t *testing.T) {
	for _, tc := range []struct {
		name, wantError string
		recreateStream  bool
	}{
		{"stream", "CI copy stream was replaced", true},
		{"consumer", "dispatch-ci was replaced", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := testnats.Context(t)
			db := storetest.Open(t)
			_, url := testnats.Start(t)
			conn := testnats.Connect(t, url)
			defer conn.Close()
			js, err := conn.JetStream(nats.Context(ctx))
			if err != nil {
				t.Fatal(err)
			}
			addPurgeCopyStream(t, js, false)
			addPurgeCopyConsumer(t, js)
			if _, err := js.Publish(purgeCopySubject, []byte("original")); err != nil {
				t.Fatal(err)
			}
			info, err := js.StreamInfo(purgeCopyStream)
			if err != nil {
				t.Fatal(err)
			}
			replaced := false
			out := purgeOutputFunc(func(p []byte) (int, error) {
				if replaced {
					return len(p), nil
				}
				replaced = true
				var epoch, first, last int64
				if err := db.Pool.QueryRow(ctx, `select stream_epoch, first_seq, last_seq from ci_event_gaps`).Scan(&epoch, &first, &last); err != nil || epoch != info.Created.UnixMicro() || first != 1 || last != 1 {
					t.Fatalf("before replacing %s, gap = (%d, %d, %d), err=%v; want (%d, 1, 1)", tc.name, epoch, first, last, err, info.Created.UnixMicro())
				}
				if tc.recreateStream {
					if err := js.DeleteStream(purgeCopyStream); err != nil {
						t.Fatal(err)
					}
					addPurgeCopyStream(t, js, false)
				} else if err := js.DeleteConsumer(purgeCopyStream, purgeCopyDurable); err != nil {
					t.Fatal(err)
				}
				addPurgeCopyConsumer(t, js)
				if tc.recreateStream {
					if _, err := js.Publish(purgeCopySubject, []byte("replacement")); err != nil {
						t.Fatal(err)
					}
				}
				return len(p), nil
			})
			env := envGetter(map[string]string{"DATABASE_URL": db.Pool.Config().ConnString(), "NATS_URLS": url, "XDG_CONFIG_HOME": t.TempDir()})
			var errOut bytes.Buffer
			if code := runSubcommand(ctx, []string{"ci-purge", "--all", "--token-file", unauthenticatedToken(t)}, env, out, &errOut); code != 1 || !replaced || !strings.Contains(errOut.String(), tc.wantError) {
				t.Fatalf("code=%d replaced=%t stderr=%q; want refusal naming %q", code, replaced, &errOut, tc.wantError)
			}
			want := "original"
			if tc.recreateStream {
				want = "replacement"
			}
			msg, err := js.GetMsg(purgeCopyStream, 1)
			if err != nil || string(msg.Data) != want {
				t.Fatalf("the copy after replacing %s must survive: %v, err=%v", tc.name, msg, err)
			}
		})
	}
}
