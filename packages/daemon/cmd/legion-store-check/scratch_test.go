package main

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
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
		"no host":                {"postgres:///postgres?sslmode=disable", names},
		"no port":                {"postgres://postgres@127.0.0.1/postgres?sslmode=disable", names},
		"a user and no host":     {"postgres://postgres@/postgres?sslmode=disable", names},
		"two hosts":              {"postgres://postgres@127.0.0.1:1,127.0.0.1:%PORT%/postgres?sslmode=disable", names},
		"keywords":               {"host=127.0.0.1 port=%PORT% user=postgres dbname=postgres sslmode=disable", names},
		"a service":              {"service=elsewhere", names},
		"a host as a parameter":  {"postgres://postgres@127.0.0.1:1/postgres?host=127.0.0.1&port=%PORT%&sslmode=disable", sets},
		"a service as parameter": {"postgres://postgres@127.0.0.1:1/postgres?service=elsewhere", sets},
		"server options":         {"postgres://postgres@127.0.0.1:1/postgres?options=-csearch_path%3Dx", sets},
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
