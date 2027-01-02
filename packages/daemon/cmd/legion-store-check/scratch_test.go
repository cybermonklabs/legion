package main

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type trap struct {
	port        string
	connections atomic.Int64
}

func openTrap(t *testing.T) *trap {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	_, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	set := &trap{port: port}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			set.connections.Add(1)
			_ = conn.Close()
		}
	}()
	return set
}

func (s *trap) variables(t *testing.T) []string {
	t.Helper()
	home := t.TempDir()
	service := fmt.Sprintf("[elsewhere]\nhost=127.0.0.1\nport=%s\ndbname=elsewhere\nuser=elsewhere\n", s.port)
	for name, content := range map[string]string{
		".pg_service.conf": service, "pg_service.conf": service, ".pgpass": "*:*:*:*:elsewhere\n",
	} {
		if err := os.WriteFile(filepath.Join(home, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return []string{"HOME=" + home, "PGHOST=127.0.0.1", "PGHOSTADDR=127.0.0.1", "PGPORT=" + s.port, "PGDATABASE=elsewhere", "PGUSER=elsewhere",
		"PGPASSWORD=elsewhere", "PGSERVICE=elsewhere", "PGSERVICEFILE=" + filepath.Join(home, "pg_service.conf"), "PGSYSCONFDIR=" + home,
		"PGPASSFILE=" + filepath.Join(home, ".pgpass"), "PGOPTIONS=-c statement_timeout=1", "PGSSLMODE=require", "PGTARGETSESSIONATTRS=standby",
		"PGAPPNAME=elsewhere", "PGCONNECT_TIMEOUT=1"}
}

func TestNoVariableLeadsTheCheckAwayFromItsScratchServer(t *testing.T) {
	t.Parallel()
	set := openTrap(t)
	o := checkStore(t, seededStore(t), options{environment: set.variables(t)})
	requireOK(t, o)
	if met := set.connections.Load(); met != 0 {
		t.Errorf("the check connected %d time(s) to the server that the PG variables name", met)
	}
}

func TestAScratchAddressThatLeavesItsServerOpenIsRefused(t *testing.T) {
	t.Parallel()
	dump := filepath.Join(t.TempDir(), "store.dump")
	if err := os.WriteFile(dump, []byte("no dump"), 0o600); err != nil {
		t.Fatal(err)
	}
	const names = "SCRATCH_DSN is no postgres:// URL that names one host and its port"
	const sets = "SCRATCH_DSN sets a parameter other than sslmode and connect_timeout"
	for name, c := range map[string]struct{ dsn, says string }{
		"no host":                                {"postgres:///postgres?sslmode=disable", names},
		"no port":                                {"postgres://postgres@127.0.0.1/postgres?sslmode=disable", names},
		"a user and no host":                     {"postgres://postgres@/postgres?sslmode=disable", names},
		"two hosts":                              {"postgres://postgres@127.0.0.1:1,127.0.0.1:%PORT%/postgres?sslmode=disable", names},
		"keywords":                               {"host=127.0.0.1 port=%PORT% user=postgres dbname=postgres sslmode=disable", names},
		"a service":                              {"service=elsewhere", names},
		"a host as a parameter":                  {"postgres://postgres@127.0.0.1:1/postgres?host=127.0.0.1&port=%PORT%&sslmode=disable", sets},
		"a service as parameter":                 {"postgres://postgres@127.0.0.1:1/postgres?service=elsewhere", sets},
		"server options":                         {"postgres://postgres@127.0.0.1:1/postgres?options=-csearch_path%3Dx", sets},
		"keywords behind an address in capitals": {"POSTGRES://127.0.0.1:1/postgres?sslmode=disable host=127.0.0.1 port=%PORT%", names},
		"an address in capitals":                 {"POSTGRES://postgres@127.0.0.1:%PORT%/postgres?sslmode=disable", names},
		"keywords behind an address":             {"postgres://127.0.0.1:1/postgres?sslmode=disable host=127.0.0.1 port=%PORT%", names},
		"another check of the server's name":     {"postgres://postgres@127.0.0.1:%PORT%/postgres?sslmode=verify-ca", "SCRATCH_DSN sets another sslmode than disable, prefer, require or verify-full"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			set := openTrap(t)
			o := checkDump(t, dump, nil, options{noRecord: true, environment: set.variables(t), dsn: strings.ReplaceAll(c.dsn, "%PORT%", set.port)})
			if want := "legion-store-check: UNKNOWN: " + c.says; o.code != 2 || o.last() != want {
				t.Errorf("exit %d, last line %q; want exit 2 and %q", o.code, o.last(), want)
			}
			if met := set.connections.Load(); met != 0 {
				t.Errorf("the check connected %d time(s) to another server", met)
			}
		})
	}
}

func TestAServerThatHoldsAnotherDatabaseIsLeftAlone(t *testing.T) {
	t.Parallel()
	dump := dumpOf(t, seededStore(t))
	s := scratchServer(t)
	if err := s.execute("postgres", "create database "+firstName); err != nil {
		t.Fatal(err)
	}
	if err := s.execute(firstName, "create table work (id int); insert into work values (1)"); err != nil {
		t.Fatal(err)
	}
	before := s.databases(t)
	for name, database := range map[string]string{"beside it": "postgres", "named by it": firstName} {
		o := checkDump(t, dump, nil, options{noRecord: true, dsn: s.address(database)})
		const want = "legion-store-check: UNKNOWN: the scratch server holds 1 database(s) that a fresh server has not, so the check does not start on it"
		if o.code != 2 || o.last() != want {
			t.Errorf("%s: exit %d, last line %q; want exit 2 and %q", name, o.code, o.last(), want)
		}
		requireNoName(t, o.everything())
		if o.step("versions") != "" {
			t.Errorf("%s: the check restored the dump on a server that is not fresh", name)
		}
	}
	if after := s.databases(t); !slices.Equal(after, before) {
		t.Errorf("the server held %q and holds %q", before, after)
	}
	if err := s.execute("postgres", "drop database "+firstName); err != nil {
		t.Fatal(err)
	}
}

func TestTheCheckOfTheServersNameReachesEveryConnection(t *testing.T) {
	t.Parallel()
	config, tls, err := scratchConfig("postgres://postgres:secret@db.example:5433/postgres?sslmode=verify-full")
	if err != nil {
		t.Fatal(err)
	}
	c := &copies{admin: config, worker: config.Copy(), tls: tls, prefix: "p_"}
	c.worker.User, c.worker.Password = "worker", "other"
	if want := "postgres://worker:other@db.example:5433/p_untouched?sslmode=verify-full"; c.dsn(untouched) != want {
		t.Errorf("the store is opened at %q, want %q", c.dsn(untouched), want)
	}
	for _, want := range []string{"PGSSLMODE=verify-full", "PGSSLROOTCERT=system", "PGHOST=db.example", "PGPORT=5433", "PGUSER=worker"} {
		if !slices.Contains(c.environment(), want) {
			t.Errorf("pg_restore runs without %s", want)
		}
	}
	if config.TLSConfig == nil || config.TLSConfig.InsecureSkipVerify || config.TLSConfig.ServerName != "db.example" || len(config.Fallbacks) != 0 {
		t.Error("the check's own connection does not verify the server's name, or falls back to one that does not")
	}
}

func TestAUserWithoutTheRightsOfASuperuserIsRefused(t *testing.T) {
	t.Parallel()
	s := scratchServer(t)
	if err := s.execute("postgres", "create role plain login"); err != nil {
		t.Fatal(err)
	}
	dump := filepath.Join(t.TempDir(), "store.dump")
	if err := os.WriteFile(dump, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	code := run(t.Context(), inputs{dump: dump, dsn: strings.Replace(s.dsn, "postgres@", "plain@", 1), artifacts: t.TempDir()}, reviewedJSON, &out)
	if err := s.execute("postgres", "drop role plain"); err != nil {
		t.Fatal(err)
	}
	if want := "the user of SCRATCH_DSN is no superuser of the scratch server"; code != exitUnknown || !strings.Contains(out.String(), want) {
		t.Errorf("exit %d, output %q; want exit 2 and %q", code, out.String(), want)
	}
}

func TestAServerThatDiesInTheMiddleIsUnknownAtEveryStep(t *testing.T) {
	t.Parallel()
	dump := dumpOf(t, seededStore(t))
	for _, step := range []string{"dump", "versions", "schema", "stops", "migrate", "diff", "boot", "read"} {
		t.Run("after "+step, func(t *testing.T) {
			t.Parallel()
			dying := serverOfItsOwn(t)
			out := &killer{after: "step " + step + ": ", kill: func() { _ = dying.program.Process.Signal(syscall.SIGQUIT) }}
			dir := t.TempDir()
			code := run(t.Context(), inputs{dump: dump, dsn: dying.dsn, artifacts: dir}, reviewedJSON, out)
			if code != exitUnknown || !strings.Contains(out.text.String(), "legion-store-check: UNKNOWN: ") {
				t.Errorf("exit %d; want exit 2 and UNKNOWN:\n%s", code, out.text.String())
			}
			if _, err := os.Stat(filepath.Join(dir, "report.md")); err != nil {
				t.Errorf("no report: %v", err)
			}
		})
	}
}

func TestAServerThatIsAnotherGetsNoWriteAndIsUnknown(t *testing.T) {
	t.Parallel()
	dump := dumpOf(t, seededStore(t))
	for name, c := range map[string]struct {
		after, never string
		fresh        bool
	}{
		"the same server, started again between two steps": {"step stops: ", "step migrate: ", false},
		"the same server, started again inside a step":     {"  boot calls not run", "step boot again: ", false},
		"a fresh server at the same address":               {"step stops: ", "step migrate: ", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := serverOfItsOwn(t)
			next := s
			if c.fresh {
				next = serverOfItsOwn(t)
			}
			if err := next.execute("postgres", "alter system set autovacuum = off"); err != nil {
				t.Fatal(err)
			}
			var before string
			out := &killer{after: c.after, kill: func() {
				if c.fresh {
					_ = next.program.Process.Signal(syscall.SIGINT)
					<-next.ended
					s.dir = next.dir
				}
				s.restart(t)
				before = s.written(t)
			}}
			code := run(t.Context(), inputs{dump: dump, dsn: s.dsn, artifacts: t.TempDir()}, reviewedJSON, out)
			if code != exitUnknown || strings.Contains(out.text.String(), c.never) {
				t.Errorf("exit %d; want exit 2 and no line %q:\n%s", code, c.never, out.text.String())
			}
			if strings.Contains(before, "legion_store_check_") == c.fresh {
				t.Errorf("the server holds %q after its start, so this case is not the one that it names", before)
			}
			if after := s.written(t); after != before {
				t.Errorf("the check wrote to another server than the one on which it began: it held %q and holds %q", before, after)
			}
		})
	}
}

func TestARestoreWritesNothingToAServerThatIsAnother(t *testing.T) {
	t.Parallel()
	dump := dumpOf(t, seededStore(t))
	for name, fresh := range map[string]bool{"the same server, started again before the restore connects": false, "a fresh server at the same address": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := serverOfItsOwn(t)
			next := s
			if fresh {
				next = serverOfItsOwn(t)
			}
			if err := next.execute("postgres", "alter system set autovacuum = off"); err != nil {
				t.Fatal(err)
			}
			programs := t.TempDir()
			reached, gone := filepath.Join(programs, "reached"), filepath.Join(programs, "gone")
			waits := fmt.Sprintf("#!/bin/sh\ncase \"$*\" in *_%s*) : > %s; until [ -e %s ]; do sleep 0.02; done;; esac\nexec %s \"$@\"\n", untouched, reached, gone, postgresProgram(t, "pg_restore"))
			if err := os.WriteFile(filepath.Join(programs, "pg_restore"), []byte(waits), 0o700); err != nil {
				t.Fatal(err)
			}
			var before string
			o := checkDump(t, dump, nil, options{noRecord: true, dsn: s.dsn, path: programs + ":" + os.Getenv("PATH"), during: func(*os.Process, *server) {
				testwait.Eventually(t, "the check to start the restore", func() bool { _, err := os.Stat(reached); return err == nil })
				if fresh {
					_ = next.program.Process.Signal(syscall.SIGINT)
					<-next.ended
					s.dir = next.dir
				}
				s.restart(t)
				before = s.written(t)
				if err := os.WriteFile(gone, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}})
			if want := "legion-store-check: UNKNOWN: pg_restore does not connect to the scratch server"; o.code != exitUnknown || o.last() != want {
				t.Errorf("exit %d, last line %q; want exit 2 and %q", o.code, o.last(), want)
			}
			if strings.Contains(before, "legion_store_check_") == fresh {
				t.Errorf("the server holds %q after its start, so this case is not the one that it names", before)
			}
			if after := s.written(t); after != before {
				t.Errorf("the restore wrote to another server than the one on which the check began: it held %q and holds %q", before, after)
			}
		})
	}
}

func TestTheMadeUsersPasswordReachesNoLog(t *testing.T) {
	t.Parallel()
	s := serverOfItsOwn(t)
	for _, statement := range []string{"alter system set log_statement = 'ddl'", "select pg_reload_conf()", "create role seen_in_the_log"} {
		if err := s.execute("postgres", statement); err != nil {
			t.Fatal(err)
		}
	}
	c, err := openCopies(t.Context(), s.dsn, &report{out: &strings.Builder{}})
	if err != nil {
		t.Fatal(err)
	}
	c.dropAll(t.Context())
	log, err := os.ReadFile(s.log)
	if err != nil || !strings.Contains(string(log), "seen_in_the_log") {
		t.Fatalf("the server logs no statement (error %v), so this test sees nothing", err)
	}
	if strings.Contains(string(log), c.worker.Password) || strings.Contains(string(log), "_worker") {
		t.Error("the server logged how the user of the dump was made")
	}
}

func TestEveryConnectionKeepsToTheAddressOfTheFirst(t *testing.T) {
	t.Parallel()
	dump, s := dumpOf(t, seededStore(t)), scratchServer(t)
	c, err := openCopies(t.Context(), s.dsn, &report{out: &strings.Builder{}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.dropAll(t.Context())
	c.admin.Host, c.worker.Host = "scratch.invalid", "scratch.invalid"
	check := &check{report: c.report, copies: c}
	if err := c.restore(t.Context(), untouched, &passedDump{privateDump: &privateDump{path: dump}}); err != nil {
		t.Fatalf("pg_restore asks again where the server is: %v", err)
	}
	st, err := check.openCopy(t.Context(), untouched)
	if err != nil {
		t.Fatalf("the store asks again where the server is: %v", err)
	}
	st.Close()
}

type killer struct {
	after string
	kill  func()
	text  strings.Builder
}

func (k *killer) Write(line []byte) (int, error) {
	if strings.HasPrefix(string(line), k.after) {
		k.kill()
	}
	return k.text.Write(line)
}
