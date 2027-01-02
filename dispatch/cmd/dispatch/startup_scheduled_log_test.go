package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/duty"
	"github.com/cybermonklabs/legion/dispatch/internal/embedqueue"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchlog"
)

// The architecture importer's mark at the process's start logs and only then wakes the reads. The
// test locks the seeded source's row until standard error is held, so the mark waits for the lock
// and then marks, logs and wakes the read while nothing reads standard error. The read's stored
// answer so shows that the mark's line held up neither the mark nor the read it wakes.
func TestTheArchitectureStartMarkAndItsReadEndWhileStandardErrorIsHeld(t *testing.T) {
	t.Parallel()
	pipe := newFillablePipe(t)
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee) values ('HELD', 'Held log', 'alice');
		insert into architecture_sources (project_key, repo, branch, enabled, installation_id, created_by)
		values ('HELD', 'acme/held', 'main', true, 77, '{"kind":"user","id":"alice"}');
	`); err != nil {
		t.Fatalf("seed a source no answer of GitHub has reached: %v", err)
	}
	locker, err := pgx.Connect(t.Context(), databaseURLOf(t, database))
	if err != nil {
		t.Fatalf("connect to lock the source's row: %v", err)
	}
	t.Cleanup(func() { _ = locker.Close(context.Background()) })
	lock, err := locker.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the transaction that locks the source's row: %v", err)
	}
	if _, err := lock.Exec(t.Context(), `select from architecture_sources where project_key = 'HELD' for update`); err != nil {
		t.Fatalf("lock the source's row: %v", err)
	}
	github := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(github.Close)
	env := githubAppEnv(t, github.URL)
	env["DISPATCH_TEST_LEASE_INTERVAL"] = "2s"
	p := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: env, Stderr: pipe.write})
	pipe.follow(p)
	p.waitHealthy(t)

	pipe.block(t)
	held := time.Now()
	if err := lock.Rollback(t.Context()); err != nil {
		t.Fatalf("free the source's row for the mark: %v", err)
	}
	reading := testwait.ReadingContext(t)
	testwait.Until(t, "the read the start mark wakes to store GitHub's answer and give back its claim", func() (string, bool) {
		var answered, claimed, owed bool
		if err := database.Pool.QueryRow(reading, `
			select answered_at is not null, read_claim is not null, read_owed_at is not null
			from architecture_sources where project_key = 'HELD'`).Scan(&answered, &claimed, &owed); err != nil {
			t.Fatalf("read the source's row: %v", err)
		}
		return fmt.Sprintf("answered=%t, claimed=%t, owed=%t", answered, claimed, owed), answered && !claimed && !owed
	})
	testwait.Until(t, "a pass of "+embedqueue.ReportLease+" due after standard error was held to end and free its lease", func() (string, bool) {
		var recorded bool
		if err := database.Pool.QueryRow(reading, `select exists (
			select from duty_passes where lease = $1 and boundary > $2)`, embedqueue.ReportLease, held).Scan(&recorded); err != nil {
			t.Fatalf("read the pass's record: %v", err)
		}
		leased, err := duty.LeaseHeld(reading, database.Pool, embedqueue.ReportLease)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("pass recorded=%t, lease held=%t", recorded, leased), recorded && !leased
	})
	if took := pipe.fill(t); took != 0 {
		t.Fatalf("Dispatch's standard error took %d more bytes by the read's and the pass's end, want it held throughout", took)
	}
	released := time.Now()

	pipe.resume(t, p)
	heldLine := func(message string, matches func(dispatchlog.Line) bool) dispatchlog.Line {
		var found dispatchlog.Line
		testwait.Until(t, fmt.Sprintf("the log line %q from while standard error was held", message), func() (string, bool) {
			lines := p.linesMatching(logLine(message))
			at := slices.IndexFunc(lines, func(line dispatchlog.Line) bool {
				value, _ := line.Field("time")
				stamp, err := time.Parse(time.RFC3339Nano, value)
				return err == nil && stamp.After(held) && stamp.Before(released) && matches(line)
			})
			if at >= 0 {
				found = lines[at]
			}
			return rawLines(lines), at >= 0
		})
		return found
	}
	marked := heldLine("dispatch architecture: marked each source no answer of GitHub reached for a day", func(dispatchlog.Line) bool { return true })
	if sources, _ := marked.Field("sources"); marked.Level != "INFO" || sources != "1" {
		t.Errorf("the held mark logged %s, want severity INFO and sources 1", marked.Raw)
	}
	read := heldLine("dispatch architecture: read a source", func(line dispatchlog.Line) bool {
		repo, _ := line.Field("repo")
		return repo == "acme/held"
	})
	stored, _ := read.Field("stored")
	answered, _ := read.Field("answered")
	if stored != "true" || answered != "true" {
		t.Errorf("the held read logged %s, want it to have stored GitHub's answer", read.Raw)
	}
}
