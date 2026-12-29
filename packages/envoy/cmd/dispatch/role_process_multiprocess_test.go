//go:build multiprocess

package main

import (
	"maps"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const roleJobsLog = "dispatch: jobs"

func startTaggedRole(t *testing.T, database *store.Store, tag, setting string, options dispatchOptions) *dispatchProcess {
	t.Helper()
	address := testdb.WithApplicationName(t, databaseURLOf(t, database), tag)
	options.Env = maps.Clone(options.Env)
	if options.Env == nil {
		options.Env = make(map[string]string)
	}
	if setting == "" {
		options.Without = append(options.Without, "DISPATCH_ROLES")
	} else {
		options.Env["DISPATCH_ROLES"] = setting
	}
	p := startDispatchProcessWith(t, address, options)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s (%s):\n%s", dispatchOutputHeading, tag, p.Output.String())
		}
	})
	return p
}

var roleLogField = regexp.MustCompile(`(?:^| )([^ =]+)=("(?:[^"\\]|\\.)*"|[^ ]*)`)

func roleLogFields(t *testing.T, p *dispatchProcess, message string) map[string]string {
	t.Helper()
	p.WaitForOutput(t, "msg="+strconv.Quote(message))
	for line := range strings.SplitSeq(p.Output.String(), "\n") {
		if !strings.Contains(line, " msg="+strconv.Quote(message)) {
			continue
		}
		fields := make(map[string]string)
		for _, match := range roleLogField.FindAllStringSubmatch(line, -1) {
			value := match[2]
			if strings.HasPrefix(value, `"`) {
				var err error
				value, err = strconv.Unquote(value)
				if err != nil {
					t.Fatalf("decode %s field in %q: %v", match[1], line, err)
				}
			}
			fields[match[1]] = value
		}
		if fields["msg"] == message {
			delete(fields, "time")
			return fields
		}
	}
	t.Fatalf("no %q log line", message)
	return nil
}

func roleRegistryInstance(t *testing.T, database *store.Store, p *dispatchProcess) string {
	t.Helper()
	id := roleLogFields(t, p, "dispatch: registered this server process")["instance"]
	if id == "" || !roleRegistryHas(t, database, id) {
		t.Fatalf("server_processes has no row for instance %q", id)
	}
	return id
}

func roleRegistryHas(t *testing.T, database *store.Store, id string) bool {
	t.Helper()
	var present bool
	if err := database.Pool.QueryRow(testwait.Context(t), `
		select exists (select 1 from server_processes where $1 = '' or instance::text = $1)
	`, id).Scan(&present); err != nil {
		t.Fatalf("read server_processes: %v", err)
	}
	return present
}

func (p *dispatchProcess) signal(t *testing.T, sig syscall.Signal) time.Time {
	t.Helper()
	at := time.Now()
	if err := p.Cmd.Process.Signal(sig); err != nil {
		t.Fatalf("send %v to the process: %v", sig, err)
	}
	return at
}
