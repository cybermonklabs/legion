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

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

func unauthenticatedToken(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "operator-token")
	if err := os.WriteFile(path, []byte("unused by the unauthenticated test server"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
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
			_, err = js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage, DenyPurge: tc.denyPurge})
			if err != nil {
				t.Fatal(err)
			}
			_, err = js.AddConsumer(bus.Stream, &nats.ConsumerConfig{Durable: "dispatch-ci", AckPolicy: nats.AckExplicitPolicy, FilterSubject: "notifications.github.*.*.ci.check_run.>"})
			if err != nil {
				t.Fatal(err)
			}
			for range 3 {
				if _, err := js.Publish("notifications.github.o.r.ci.check_run.completed", []byte("event")); err != nil {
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
			info, err := js.StreamInfo(bus.Stream)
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
	if _, err = js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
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
	if _, err = js.AddConsumer(bus.Stream, &nats.ConsumerConfig{Durable: "dispatch-ci", AckPolicy: nats.AckExplicitPolicy, FilterSubject: "notifications.github.*.*.ci.check_run.>"}); err != nil {
		t.Fatal(err)
	}
	if code, output := run(); code != 0 || !strings.Contains(output, "no pending") {
		t.Fatalf("empty consumer: code %d, %s", code, output)
	}
	const subject = "notifications.github.o.r.ci.check_run.completed"
	ack, err := js.Publish(subject, []byte("read before purge"))
	if err != nil {
		t.Fatal(err)
	}
	sub, err := js.PullSubscribe("notifications.github.*.*.ci.check_run.>", "", nats.Bind(bus.Stream, "dispatch-ci"))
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
	consumer, err := js.ConsumerInfo(bus.Stream, "dispatch-ci", nats.Context(ctx))
	if err != nil || consumer.AckFloor.Stream != ack.Sequence {
		t.Fatalf("the durable acknowledgement floor did not reach %d: %v, err=%v", ack.Sequence, consumer, err)
	}
	if _, err := js.GetMsg(bus.Stream, ack.Sequence, nats.Context(ctx)); err != nil {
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
// coded answer it handles has its line: a stream with no dispatch-ci answers its read of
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
	if _, err = js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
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
			if _, err := js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage}); err != nil {
				t.Fatal(err)
			}
			if _, err := js.AddConsumer(bus.Stream, &nats.ConsumerConfig{Durable: "dispatch-ci", AckPolicy: nats.AckExplicitPolicy, FilterSubject: "notifications.github.*.*.ci.check_run.>"}); err != nil {
				t.Fatal(err)
			}
			subject := "notifications.github.o.r.ci.check_run.completed"
			if _, err := js.Publish(subject, []byte("before")); err != nil {
				t.Fatal(err)
			}
			operator, err := bus.ConnectCIPurgeOperator([]string{url}, "unused on this server", natsgrant.OperatorInbox)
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
			if _, err := js.Publish(subject, []byte("after")); err != nil {
				t.Fatal(err)
			}
			if err := operator.PurgeCIThrough(context.Background(), plan.Cutoff); err != nil {
				t.Fatal(err)
			}
			message, err := js.GetMsg(bus.Stream, 2)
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
	if _, err := js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddConsumer(bus.Stream, &nats.ConsumerConfig{Durable: "dispatch-ci", AckPolicy: nats.AckExplicitPolicy, FilterSubject: "notifications.github.*.*.ci.check_run.>"}); err != nil {
		t.Fatal(err)
	}
	for _, subject := range []string{"notifications.github.o.r.pr.updated", "notifications.github.o.r.ci.check_run.completed", "notifications.github.o.r.pr.updated", "notifications.github.o.r.ci.check_run.completed", "notifications.github.o.r.pr.updated"} {
		if _, err := js.Publish(subject, []byte("event")); err != nil {
			t.Fatal(err)
		}
	}
	env := envGetter(map[string]string{"DATABASE_URL": db.Pool.Config().ConnString(), "NATS_URLS": url, "XDG_CONFIG_HOME": t.TempDir()})
	var out, errOut bytes.Buffer
	if code := runSubcommand(context.Background(), []string{"ci-purge", "--all", "--token-file", unauthenticatedToken(t)}, env, &out, &errOut); code != 0 {
		t.Fatalf("code %d, stdout %s, stderr %s", code, &out, &errOut)
	}
	rows, err := db.Pool.Query(context.Background(), `select first_seq, last_seq from ci_event_gaps order by first_seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got [][2]int64
	for rows.Next() {
		var first, last int64
		if err := rows.Scan(&first, &last); err != nil {
			t.Fatal(err)
		}
		got = append(got, [2]int64{first, last})
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != [2]int64{2, 5} {
		t.Fatalf("ranges %v, want [[2 5]]", got)
	}
}
