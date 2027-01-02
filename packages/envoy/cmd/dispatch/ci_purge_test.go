package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

func TestTheCIPurgeCommandMarksOnlyASuccessfulPurge(t *testing.T) {
	for _, tc := range []struct {
		name                             string
		denyPurge, denyGap, denyMark     bool
		wantMarked                       bool
		wantCode, wantGaps, wantMessages int
		wantStderr                       string
	}{
		{name: "success", wantMarked: true, wantGaps: 1, wantMessages: 1},
		{name: "purge refused", denyPurge: true, wantCode: 1, wantGaps: 1, wantMessages: 3,
			wantStderr: "ci-purge: gap rows retained, not marked as purged; purge failed: "},
		{name: "gap write refused", denyGap: true, wantCode: 1, wantMessages: 3},
		{name: "mark refused after the purge", denyMark: true, wantCode: 1, wantGaps: 1, wantMessages: 1,
			wantStderr: "ci-purge: the purge succeeded, but its gap rows are not marked as purged: "},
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
			if tc.denyMark {
				_, err = db.Pool.Exec(context.Background(), `create function reject_ci_purge_mark() returns trigger language plpgsql as $$ begin raise exception 'mark rejected'; end $$; create trigger reject_ci_purge_mark before update of operator_purge on ci_event_gaps for each row execute function reject_ci_purge_mark()`)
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
			if !strings.Contains(errOut.String(), tc.wantStderr) {
				t.Fatalf("stderr %q, want it to hold %q", &errOut, tc.wantStderr)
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
				var marked bool
				if err := db.Pool.QueryRow(context.Background(), `select first_seq, last_seq, operator_purge from ci_event_gaps`).Scan(&first, &last, &marked); err != nil {
					t.Fatal(err)
				}
				if first != 1 || last != 2 || marked != tc.wantMarked {
					t.Fatalf("gap %d..%d with operator_purge %t, want 1..2 with operator_purge %t: only a purge that succeeded marks its row, which then holds the range against a later loss",
						first, last, marked, tc.wantMarked)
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
	command := dispatchCommand(t, binary, map[string]string{"DATABASE_URL": databaseURLOf(t, db), "NATS_URLS": url},
		"ci-purge", "--all", "--token-file", unauthenticatedToken(t))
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
	if err := db.Pool.QueryRow(ctx, `select first_seq, last_seq, gap_from from ci_event_gaps`).Scan(&first, &last, &from); err != nil {
		t.Fatal(err)
	}
	if first != 2 || last != 5 || !from.Equal(firstPending.Time.Truncate(time.Microsecond)) {
		t.Fatalf("gap %d..%d from %s, want 2..5 from %s", first, last, from, firstPending.Time)
	}
	var count int
	if err := db.Pool.QueryRow(ctx, `select count(*) from ci_event_gaps`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("gap count = %d, err=%v; want 1", count, err)
	}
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

const rejectCIPurgeMarkSQL = `create function reject_ci_purge_mark() returns trigger language plpgsql as $$ begin raise exception 'mark rejected'; end $$;
	create trigger reject_ci_purge_mark before update of operator_purge on ci_event_gaps for each row execute function reject_ci_purge_mark()`

type purgeGapRow struct {
	first, last             int64
	closed, marked, counted bool
}

func purgeGapRows(t *testing.T, pool *store.Pool) []purgeGapRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select first_seq, last_seq, closed_at is not null, operator_purge, counted_at is not null
		from ci_event_gaps order by id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var gaps []purgeGapRow
	for rows.Next() {
		var row purgeGapRow
		if err := rows.Scan(&row.first, &row.last, &row.closed, &row.marked, &row.counted); err != nil {
			t.Fatal(err)
		}
		gaps = append(gaps, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return gaps
}

func startPurgeCopies(t *testing.T, denyPurge bool) (nats.JetStreamContext, string) {
	t.Helper()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	addPurgeCopyStream(t, js, denyPurge)
	addPurgeCopyConsumer(t, js)
	for range 3 {
		if _, err := js.Publish(purgeCopySubject, []byte("event")); err != nil {
			t.Fatal(err)
		}
	}
	return js, url
}

// A purge that succeeded but whose mark failed leaves a closed row that the command did not mark.
// Once the intake finds those copies gone, that row holds them: the intake marks it, counts it once,
// and writes no second row for the same range.
func TestTheIntakeCountsOnceARangeWhosePurgeSucceededAndWhoseMarkFailed(t *testing.T) {
	r := newBackfillRig(t, time.Now().UTC())
	stop := r.startIntakeUntilStopped()
	at := time.Now().UTC().Truncate(time.Second)
	sha := backfillSHA(1)
	r.deliverStatus(sha, "ci/purge", "success", 1, at, "legion-bot[bot]", 77)
	stop()
	_, first := r.publishStatus(sha, "ci/purge", "failure", 2, at.Add(time.Minute), "legion-bot[bot]", 77)
	_, last := r.publishStatus(sha, "ci/purge", "success", 3, at.Add(2*time.Minute), "legion-bot[bot]", 77)
	r.exec(rejectCIPurgeMarkSQL)
	var out, errOut bytes.Buffer
	code := runSubcommand(t.Context(), []string{"ci-purge", "--seq", strconv.FormatUint(last+1, 10), "--token-file", unauthenticatedToken(t)},
		envGetter(r.env), &out, &errOut)
	if code != 1 || !strings.Contains(errOut.String(), "not marked as purged") {
		t.Fatalf("ci-purge with its mark refused: code %d, stdout %q, stderr %q; want 1 and the mark's failure", code, &out, &errOut)
	}
	unmarked := []purgeGapRow{{first: int64(first), last: int64(last), closed: true}}
	if rows := purgeGapRows(t, r.db.Pool); !slices.Equal(rows, unmarked) {
		t.Fatalf("after the purge whose mark failed, ci_event_gaps holds %+v, want %+v", rows, unmarked)
	}
	r.exec(`drop trigger reject_ci_purge_mark on ci_event_gaps`)
	r.startIntakeUntilStopped()
	r.deliverStatus(sha, "ci/purge", "success", 4, at.Add(3*time.Minute), "legion-bot[bot]", 77)
	want := []purgeGapRow{{first: int64(first), last: int64(last), closed: true, marked: true, counted: true}}
	if rows := purgeGapRows(t, r.db.Pool); !slices.Equal(rows, want) {
		t.Fatalf("once the intake read past the purged copies %d..%d, ci_event_gaps holds %+v, want ci-purge's row alone, marked and counted once: %+v",
			first, last, rows, want)
	}
}

func TestCIPurgeConfirmsAnEarlierMarkOnlyAfterTheCopiesAreGone(t *testing.T) {
	r := newBackfillRig(t, time.Now().UTC())
	stop := r.startIntakeUntilStopped()
	at := time.Now().UTC().Truncate(time.Second)
	sha := backfillSHA(1)
	r.deliverStatus(sha, "ci/purge", "success", 1, at, "legion-bot[bot]", 77)
	stop()
	_, first := r.publishStatus(sha, "ci/purge", "failure", 2, at.Add(time.Minute), "legion-bot[bot]", 77)
	_, last := r.publishStatus(sha, "ci/purge", "success", 3, at.Add(2*time.Minute), "legion-bot[bot]", 77)
	info, err := r.js.StreamInfo(cievidence.CopiesStream)
	if err != nil {
		t.Fatal(err)
	}
	before := at.Add(-time.Minute)
	r.exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, operator_purge)
		values ($1, $2, $3, $4, $4, $4, true)`, envoybustest.StreamEpoch(info.Created), int64(first), int64(last), before)
	r.exec(`insert into projects (key, name, default_assignee) values ('PURGE', 'PURGE', 'alice');
		insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('PURGE-1', 'PURGE', 1, 'PURGE-1', 'todo', '{"kind":"system","id":"test"}', 'PURGE-1');
		insert into pull_request_heads (repo, number, head_sha, state, issue_key)
			values ('o/r', 1, repeat('ab', 20), 'open', 'PURGE-1');
		delete from check_states_owed where issue_key = 'PURGE-1'`)
	var out bytes.Buffer
	if code := runSubcommand(t.Context(), []string{"ci-purge", "--seq", strconv.FormatUint(last+1, 10), "--token-file", unauthenticatedToken(t)},
		envGetter(r.env), &out, &out); code != 0 {
		t.Fatalf("rerun ci-purge: code %d, output %s", code, &out)
	}
	var end time.Time
	var reason string
	if err := r.db.Pool.QueryRow(t.Context(), `select gap_to, coalesce(reason, '') from ci_event_gaps`).Scan(&end, &reason); err != nil ||
		!end.After(at) || reason != delivery.CIGapPurged {
		t.Fatalf("the reused row ended at %s for reason %q (%v), want a confirmed purge after %s", end, reason, err, at)
	}
	var marks, ciOnly int
	if err := r.db.Pool.QueryRow(t.Context(), `select count(*), count(*) filter (where ci_only)
		from check_states_owed where issue_key = 'PURGE-1'`).Scan(&marks, &ciOnly); err != nil || marks != 1 || ciOnly != 1 {
		t.Fatalf("the purge left %d owed marks, %d CI-only (%v), want one CI-only mark", marks, ciOnly, err)
	}
	r.startIntakeUntilStopped()
	r.deliverStatus(sha, "ci/purge", "success", 4, at.Add(3*time.Minute), "legion-bot[bot]", 77)
	want := []purgeGapRow{{first: int64(first), last: int64(last), closed: true, marked: true, counted: true}}
	if rows := purgeGapRows(t, r.db.Pool); !slices.Equal(rows, want) {
		t.Fatalf("after the intake, gap rows = %+v, want only the original row counted once: %+v", rows, want)
	}
}

// A rerun of ci-purge after a run whose purge succeeded and whose mark failed finds no copy left to
// plan. Its purge removes every copy below the cutoff, so it marks the first run's row.
func TestARerunOfCIPurgeMarksTheRowThatARunWithAFailedMarkLeft(t *testing.T) {
	db := storetest.Open(t)
	_, url := startPurgeCopies(t, false)
	if _, err := db.Pool.Exec(context.Background(), rejectCIPurgeMarkSQL); err != nil {
		t.Fatal(err)
	}
	env := envGetter(map[string]string{"DATABASE_URL": db.Pool.Config().ConnString(), "NATS_URLS": url, "XDG_CONFIG_HOME": t.TempDir()})
	token := unauthenticatedToken(t)
	purge := func() (int, string) {
		var out bytes.Buffer
		code := runSubcommand(context.Background(), []string{"ci-purge", "--seq", "3", "--token-file", token}, env, &out, &out)
		return code, out.String()
	}
	if code, output := purge(); code != 1 || !strings.Contains(output, "not marked as purged") {
		t.Fatalf("the first run, its mark refused: code %d, %s; want 1 and the mark's failure", code, output)
	}
	if _, err := db.Pool.Exec(context.Background(), `drop trigger reject_ci_purge_mark on ci_event_gaps`); err != nil {
		t.Fatal(err)
	}
	if code, output := purge(); code != 0 {
		t.Fatalf("the rerun: code %d, %s; want 0", code, output)
	}
	want := []purgeGapRow{{first: 1, last: 2, closed: true, marked: true}}
	if rows := purgeGapRows(t, db.Pool); !slices.Equal(rows, want) {
		t.Fatalf("after a rerun of the purge whose mark failed, ci_event_gaps holds %+v, want the first run's row alone, marked: %+v", rows, want)
	}
}

// Two runs of ci-purge that plan the same range write one row for it. Each run's purge is refused
// here, so the copies stay and the second run plans what the first planned.
func TestASecondCIPurgeRunWritesNoSecondRowForItsRange(t *testing.T) {
	db := storetest.Open(t)
	_, url := startPurgeCopies(t, true)
	env := envGetter(map[string]string{"DATABASE_URL": db.Pool.Config().ConnString(), "NATS_URLS": url, "XDG_CONFIG_HOME": t.TempDir()})
	token := unauthenticatedToken(t)
	for run := 1; run <= 2; run++ {
		var out bytes.Buffer
		if code := runSubcommand(context.Background(), []string{"ci-purge", "--seq", "3", "--token-file", token}, env, &out, &out); code != 1 ||
			!strings.Contains(out.String(), "purge failed") {
			t.Fatalf("run %d, its purge refused: code %d, %s; want 1 and the purge's failure", run, code, &out)
		}
	}
	want := []purgeGapRow{{first: 1, last: 2, closed: true}}
	if rows := purgeGapRows(t, db.Pool); !slices.Equal(rows, want) {
		t.Fatalf("after two runs that planned 1..2, ci_event_gaps holds %+v, want one row: %+v", rows, want)
	}
}

// The intake records a lost range while ci-purge waits between its inspection and its write. The
// test's transaction stands in for the intake's watch: it takes the lock of the gap rows and locks
// the intake's position row, as the watch does, and also holds ci_event_gaps against writes, so that
// a command that takes no lock still waits until the range is recorded. ci-purge then writes no
// second row for the range: it reads the stream again under the lock, finds the planned copies gone,
// and stops.
func TestCIPurgeWritesNoRowForARangeTheIntakeRecordedAfterItsInspection(t *testing.T) {
	ctx := testnats.Context(t)
	db := storetest.Open(t)
	js, url := startPurgeCopies(t, false)
	info, err := js.StreamInfo(purgeCopyStream)
	if err != nil {
		t.Fatal(err)
	}
	epoch := envoybustest.StreamEpoch(info.Created)
	if _, err := db.Pool.Exec(ctx, `insert into ci_event_positions (durable, worker, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at)
		values ($1, 0, $2, 0, now(), now())`, envoybustest.DispatchCICopiesPosition, epoch); err != nil {
		t.Fatal(err)
	}
	intake, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = intake.Rollback(context.Background()) }()
	if err := cievents.LockCIGapRows(ctx, intake); err != nil {
		t.Fatal(err)
	}
	if _, err := intake.Exec(ctx, `select 1 from ci_event_positions where durable = $1 and worker = 0 for update`, envoybustest.DispatchCICopiesPosition); err != nil {
		t.Fatal(err)
	}
	if _, err := intake.Exec(ctx, `lock table ci_event_gaps in share row exclusive mode`); err != nil {
		t.Fatal(err)
	}
	env := envGetter(map[string]string{"DATABASE_URL": db.Pool.Config().ConnString(), "NATS_URLS": url, "XDG_CONFIG_HOME": t.TempDir()})
	token := unauthenticatedToken(t)
	type result struct {
		code           int
		stdout, stderr string
	}
	done := make(chan result, 1)
	go func() {
		var out, errOut bytes.Buffer
		code := runSubcommand(ctx, []string{"ci-purge", "--seq", "3", "--token-file", token}, env, &out, &errOut)
		done <- result{code, out.String(), errOut.String()}
	}()
	testwait.Until(t, "ci-purge to wait on the intake's locks after its inspection", func() (string, bool) {
		var waiting int
		err := db.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'`).Scan(&waiting)
		return fmt.Sprintf("sessions waiting on a lock: %d, err=%v", waiting, err), err == nil && waiting > 0
	})
	if err := js.PurgeStream(purgeCopyStream, &nats.StreamPurgeRequest{Sequence: 3}); err != nil {
		t.Fatal(err)
	}
	if _, err := intake.Exec(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to) values ($1, 1, 2, now(), now())`, epoch); err != nil {
		t.Fatal(err)
	}
	if err := intake.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	got := <-done
	want := []purgeGapRow{{first: 1, last: 2}}
	if rows := purgeGapRows(t, db.Pool); !slices.Equal(rows, want) {
		t.Fatalf("ci-purge (code %d, stdout %q, stderr %q) left ci_event_gaps holding %+v, want the intake's row alone: %+v", got.code, got.stdout, got.stderr, rows, want)
	}
	if got.code != 1 || !strings.Contains(got.stderr, "left the stream after inspection") {
		t.Fatalf("ci-purge: code %d, stdout %q, stderr %q; want 1, naming the copies that left the stream after inspection", got.code, got.stdout, got.stderr)
	}
}

type purgeGapTimes struct{ from, to, closed, detected time.Time }

func purgeGapRowTimes(t *testing.T, pool *store.Pool) []purgeGapTimes {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select gap_from, gap_to, closed_at, detected_at from ci_event_gaps order by id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var times []purgeGapTimes
	for rows.Next() {
		var row purgeGapTimes
		if err := rows.Scan(&row.from, &row.to, &row.closed, &row.detected); err != nil {
			t.Fatal(err)
		}
		times = append(times, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return times
}

// checkPurgeGapRowTimes checks the times of the ci_event_gaps rows against the failed run's row's:
// each row keeps its gap_from, closed_at and detected_at, and its gap_to too unless its index is in
// marked, where it ends when a run of ci-purge between from and to marked it.
func checkPurgeGapRowTimes(t *testing.T, pool *store.Pool, want purgeGapTimes, rows int, from, to time.Time, marked ...int) {
	t.Helper()
	times := purgeGapRowTimes(t, pool)
	if len(times) != rows {
		t.Fatalf("ci_event_gaps holds %d rows, want %d", len(times), rows)
	}
	for i, got := range times {
		ends, end := got.to.Equal(want.to), "the failed run's row's "+want.to.String()
		if slices.Contains(marked, i) {
			ends = got.to.After(want.to) && !got.to.Before(from) && !got.to.After(to)
			end = fmt.Sprintf("a time from %v to %v, when a run marked it", from, to)
		}
		if !got.from.Equal(want.from) || !got.closed.Equal(want.closed) || !got.detected.Equal(want.detected) || !ends {
			t.Errorf("row %d holds gap_from %v, gap_to %v, closed_at %v, detected_at %v; want the failed run's row's gap_from %v, closed_at %v and detected_at %v, and gap_to %s",
				i, got.from, got.to, got.closed, got.detected, want.from, want.closed, want.detected, end)
		}
	}
}

// purgeLockWaiters waits until n sessions of the test's database wait on a lock.
func purgeLockWaiters(t *testing.T, pool *store.Pool, n int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d sessions to wait on a lock", n), func() (string, bool) {
		var waiting int
		err := pool.QueryRow(context.Background(), `select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'`).Scan(&waiting)
		return fmt.Sprintf("sessions waiting on a lock: %d, err=%v", waiting, err), err == nil && waiting == n
	})
}

// A run of ci-purge whose purge failed leaves an unmarked row for the copies it planned. A later,
// shorter run whose purge succeeds removes only the copies below its cutoff: it marks that part of
// the row, ends it at its mark, when the loss happened, and splits off the rest, still unmarked,
// with the row's times and its count. The recovery of recorded purges reads the marked part
// (cievents' uncapturedPurgeGaps) with no position of the intake, and here the intake has stored
// none, so no later read of the intake marks it.
//
// Mutants: the run marks only rows wholly below its cutoff (the 1..4 row stays unmarked; fails);
// the run's mark leaves the end of the part it marks (it ends at the failed run; fails).
func TestAShorterCIPurgeMarksWhatItRemovedOfAnEarlierRunsRow(t *testing.T) {
	ctx := testnats.Context(t)
	db := storetest.Open(t)
	js, url := startPurgeCopies(t, false)
	if _, err := js.Publish(purgeCopySubject, []byte("event")); err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo(purgeCopyStream)
	if err != nil {
		t.Fatal(err)
	}
	failed := purgeGapTimes{from: time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)}
	failed.to, failed.closed, failed.detected = failed.from.Add(time.Minute), failed.from.Add(time.Minute), failed.from.Add(2*time.Minute)
	// The row a run of `ci-purge --seq 5` leaves when its purge fails
	// (TestTheCIPurgeCommandWritesItsGapRowBeforeItPurges, "purge refused").
	if _, err := db.Pool.Exec(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, detected_at, reason)
		values ($1, 1, 4, $2, $3, $4, $5, $6)`, envoybustest.StreamEpoch(info.Created), failed.from, failed.to, failed.closed, failed.detected, delivery.CIGapPurged); err != nil {
		t.Fatal(err)
	}
	env := envGetter(map[string]string{"DATABASE_URL": db.Pool.Config().ConnString(), "NATS_URLS": url, "XDG_CONFIG_HOME": t.TempDir()})
	var out bytes.Buffer
	from := time.Now().UTC().Truncate(time.Microsecond)
	if code := runSubcommand(ctx, []string{"ci-purge", "--seq", "3", "--token-file", unauthenticatedToken(t)}, env, &out, &out); code != 0 {
		t.Fatalf("ci-purge --seq 3: code %d, %s; want 0", code, &out)
	}
	to := time.Now().UTC()
	if info, err := js.StreamInfo(purgeCopyStream); err != nil || info.State.FirstSeq != 3 {
		t.Fatalf("after ci-purge --seq 3, the stream's first sequence is %+v (err=%v), want 3", info, err)
	}
	want := []purgeGapRow{{first: 1, last: 2, closed: true, marked: true}, {first: 3, last: 4, closed: true, counted: true}}
	if rows := purgeGapRows(t, db.Pool); !slices.Equal(rows, want) {
		t.Fatalf("after the failed run's row 1..4 and a run of ci-purge --seq 3, ci_event_gaps holds %+v; "+
			"want 1..2 marked for the recovery to read, and 3..4 unmarked, carrying the count: %+v", rows, want)
	}
	checkPurgeGapRowTimes(t, db.Pool, failed, len(want), from, to, 0)
}

// The same shorter run where the intake has a position: the intake then finds the run's copies gone
// and writes no second row for them, since the run's marked part holds them, and counts the failed
// run's row once. The copies above the cutoff it reads as it reads any copy.
//
// Mutants: the run marks only rows wholly below its cutoff (the intake splits the row itself and
// ends the removed part at its own check, not at the run's mark; fails); neither the run nor the
// intake splits a row (the intake writes a second row for the removed copies; fails).
func TestAShorterCIPurgeLeavesTheIntakeNoSecondRowToWrite(t *testing.T) {
	r := newBackfillRig(t, time.Now().UTC())
	stop := r.startIntakeUntilStopped()
	at := time.Now().UTC().Truncate(time.Second)
	sha := backfillSHA(1)
	r.deliverStatus(sha, "ci/purge", "success", 1, at, "legion-bot[bot]", 77)
	stop()
	var seqs []uint64
	for i := range 4 {
		_, seq := r.publishStatus(sha, "ci/purge", "failure", int64(2+i), at.Add(time.Duration(i+1)*time.Minute), "legion-bot[bot]", 77)
		seqs = append(seqs, seq)
	}
	info, err := r.js.StreamInfo(cievidence.CopiesStream)
	if err != nil {
		t.Fatal(err)
	}
	// The failed run's times lie before the intake's checks, so a check that ended a part at its own
	// time would move that part's gap_to.
	failed := purgeGapTimes{from: at.Add(-20 * time.Minute)}
	failed.to, failed.closed, failed.detected = at.Add(-10*time.Minute), at.Add(-10*time.Minute), at.Add(-9*time.Minute)
	r.exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, detected_at, reason)
		values ($1, $2, $3, $4, $5, $6, $7, $8)`, envoybustest.StreamEpoch(info.Created), int64(seqs[0]), int64(seqs[3]),
		failed.from, failed.to, failed.closed, failed.detected, delivery.CIGapPurged)
	var out bytes.Buffer
	from := time.Now().UTC().Truncate(time.Microsecond)
	if code := runSubcommand(t.Context(), []string{"ci-purge", "--seq", strconv.FormatUint(seqs[2], 10), "--token-file", unauthenticatedToken(t)},
		envGetter(r.env), &out, &out); code != 0 {
		t.Fatalf("ci-purge --seq %d: code %d, %s; want 0", seqs[2], code, &out)
	}
	to := time.Now().UTC()
	r.startIntakeUntilStopped()
	r.deliverStatus(sha, "ci/purge", "success", 6, at.Add(5*time.Minute), "legion-bot[bot]", 77)
	want := []purgeGapRow{
		{first: int64(seqs[0]), last: int64(seqs[1]), closed: true, marked: true, counted: true},
		{first: int64(seqs[2]), last: int64(seqs[3]), closed: true, counted: true},
	}
	if rows := purgeGapRows(t, r.db.Pool); !slices.Equal(rows, want) {
		t.Fatalf("after the failed run's row %d..%d, a run of ci-purge --seq %d and the intake's read past it, ci_event_gaps holds %+v; "+
			"want the failed run's row alone, split at the cutoff, its removed part marked: %+v", seqs[0], seqs[3], seqs[2], rows, want)
	}
	checkPurgeGapRowTimes(t, r.db.Pool, failed, len(want), from, to, 0)
}

// Two runs of ci-purge with different cutoffs retry a failed run's row 1..4 at once, before the
// intake has stored a position. The shorter run's mark splits the row at its cutoff, and the wider
// run's mark must then mark the rest, whose copies it removed. Each transaction of ci-purge first
// takes the advisory lock of the gap rows (cievents.LockCIGapRows), which needs no position row, so
// the wider run reads the rows only once the shorter run's split is committed. The test holds the
// row against writes until the shorter run's mark waits on it, and then starts the wider run.
//
// Mutant: ci-purge's transactions take no lock (the wider mark's statement reads the row as it was
// before the split, finds it marked once it gets the row, and leaves 3..4 unmarked; fails).
func TestAShorterAndAWiderCIPurgeAtOnceMarkEveryCopyTheyRemoved(t *testing.T) {
	ctx := testnats.Context(t)
	db := storetest.Open(t)
	js, url := startPurgeCopies(t, false)
	if _, err := js.Publish(purgeCopySubject, []byte("event")); err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo(purgeCopyStream)
	if err != nil {
		t.Fatal(err)
	}
	failed := purgeGapTimes{from: time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)}
	failed.to, failed.closed, failed.detected = failed.from.Add(time.Minute), failed.from.Add(time.Minute), failed.from.Add(2*time.Minute)
	var id int64
	if err := db.Pool.QueryRow(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, detected_at, reason)
		values ($1, 1, 4, $2, $3, $4, $5, $6) returning id`, envoybustest.StreamEpoch(info.Created), failed.from, failed.to, failed.closed, failed.detected,
		delivery.CIGapPurged).Scan(&id); err != nil {
		t.Fatal(err)
	}
	holder, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(ctx, `select 1 from ci_event_gaps where id = $1 for update`, id); err != nil {
		t.Fatal(err)
	}
	env := envGetter(map[string]string{"DATABASE_URL": db.Pool.Config().ConnString(), "NATS_URLS": url, "XDG_CONFIG_HOME": t.TempDir()})
	token := unauthenticatedToken(t)
	type result struct {
		code   int
		output string
	}
	run := func(seq string) <-chan result {
		done := make(chan result, 1)
		go func() {
			var out bytes.Buffer
			code := runSubcommand(ctx, []string{"ci-purge", "--seq", seq, "--token-file", token}, env, &out, &out)
			done <- result{code, out.String()}
		}()
		return done
	}
	from := time.Now().UTC().Truncate(time.Microsecond)
	shorter := run("3")
	purgeLockWaiters(t, db.Pool, 1)
	wider := run("5")
	purgeLockWaiters(t, db.Pool, 2)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for _, done := range []<-chan result{shorter, wider} {
		if got := <-done; got.code != 0 {
			t.Fatalf("ci-purge: code %d, %s; want 0", got.code, got.output)
		}
	}
	to := time.Now().UTC()
	want := []purgeGapRow{{first: 1, last: 2, closed: true, marked: true}, {first: 3, last: 4, closed: true, marked: true, counted: true}}
	if rows := purgeGapRows(t, db.Pool); !slices.Equal(rows, want) {
		t.Fatalf("after runs of ci-purge --seq 3 and --seq 5 at once over the failed run's row 1..4, ci_event_gaps holds %+v; "+
			"want both parts marked, the rest carrying the count: %+v", rows, want)
	}
	checkPurgeGapRowTimes(t, db.Pool, failed, len(want), from, to, 0, 1)
}

// Two runs of ci-purge that plan the same range at once, before the intake has stored a position,
// write one row for it: each takes the advisory lock of the gap rows before it reads them
// (cievents.LockCIGapRows), so the second reads the first's row and writes none. The test holds
// ci_event_gaps against writes until both runs wait on a lock. Each run's purge is refused, so the
// copies stay.
//
// Mutant: ci-purge's transactions take no lock (each run reads no row and writes 1..2; fails).
func TestTwoCIPurgeRunsAtOnceWriteOneRowForTheirRange(t *testing.T) {
	ctx := testnats.Context(t)
	db := storetest.Open(t)
	_, url := startPurgeCopies(t, true)
	holder, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(ctx, `lock table ci_event_gaps in share row exclusive mode`); err != nil {
		t.Fatal(err)
	}
	env := envGetter(map[string]string{"DATABASE_URL": db.Pool.Config().ConnString(), "NATS_URLS": url, "XDG_CONFIG_HOME": t.TempDir()})
	token := unauthenticatedToken(t)
	outputs := make(chan string, 2)
	for range 2 {
		go func() {
			var out bytes.Buffer
			code := runSubcommand(ctx, []string{"ci-purge", "--seq", "3", "--token-file", token}, env, &out, &out)
			outputs <- fmt.Sprintf("code %d, %s", code, &out)
		}()
	}
	purgeLockWaiters(t, db.Pool, 2)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if output := <-outputs; !strings.HasPrefix(output, "code 1,") || !strings.Contains(output, "purge failed") {
			t.Fatalf("a run, its purge refused: %s; want code 1 and the purge's failure", output)
		}
	}
	want := []purgeGapRow{{first: 1, last: 2, closed: true}}
	if rows := purgeGapRows(t, db.Pool); !slices.Equal(rows, want) {
		t.Fatalf("after two runs at once that planned 1..2, ci_event_gaps holds %+v, want one row: %+v", rows, want)
	}
}
