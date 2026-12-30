package main

import (
	"bytes"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// native-sessions prints how many sessions the login's tables have on the path native, in the
// broker's database or in the login's own where BROKER_NATS_LOGIN_DATABASE_URL names one, and
// changes no row. Where it cannot say the number it prints none and exits exitUnknown: the table is
// missing, a path is stored that this build does not know, or the database does not answer.
func TestTheBinaryCountsTheSessionsOnNative(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	binary := buildBroker(t)
	databaseURL := storetest.URL(t)
	st, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	exec := func(sql string) {
		t.Helper()
		if _, err := st.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	refused := func(name string) {
		t.Helper()
		if out := runWithDatabase(t, binary, databaseURL, exitUnknown, nativeSessionsCommand); strings.Contains(out, "native sessions:") {
			t.Errorf("%s: broker %s printed a number: %q", name, nativeSessionsCommand, out)
		}
	}
	if out := runWithDatabase(t, binary, databaseURL, 0, nativeSessionsCommand); out != "native sessions: 0\n" {
		t.Errorf("with no session, broker %s printed %q", nativeSessionsCommand, out)
	}
	exec(`insert into session_paths (session, path, link, set_at, used_at) values
		('session-1', 'native', 'l1', now(), now()), ('session-2', 'native', 'l2', now() - interval '90 days', now() - interval '90 days'),
		('session-3', 'legacy', 'l3', now(), now())`)
	if out := runWithDatabase(t, binary, databaseURL, 0, nativeSessionsCommand); out != "native sessions: 2\n" {
		t.Errorf("broker %s printed %q, want the two sessions on native", nativeSessionsCommand, out)
	}
	ran := runAtStart(t, "broker "+nativeSessionsCommand+" with a database of the login's own", binary,
		[]string{config.NATSLoginDatabaseVariable + "=" + databaseURL, "PATH=" + os.Getenv("PATH")}, nativeSessionsCommand)
	if ran.exit != 0 || ran.output() != "native sessions: 2\n" {
		t.Errorf("with %s alone, broker %s exited %d and printed %q", config.NATSLoginDatabaseVariable, nativeSessionsCommand, ran.exit, ran.output())
	}
	var rows int
	if err := st.Pool.QueryRow(ctx, `select count(*) from session_paths`).Scan(&rows); err != nil || rows != 3 {
		t.Errorf("the command left %d of 3 rows: %v", rows, err)
	}

	exec(`insert into session_paths (session, path, link, set_at, used_at) values ('session-4', 'of-a-later-release', 'l4', now(), now())`)
	refused("with a path that this build does not know")
	exec(`drop table session_paths`)
	refused("without the table of the paths")

	gone, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal("the test database's URL does not parse")
	}
	gone.Host = "127.0.0.1:1"
	databaseURL = gone.String()
	refused("with a database that does not answer")
}

func TestNativeSessionsTakesNoArgument(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if exit := runSubcommand(t.Context(), []string{nativeSessionsCommand, "extra"}, &stdout, &stderr); exit != 2 || stdout.Len() != 0 ||
		!strings.Contains(stderr.String(), "usage: broker "+nativeSessionsCommand+", with no argument") {
		t.Errorf("broker %s extra = exit %d, %q, %q; want 2 and the usage line", nativeSessionsCommand, exit, stdout.String(), stderr.String())
	}
}
