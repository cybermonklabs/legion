package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestAServerThatExitsWhileItStartsFailsItsStart(t *testing.T) {
	binary, err := exec.LookPath("true")
	if err != nil {
		t.Skip("no true binary to stand in for a server that exits")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	started := time.Now()
	server, err := startServer(ctx, serverSettings{binary: binary}, t.TempDir(), "postgres://unused", "http://unused")
	if err == nil {
		server.stop()
		t.Fatal("a server that exited at once started")
	}
	if !strings.Contains(err.Error(), "exited while it started") || time.Since(started) > 30*time.Second {
		t.Fatalf("the start answered %v after %s, want the exit named within seconds", err, time.Since(started))
	}
}

func TestEachTryStartsItsServerAtTheSeedsNow(t *testing.T) {
	binary, err := exec.LookPath("env")
	if err != nil {
		t.Skip("no env binary to stand in for a server that prints its settings")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	seedNow := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	for name, settings := range map[string]serverSettings{"the seed's now": {binary: binary, clockStart: seedNow}, "no start": {binary: binary}} {
		dir := t.TempDir()
		if server, err := startServer(ctx, settings, dir, "postgres://unused", "http://unused"); err == nil {
			server.stop()
			t.Fatalf("%s: a server that printed its settings and exited started", name)
		}
		printed, err := os.ReadFile(filepath.Join(dir, "server.log"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(printed), "DATABASE_URL=postgres://unused") {
			t.Fatalf("UNKNOWN: %s: the stand-in printed no settings, so none could be read:\n%s", name, printed)
		}
		offset, set := "", false
		for _, line := range strings.Split(string(printed), "\n") {
			if value, found := strings.CutPrefix(line, clockOffsetSetting+"="); found {
				offset, set = value, true
			}
		}
		if settings.clockStart.IsZero() {
			if set {
				t.Errorf("%s: the server was started with %s=%s, want the real time", name, clockOffsetSetting, offset)
			}
			continue
		}
		by, err := time.ParseDuration(offset)
		if err != nil {
			t.Fatalf("%s: the server was started with %s=%q: %v", name, clockOffsetSetting, offset, err)
		}
		if started := time.Now().Add(by); started.Before(seedNow) || started.After(seedNow.Add(time.Minute)) {
			t.Errorf("%s: the server was started with %s=%s, which puts its now at %s, want the seed's now, %s", name, clockOffsetSetting, offset, started, seedNow)
		}
	}
}

func TestATryWhoseServerTheDatabaseRefusedHasNoResult(t *testing.T) {
	dir := t.TempDir()
	refused := `time=2026-12-31T14:44:49.639Z level=ERROR msg="dispatch: register this server process" error="probe the database: ` +
		`failed to connect to ` + "`user=postgres database=going_eval_5ecffe24_status-11_1`" +
		`: 127.0.0.1:55432 (127.0.0.1): server error: FATAL: sorry, too many clients already (SQLSTATE 53300)"`
	for name, log := range map[string]string{
		"refused": "time=2026-12-31T14:44:49.604Z level=INFO msg=\"dispatch: Legion facts pass started\"\n" + refused + "\n",
		"served":  "time=2026-12-31T14:44:49.604Z level=INFO msg=\"dispatch: Legion facts pass started\"\n",
	} {
		path := filepath.Join(dir, name+".log")
		if err := os.WriteFile(path, []byte(log), 0o600); err != nil {
			t.Fatal(err)
		}
		line, err := refusedConnection(path)
		if err != nil {
			t.Fatal(err)
		}
		if want := map[string]string{"refused": refused, "served": ""}[name]; line != want {
			t.Errorf("%s: refusedConnection answered %q, want %q", name, line, want)
		}
	}
}

func TestATryAsksOnlyOnceTheKeywordIndexTookTheSeed(t *testing.T) {
	databaseURL := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("DISPATCH_TEST_DATABASE_URL is unset")
	}
	ctx := t.Context()
	_, seed, _ := evalFixture(t)
	dbs, _, err := newDatabases(ctx, databaseURL, seed)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dbs.close(context.Background(), false) })
	copyOf := func(label string) (string, *pgx.Conn) {
		name, err := dbs.copyFor(ctx, label)
		if err != nil {
			t.Fatal(err)
		}
		conn, err := pgx.Connect(ctx, dbs.url(name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close(context.Background()) })
		var queued int64
		if err := conn.QueryRow(ctx, `select count(*) from search_items_queue`).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		if queued == 0 {
			t.Fatalf("%s: the seed queued no item for the keyword index, so the wait cannot be told from no wait", label)
		}
		return name, conn
	}

	name, _ := copyOf("unindexed")
	err = waitIndexed(ctx, dbs.url(name), make(chan struct{}), time.Second)
	if err == nil || !strings.Contains(err.Error(), "still owed") {
		t.Fatalf("a queue nobody drains answered %v, want the owed items named", err)
	}

	name, _ = copyOf("exited")
	exited := make(chan struct{})
	close(exited)
	err = waitIndexed(ctx, dbs.url(name), exited, time.Minute)
	if err == nil || !strings.Contains(err.Error(), "server exited") {
		t.Fatalf("a server that exited answered %v, want the exit named", err)
	}

	name, conn := copyOf("indexed")
	drained := make(chan error, 1)
	go func() {
		time.Sleep(500 * time.Millisecond)
		_, err := conn.Exec(ctx, `delete from search_items_queue`)
		drained <- err
	}()
	started := time.Now()
	if err := waitIndexed(ctx, dbs.url(name), make(chan struct{}), time.Minute); err != nil {
		t.Fatalf("a queue drained after 500 ms answered %v", err)
	}
	if err := <-drained; err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(started); waited < 400*time.Millisecond {
		t.Fatalf("the wait ended after %s, before the queue was drained", waited)
	}
}
