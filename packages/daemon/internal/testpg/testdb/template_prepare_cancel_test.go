package testdb

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A preparation cancelled without CREATE DATABASE's answer still owns that database if the
// server created it. Main must wait out the creating session before dropping it: a lost cancel
// request can leave the server executing the CREATE after its client has already returned.
// Conversely, a CREATE that never reached the server must leave Main successful, not fail its
// cleanup for a database that does not exist. These are real Postgres databases, not SQL-text
// assertions; the proxy only chooses where the connection loses its answer.
func TestTemplateMainCleansUpACreateWhoseAnswerWasLost(t *testing.T) {
	t.Parallel()
	dsn := os.Getenv("LEGION_TEST_PG_DSN")
	if dsn == "" {
		t.Skip(SkipMessage)
	}
	for _, boundary := range []string{"committed, reply withheld", "create delayed until cleanup", "create never sent"} {
		t.Run(boundary, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			config, err := templateAdminConfig(dsn)
			if err != nil {
				t.Fatal(err)
			}
			observer, err := pgx.ConnectConfig(ctx, config.ConnConfig)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = observer.Close(context.Background()) })
			var cleanupMayRun atomic.Bool
			through, met, createDone, cleanupReply, release := holdTemplateCreate(t, dsn, boundary, &cleanupMayRun)
			t.Cleanup(release)
			var fixture Template
			var migrated atomic.Bool
			running := make(chan struct{})
			returnFromRun := make(chan struct{})
			endRun := sync.OnceFunc(func() { close(returnFromRun) })
			t.Cleanup(endRun)
			mainDone := make(chan struct{})
			var code int
			go func() {
				code = fixture.Main("legion_template_cancel", func(context.Context, string) error {
					migrated.Store(true)
					return nil
				}, func() int {
					close(running)
					<-returnFromRun
					return 0
				})
				close(mainDone)
			}()
			testwait.Receive(t, "the template's Main to start its run", running)
			preparing, cancel := context.WithCancel(ctx)
			t.Cleanup(cancel)
			prepared := make(chan error, 1)
			go func() { prepared <- fixture.Prepare(preparing, through) }()
			name := testwait.Receive(t, "the preparation's CREATE to reach the proxy", met)
			exists := func(ctx context.Context) bool {
				t.Helper()
				var present bool
				if err := observer.QueryRow(ctx, "select exists (select 1 from pg_database where datname = $1)", name).Scan(&present); err != nil {
					t.Fatal(err)
				}
				return present
			}
			// A failing lifecycle check must not leave its demonstrated leak behind. Wait for the
			// proxy's CREATE outcome and Main before dropping any database the test observed.
			t.Cleanup(func() {
				cancel()
				endRun()
				release()
				testwait.Receive(t, "the controlled CREATE to finish before fallback cleanup", createDone)
				testwait.Receive(t, "Main to finish before fallback cleanup", mainDone)
				cleanup, stop := templateTeardownContext()
				defer stop()
				if exists(cleanup) {
					if err := Drop(cleanup, observer, name); err != nil {
						t.Errorf("drop the database left by the failed lifecycle check: %v", err)
					}
				}
			})
			if boundary == "committed, reply withheld" {
				testwait.Receive(t, "Postgres to finish CREATE while its reply is withheld", createDone)
				if !exists(ctx) {
					t.Fatal("the proxy withheld CREATE's answer but Postgres created no database")
				}
			} else if exists(ctx) {
				t.Fatal("Postgres already holds the database before the controlled CREATE was forwarded")
			}
			cancel()
			if err := testwait.Receive(t, "Prepare to return after cancellation without CREATE's answer", prepared); !errors.Is(err, context.Canceled) {
				t.Fatalf("Prepare = %v, want cancellation while CREATE's answer is withheld", err)
			}
			cleanupMayRun.Store(true)
			endRun()
			// The first teardown command's server-side completion releases the delayed CREATE.
			// A premature DROP would have found no database before CREATE ran. A Main that loses
			// ownership of the name altogether returns without issuing any teardown command.
			select {
			case <-mainDone:
				release()
			case <-cleanupReply:
			case <-ctx.Done():
				t.Fatal("Main reached neither cleanup nor its return")
			}
			testwait.Receive(t, "the controlled server-side CREATE outcome", createDone)
			testwait.Receive(t, "Main to finish the cancelled preparation's cleanup", mainDone)
			if code != 0 {
				t.Errorf("Main = %d after a cancelled preparation, want 0 even if CREATE never ran", code)
			}
			if exists(ctx) {
				t.Errorf("Main left its template database %s after cancellation at %s", name, boundary)
			}
			if migrated.Load() {
				t.Error("the migration ran although CREATE's answer never reached the preparation")
			}
			var one int
			if err := observer.QueryRow(ctx, "select 1").Scan(&one); err != nil || one != 1 {
				t.Errorf("cleanup disturbed the independent observer's backend: %d, %v", one, err)
			}
		})
	}
}

// holdTemplateCreate reuses testdb's TCP proxy and protocol-message reader. It withholds a CREATE
// reply, delays the CREATE itself, or never forwards it. It drops CancelRequest packets so the
// server-side session stays alive after pgx cancels its client: cancellation is not proof that
// CREATE has stopped. The first teardown SQL command to complete - a simple Query or an Execute,
// never authentication or statement preparation, whose ReadyForQuery comes before any SQL runs -
// releases that session; this makes a DROP racing an unfinished CREATE observable as a real
// database left after Main returns.
func holdTemplateCreate(t *testing.T, dsn, boundary string, cleanupMayRun *atomic.Bool) (string, <-chan string, <-chan struct{}, <-chan struct{}, func()) {
	t.Helper()
	listener, upstream, through := listenProxy(t, dsn, "the template CREATE proxy", true)
	p := startProxy(t, listener, upstream)
	met := make(chan string, 1)
	created := make(chan struct{})
	finishCreate := sync.OnceFunc(func() { close(created) })
	cleanupReply := make(chan struct{})
	observeCleanup := sync.OnceFunc(func() { close(cleanupReply) })
	released := make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	p.serve(func(client net.Conn) {
		var target, cleanup atomic.Bool
		p.forward(client, func(client, server net.Conn) {
			in := bufio.NewReader(client)
			untyped := true
			for {
				message, err := nextMessage(in, untyped)
				if err != nil {
					return
				}
				if untyped {
					if binary.BigEndian.Uint32(message[4:8]) == 80877102 { // CancelRequest
						return
					}
					untyped = negotiates(message)
				} else {
					// Only a simple Query or an Execute runs SQL. A password message or a
					// Parse/Describe also ends in ReadyForQuery, before any teardown SQL ran.
					if cleanupMayRun.Load() && (message[0] == 'Q' || message[0] == 'E') {
						cleanup.Store(true)
					}
					if message[0] == 'Q' {
						sql, _ := cString(message[5:])
						if strings.HasPrefix(strings.ToLower(sql), "create database ") {
							target.Store(true)
							met <- strings.Fields(sql)[2]
							// Let pgx finish closing its client side after cancellation without
							// letting that close end the controlled server-side CREATE.
							p.wg.Add(1)
							go func() {
								defer p.wg.Done()
								defer client.Close()
								for {
									next, err := nextMessage(in, false)
									if err != nil || next[0] == 'X' {
										return
									}
								}
							}()
							if boundary != "committed, reply withheld" {
								<-released
							}
							if boundary == "create never sent" {
								finishCreate()
								return
							}
							if _, err := server.Write(message); err != nil {
								finishCreate()
								return
							}
							<-created
							<-released
							return
						}
					}
				}
				if _, err := server.Write(message); err != nil {
					return
				}
			}
		}, func(client, server net.Conn) {
			in := bufio.NewReader(server)
			for {
				message, err := nextMessage(in, false)
				if err != nil {
					if target.Load() {
						finishCreate()
					}
					return
				}
				if target.Load() {
					if message[0] == 'Z' {
						finishCreate()
						<-released
						return
					}
					continue
				}
				if _, err := client.Write(message); err != nil {
					return
				}
				if message[0] == 'Z' && cleanup.Load() {
					observeCleanup()
					release()
				}
			}
		})
	})
	return through, met, created, cleanupReply, release
}
