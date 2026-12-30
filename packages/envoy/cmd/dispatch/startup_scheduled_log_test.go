package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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
	type importerLine struct {
		Level    string    `json:"level"`
		Time     time.Time `json:"time"`
		Sources  *int      `json:"sources"`
		Repo     string    `json:"repo"`
		Stored   bool      `json:"stored"`
		Answered bool      `json:"answered"`
	}
	heldLine := func(message string, ranHeld func(importerLine) bool) importerLine {
		var found importerLine
		testwait.Until(t, fmt.Sprintf("the JSON line %q of a step that ran while standard error was held", message), func() ([]string, bool) {
			lines := p.logLines(`"msg":"` + message + `"`)
			return lines, slices.ContainsFunc(lines, func(line string) bool {
				found = importerLine{}
				return json.Unmarshal([]byte(line), &found) == nil && ranHeld(found)
			})
		})
		return found
	}
	marked := heldLine("dispatch architecture: marked each source no answer of GitHub reached for a day", func(line importerLine) bool {
		return line.Time.After(held) && line.Time.Before(released)
	})
	if marked.Level != "INFO" || marked.Sources == nil || *marked.Sources != 1 {
		t.Errorf("the held mark logged %+v, want level INFO and sources 1", marked)
	}
	read := heldLine("dispatch architecture: read a source", func(line importerLine) bool {
		return line.Repo == "acme/held" && line.Time.After(held)
	})
	if !read.Stored || !read.Answered {
		t.Errorf("the held read logged %+v, want it to have stored GitHub's answer", read)
	}
}
