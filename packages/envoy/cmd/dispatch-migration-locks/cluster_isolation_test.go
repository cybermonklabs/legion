package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEachRunKeepsItsOwnPrefixsRoleState(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	c := isolatedSettingsChecker(t, &out)
	ctx := judgingContext(t)
	ch := fixtureChange(t, files(
		"11_first.up.sql", "do $$ begin execute pg_catalog.format('alter role %I set locks.prefix = %L', current_user, 'after-' || pg_catalog.lower('FIRST')); end $$; alter role current_user set work_mem = '5MB';",
		"12_second.up.sql", "do $$ begin execute pg_catalog.format('alter role %I set locks.prefix = %L', current_user, 'after-' || pg_catalog.lower('SECOND')); end $$; alter role current_user reset work_mem;",
		"13_last.up.sql", "select 1;",
	))
	base, err := c.buildBase(ctx, ch.Base, ch.BaseMigrations)
	if err != nil {
		t.Fatal(err)
	}
	targets, first, err := c.startingSchemas(ctx, base, ch, 2)
	if err != nil || first != "" || len(targets) != 3 {
		t.Fatalf("prefix setup: targets=%d first=%q error=%v\n%s", len(targets), first, err, out.String())
	}
	applying := c.server.url.User.Username()
	for _, row := range []struct {
		target         int
		prefix, memory string
	}{
		{1, "after-first", "5MB"},
		{1, "after-first", "5MB"},
		{2, "after-second", "4MB"},
		{0, "", "4MB"},
	} {
		var login, prefix, memory, admin string
		var readErr error
		run := c.timedRun(ctx, targets[row.target], runOptions{Kind: "discovery", ControlForTest: func(conn *pgx.Conn) {
			readErr = conn.QueryRow(ctx, `select session_user::text, coalesce(pg_catalog.current_setting('locks.prefix', true), ''),
				pg_catalog.current_setting('work_mem'), (select rolname::text from pg_catalog.pg_roles where oid = 10)`).Scan(&login, &prefix, &memory, &admin)
		}})
		if readErr != nil || len(run.Failures) != 0 || len(run.Children) != 1 || run.Children[0].Exit != 0 {
			t.Fatalf("run of target %d: read error %v, failures %v, children %+v", row.target, readErr, run.Failures, run.Children)
		}
		if login != applying || admin != "postgres" || prefix != row.prefix || memory != row.memory {
			t.Errorf("the run of %s signed in as %q beside the administrator %q with locks.prefix=%q and work_mem=%q; want %q, postgres, %q and %q",
				targets[row.target].Migration.Name, login, admin, prefix, memory, applying, row.prefix, row.memory)
		}
	}
}

func TestAServerThatDoesNotStartLeavesNoCluster(t *testing.T) {
	t.Parallel()
	serverURL(t)
	ctx := judgingContext(t)
	postgres, err := ownedPostgres(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	for _, row := range []struct {
		name     string
		ctx      context.Context
		settings []string
		log      string
	}{
		{"refused_setting", ctx, []string{"-c", "no_such_setting_of_postgres=on"}, "unrecognized configuration parameter"},
		{"cancelled", cancelled, nil, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			cluster, err := postgres.allocate("start_" + row.name)
			if err != nil {
				t.Fatal(err)
			}
			if err := cluster.fill(ctx, postgres.seed); err != nil {
				t.Fatal(errors.Join(err, cluster.close()))
			}
			data := cluster.data
			_, startErr := cluster.start(row.ctx, row.settings...)
			process := cluster.process
			closeErr := cluster.close()
			if startErr == nil || process == nil {
				t.Fatalf("the server started: %v", closeErr)
			}
			select {
			case <-process.done:
			default:
				t.Errorf("the server still runs after its cluster closed: start %v, close %v", startErr, closeErr)
			}
			if _, err := os.Stat(data); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the closed cluster's data remains: %v (close: %v)", err, closeErr)
			}
			if !refusesConnections(cluster.address()) {
				t.Errorf("the closed cluster's address %s does not refuse a connection", cluster.address())
			}
			log, err := os.ReadFile(cluster.log)
			if err != nil || !strings.Contains(string(log), row.log) {
				t.Errorf("the retained server log lacks %q: %v\n%s", row.log, err, log)
			}
		})
	}
}

func TestAKilledOwnersServerEnds(t *testing.T) {
	const owner, published = "DISPATCH_MIGRATION_LOCKS_KILLED_OWNER", "owned server "
	if os.Getenv(owner) == "1" {
		c := testChecker(t, io.Discard)
		release, err := c.server.hold(judgingContext(t))
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		fmt.Printf("\n%s%s\n", published, c.server.cluster.address())
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}
	t.Parallel()
	serverURL(t)
	ctx := judgingContext(t)
	postgres, err := ownedPostgres(ctx)
	if err != nil {
		t.Fatal(err)
	}
	scratch, err := os.MkdirTemp(postgres.root, "killed-owner-")
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, binary, "-test.run=^TestAKilledOwnersServerEnds$", "-test.count=1")
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(pair string) bool {
		key, _, _ := strings.Cut(pair, "=")
		return slices.Contains([]string{"XML_OUTPUT_FILE", "TESTBRIDGE_TEST_ONLY"}, key)
	}), owner+"=1", "GO_TEST_WRAP=0", "TEST_TMPDIR="+scratch)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	address := ""
	for lines := bufio.NewScanner(stdout); address == "" && lines.Scan(); {
		if named, ok := strings.CutPrefix(lines.Text(), published); ok {
			address = named
		}
	}
	reachable := address != "" && !refusesConnections(address)
	killErr := cmd.Process.Kill()
	_ = cmd.Wait()
	if !reachable || killErr != nil {
		t.Fatalf("the owner published no server that answers: address %q, kill %v\n%s", address, killErr, stderr.String())
	}
	testwait.Eventually(t, "the killed owner's server to end", func() bool { return refusesConnections(address) })
}

func refusesConnections(address string) bool {
	conn, err := net.Dial("tcp", address)
	if err == nil {
		_ = conn.Close()
		return false
	}
	return errors.Is(err, syscall.ECONNREFUSED)
}
