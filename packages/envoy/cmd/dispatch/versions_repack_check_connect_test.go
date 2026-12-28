package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var gaveUpTries = regexp.MustCompile(`gave up connecting to the source after (\d+) tries`)

type freeOnRefusal struct {
	strings.Builder
	conn *pgx.Conn
	once sync.Once
}

func (w *freeOnRefusal) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "refused try 1 for the login's connection limit") {
		w.once.Do(func() { _ = w.conn.Close(context.Background()) })
	}
	return w.Builder.Write(p)
}

// TestConnectSourceWaitsForAFreeConnectionOfItsLogin: while both connections the source's login
// may hold are taken, connectSource waits between tries, says so on errOut, and takes the first
// connection freed; it gives up once another wait would pass its bound, naming its tries and the
// bound; and a refusal for another cause, a database that does not exist, ends it at the first try.
func TestConnectSourceWaitsForAFreeConnectionOfItsLogin(t *testing.T) {
	t.Parallel()
	source := storetest.Open(t)
	login := repackReaderURL(t, source, nil)
	ctx := context.Background()
	held := make([]*pgx.Conn, 2)
	for i := range held {
		conn, err := pgx.Connect(ctx, login.String())
		if err != nil {
			t.Fatalf("hold connection %d of the login: %v", i+1, err)
		}
		held[i] = conn
		t.Cleanup(func() { _ = conn.Close(context.Background()) })
	}
	const wait = 100 * time.Millisecond

	t.Run("all held past the bound: it gives up, naming its tries and the bound", func(t *testing.T) {
		var errOut strings.Builder
		conn, err := connectSource(ctx, login.String(), time.Second, wait, &errOut)
		if err == nil {
			_ = conn.Close(ctx)
			t.Fatalf("connectSource connected while both of the login's connections were held")
		}
		match := gaveUpTries.FindStringSubmatch(err.Error())
		if match == nil || !strings.Contains(err.Error(), "--connect-for 1s") {
			t.Fatalf("connectSource's error is %q, want it to name its tries and the bound --connect-for 1s", err)
		}
		tries, _ := strconv.Atoi(match[1])
		if tries < 2 {
			t.Errorf("connectSource gave up after %d tries within a bound of 1s and waits of 100ms, want 2 or more", tries)
		}
		if again := strings.Count(errOut.String(), "for the login's connection limit; trying again in 100ms"); again != tries-1 {
			t.Errorf("connectSource said it would try again %d times before its %d tries, want %d:\n%s", again, tries, tries-1, errOut.String())
		}
	})

	t.Run("a connection freed after a refusal is taken on a later try", func(t *testing.T) {
		errOut := &freeOnRefusal{conn: held[0]}
		conn, err := connectSource(ctx, login.String(), 10*time.Second, wait, errOut)
		if err != nil {
			t.Fatalf("connectSource once a connection was freed: %v", err)
		}
		defer func() { _ = conn.Close(ctx) }()
		if !strings.Contains(errOut.String(), "refused try 1 for the login's connection limit") {
			t.Errorf("connectSource connected without being refused first:\n%s", errOut.String())
		}
	})

	t.Run("a database that does not exist ends it at the first try", func(t *testing.T) {
		missing := *login
		missing.Path = "/no_such_database_" + login.User.Username()
		var errOut strings.Builder
		conn, err := connectSource(ctx, missing.String(), 10*time.Second, wait, &errOut)
		if err == nil {
			_ = conn.Close(ctx)
			t.Fatalf("connectSource connected to a database that does not exist")
		}
		if !strings.Contains(err.Error(), "does not exist") {
			t.Errorf("connectSource's error is %q, want the server's refusal of the missing database", err)
		}
		if errOut.Len() != 0 {
			t.Errorf("connectSource waited before answering a refusal of the database: %q", errOut.String())
		}
	})
}

func repackReaderURL(t *testing.T, source *store.Store, settings map[string]string) *url.URL {
	t.Helper()
	ctx := context.Background()
	suffix := make([]byte, 6+24)
	if _, err := rand.Read(suffix); err != nil {
		t.Fatal(err)
	}
	role, password := "repack_reader_"+hex.EncodeToString(suffix[:6]), hex.EncodeToString(suffix[6:])
	if _, err := source.Pool.Exec(ctx, "create role "+role+" login password '"+password+"' connection limit 2"); err != nil {
		t.Fatalf("create role %s: the database refused it (%v); this test needs a role that may create roles (CREATEROLE) or a superuser", role, err)
	}
	t.Cleanup(func() {
		for _, statement := range []string{
			"revoke all on all tables in schema public from " + role,
			"revoke usage on schema public from " + role,
			"drop role " + role,
		} {
			if _, err := source.Pool.Exec(context.Background(), statement); err != nil {
				t.Errorf("%s: %v", statement, err)
			}
		}
	})
	statements := []string{
		"grant usage on schema public to " + role,
		"grant select on all tables in schema public to " + role,
	}
	for setting, value := range settings {
		statements = append(statements, "alter role "+role+" set "+setting+" = '"+value+"'")
	}
	for _, statement := range statements {
		if _, err := source.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	sourceURL, err := url.Parse(source.Pool.Config().ConnString())
	if err != nil || sourceURL.Scheme == "" {
		t.Fatalf("the source's connection string is no URL (%v), so the test cannot name the login in it", err)
	}
	sourceURL.User = url.UserPassword(role, password)
	return sourceURL
}
