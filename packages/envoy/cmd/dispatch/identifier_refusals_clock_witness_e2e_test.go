//go:build e2e

package main

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// identifierClockOrigin is the fixed start every harness monotonic reading counts from.
var identifierClockOrigin = time.Now()

// identifierReadHarnessClock reads the harness's clock: the wall reading time.Now takes from the
// kernel's CLOCK_REALTIME and, beside it, the monotonic reading the same call carries.
func identifierReadHarnessClock() identifierClockReading {
	now := time.Now()
	return identifierClockReading{Source: identifierHarnessClockSource, Wall: now.Round(0).UTC(), Mono: now.Sub(identifierClockOrigin)}
}

// identifierDatabaseInstanceColumns reads which PostgreSQL instance and database the connection
// that runs it reached.
const identifierDatabaseInstanceColumns = `(select system_identifier from pg_control_system())::text,
	coalesce(host(inet_server_addr()), ''), coalesce(inet_server_port(), 0), pg_postmaster_start_time(), current_database()`

// readDatabaseClock reads the database's clock_timestamp() on a connection of the harness's own
// pool, with clock_timestamp()'s own text and the instance the same statement ran on.
func (s *identifierRoleStack) readDatabaseClock(t *testing.T) identifierClockReading {
	t.Helper()
	instance := &identifierDatabaseInstance{}
	reading := identifierClockReading{Source: identifierDatabaseClockSource, Instance: instance}
	var started time.Time
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.Pool.QueryRow(ctx, `select c, c::text, `+identifierDatabaseInstanceColumns+` from (select clock_timestamp() as c) clock`).Scan(
		&reading.Wall, &reading.Raw, &instance.SystemIdentifier, &instance.ServerAddr, &instance.ServerPort, &started, &instance.Database); err != nil {
		t.Fatalf("%s read the database's clock_timestamp(): %v", s.Role, err)
	}
	reading.Wall = reading.Wall.UTC()
	instance.PostmasterStart = started.UTC().Format(time.RFC3339Nano)
	return reading
}

func identifierDSNTargetOf(config *pgx.ConnConfig) identifierDSNTarget {
	return identifierDSNTarget{HostSHA256: sha256HexString(config.Host), Port: config.Port, Database: config.Database}
}

// identifierRecordProcessAlignment records, once proc is healthy, what aligns the harness's clock
// to proc's: proc is the harness's own child on the same kernel, the time namespace of each, and
// three GET /healthz calls between harness readings, whose Date net/http writes from proc's own
// time.Now. It also records the DATABASE_URL in proc's own environment, as where it connects, the
// identity of the instance a connection made from that DSN reaches, and the Go release that built
// proc's running executable. The record is retained as JSON in the run's evidence directory.
func identifierRecordProcessAlignment(t *testing.T, role, commit string, proc *dispatchProcess) *identifierProcessAlignment {
	t.Helper()
	pid := proc.Cmd.Process.Pid
	record := &identifierProcessAlignment{Role: role, BuildCommit: commit, HarnessPID: os.Getpid(), DispatchPID: pid,
		HarnessTimeNamespace:  identifierTimeNamespace("/proc/self/ns/time"),
		DispatchTimeNamespace: identifierTimeNamespace(fmt.Sprintf("/proc/%d/ns/time", pid))}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		t.Fatalf("%s read the Dispatch process's stat: %v", role, err)
	}
	// The command name can hold spaces and parentheses; after its last ')' come the state and then
	// the parent's pid.
	fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
	if len(fields) < 2 {
		t.Fatalf("%s the Dispatch process's stat names no parent", role)
	}
	if record.DispatchPPID, err = strconv.Atoi(fields[1]); err != nil {
		t.Fatalf("%s read the Dispatch process's parent: %v", role, err)
	}
	release, err := os.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil {
		t.Fatalf("%s read the kernel release: %v", role, err)
	}
	record.KernelRelease = strings.TrimSpace(string(release))
	info, err := buildinfo.ReadFile(fmt.Sprintf("/proc/%d/exe", pid))
	if err != nil {
		t.Fatalf("%s read the build information of the running Dispatch executable: %v", role, err)
	}
	record.GoVersion = info.GoVersion
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	for range 3 {
		before := identifierReadHarnessClock()
		response, err := client.Get(proc.url("/healthz"))
		if err != nil {
			t.Fatalf("%s GET /healthz for the clock alignment record: %v", role, err)
		}
		_, err = io.Copy(io.Discard, response.Body)
		response.Body.Close()
		after := identifierReadHarnessClock()
		if err != nil {
			t.Fatalf("%s read /healthz for the clock alignment record: %v", role, err)
		}
		record.Healthz = append(record.Healthz, identifierHealthzBracket{Before: before, After: after,
			WallMinusMono: after.Wall.Sub(before.Wall) - (after.Mono - before.Mono),
			Status:        response.StatusCode, Date: response.Header.Get("Date")})
	}
	record.DatabaseDSN, record.DatabaseInstance = identifierProcessDatabase(t, role, pid)
	if err := record.processClockError(); err != nil {
		t.Errorf("%s clock alignment record of pid %d aligns no clock: %v", role, pid, err)
	}
	identifierRetainAlignment(t, record)
	return record
}

// identifierTimeNamespace is the time namespace a /proc ns link names, or why it names none: a
// kernel without time namespaces has no such link.
func identifierTimeNamespace(link string) string {
	target, err := os.Readlink(link)
	if err != nil {
		return "absent: " + err.Error()
	}
	return target
}

// identifierProcessDatabase is where the DATABASE_URL in pid's own environment connects, and the
// identity of the instance a connection made from it reaches. The DSN holds a credential, so it is
// neither kept nor printed.
func identifierProcessDatabase(t *testing.T, role string, pid int) (identifierDSNTarget, identifierDatabaseInstance) {
	t.Helper()
	environ, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		t.Fatalf("%s read the Dispatch process's environment: %v", role, err)
	}
	var dsn string
	for _, entry := range bytes.Split(environ, []byte{0}) {
		if value, ok := bytes.CutPrefix(entry, []byte("DATABASE_URL=")); ok {
			dsn = string(value)
			break
		}
	}
	if dsn == "" {
		t.Fatalf("%s the Dispatch process's environment names no DATABASE_URL", role)
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("%s the Dispatch process's DATABASE_URL does not parse", role)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("%s connect with the Dispatch process's DATABASE_URL: %v", role, err)
	}
	defer conn.Close(context.Background())
	var instance identifierDatabaseInstance
	var started time.Time
	if err := conn.QueryRow(ctx, `select `+identifierDatabaseInstanceColumns).Scan(
		&instance.SystemIdentifier, &instance.ServerAddr, &instance.ServerPort, &started, &instance.Database); err != nil {
		t.Fatalf("%s read the instance the Dispatch process's DATABASE_URL reaches: %v", role, err)
	}
	instance.PostmasterStart = started.UTC().Format(time.RFC3339Nano)
	return identifierDSNTargetOf(config), instance
}

func identifierRetainAlignment(t *testing.T, record *identifierProcessAlignment) {
	t.Helper()
	encoded, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("clock alignment record: %s", encoded)
	dir := strings.TrimSpace(os.Getenv(idRefEvidenceDirEnv))
	if dir == "" {
		return
	}
	label := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' {
			return r
		}
		return '-'
	}, record.Role)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("make the evidence directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("clock-alignment-%s-%d.json", label, record.DispatchPID)), append(encoded, '\n'), 0o644); err != nil {
		t.Fatalf("retain the clock alignment record: %v", err)
	}
}

// identifierClockBracket is the harness's reading, just before a request is written, of the clock
// that generates the mapped clock values its answer can carry: its own clock for a Dispatch
// process sample, the database's clock_timestamp() for a database sample.
type identifierClockBracket struct {
	stack    *identifierRoleStack
	method   string
	target   string
	what     string
	mapped   map[string]identifierMappedClock
	clock    identifierClock
	before   identifierClockReading
	exchange *identifierWitnessedExchange
}

func (s *identifierRoleStack) beginClockBracket(t *testing.T, method, target string) *identifierClockBracket {
	t.Helper()
	bracket := &identifierClockBracket{stack: s, method: method, target: target, mapped: identifierMappedClockPaths(method, target)}
	if len(bracket.mapped) == 0 {
		return bracket
	}
	parsed, err := url.ParseRequestURI(target)
	if err != nil {
		t.Fatalf("parse the bracketed request target: %v", err)
	}
	bracket.what = method + " " + parsed.Path
	for _, mapped := range bracket.mapped {
		bracket.clock = mapped.Clock
	}
	if bracket.clock == identifierClockDatabase {
		bracket.before = s.readDatabaseClock(t)
	} else {
		bracket.before = identifierReadHarnessClock()
	}
	return bracket
}

// exchanged records and answers, once the answer is read, the exchange its framing is read from
// (identifierWitnessedExchange): the framed route the request reached, the Accept-Encoding of the
// headers it was written with, the transfer coding the client reports for its answer, and the Go
// release of the answering process's alignment record, "" where the stack has none.
func (b *identifierClockBracket) exchanged(header http.Header, transferEncoding []string) *identifierWitnessedExchange {
	values, _ := headerValuesCanonical(header, "Accept-Encoding")
	b.exchange = &identifierWitnessedExchange{Route: identifierFramedRoute(b.method, b.target), TransferEncoding: slices.Clone(transferEncoding)}
	if len(values) > 0 {
		b.exchange.AcceptEncoding = values[0]
	}
	if b.stack.ClockAlignment != nil {
		b.exchange.GoVersion = b.stack.ClockAlignment.GoVersion
	}
	return b.exchange
}

// end reads the bracket's clock again just after the whole answer was read, and answers each
// mapped path of the answer with the witness the two readings make.
func (b *identifierClockBracket) end(t *testing.T) map[string]identifierClockValue {
	t.Helper()
	if len(b.mapped) == 0 {
		return nil
	}
	witness := &identifierClockWitness{Clock: b.clock, Before: b.before}
	if b.clock == identifierClockDatabase {
		witness.After = b.stack.readDatabaseClock(t)
		connected := identifierDSNTargetOf(b.stack.Pool.Config().ConnConfig)
		witness.WitnessDSN = &connected
		witness.Provenance = "clock_timestamp() bracket of " + b.what + " on the harness's own connection"
	} else {
		witness.After = identifierReadHarnessClock()
		witness.Provenance = "harness time.Now bracket of " + b.what
	}
	witness.DispatchPID = b.stack.Process.Cmd.Process.Pid
	witness.Exchange = b.exchange
	witness.Alignment = b.stack.ClockAlignment
	return identifierWitnessedClocks(b.mapped, witness)
}
