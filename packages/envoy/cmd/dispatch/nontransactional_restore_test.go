package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// restoreResponseGate is a PostgreSQL proxy that forwards every frame it reads, in both
// directions, byte for byte: it decodes client frames for inspection and never re-encodes one.
// On the connection whose CREATE INDEX CONCURRENTLY of the pending migration has completed, it
// holds the first server frame that answers the restore of session_authorization
// or role, and reads nothing more from that server until release. It records the connection that
// ran the build, the one whose restore it held, and the one that sent the store's version insert.
type restoreResponseGate struct {
	held     chan struct{}
	released chan struct{}
	stopped  chan struct{}
	failure  chan error
	release  func()
	wg       sync.WaitGroup

	mu                  sync.Mutex
	closing             bool
	conns               []net.Conn
	nextID              int
	buildConn           int
	restoreConn         int
	recordConn          int
	recordBeforeRelease bool
}

// fail reports the gate's first own failure to waitHeld; later ones add nothing.
func (g *restoreResponseGate) fail(err error) {
	select {
	case g.failure <- err:
	default:
	}
}

func (g *restoreResponseGate) track(conn net.Conn) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closing {
		conn.Close()
		return false
	}
	g.conns = append(g.conns, conn)
	return true
}

// startRestoreResponseGate puts a restoreResponseGate in front of the server dsn names and
// returns it with dsn rewritten to reach the gate, sslmode=disable so the frames are plaintext.
func startRestoreResponseGate(t *testing.T, dsn string, migration pgmigrate.Migration) (*restoreResponseGate, string) {
	t.Helper()
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	network, upstream := pgconn.NetworkAddress(config.Host, config.Port)
	ctx, cancel := context.WithCancel(context.Background())
	released := make(chan struct{})
	g := &restoreResponseGate{
		held:     make(chan struct{}),
		released: released,
		stopped:  make(chan struct{}),
		failure:  make(chan error, 1),
		release:  sync.OnceFunc(func() { close(released) }),
	}
	address := listenPostgresProxy(t, func(client net.Conn) {
		g.mu.Lock()
		if g.closing {
			g.mu.Unlock()
			client.Close()
			return
		}
		g.nextID++
		id := g.nextID
		g.conns = append(g.conns, client)
		g.wg.Add(1)
		g.mu.Unlock()
		defer g.wg.Done()
		g.serve(ctx, client, network, upstream, id, migration)
	})
	// Registered after listenPostgresProxy's close of its listener, so it runs first: a client the
	// listener accepts after it finds closing set and starts nothing.
	t.Cleanup(func() {
		cancel()
		g.mu.Lock()
		g.closing = true
		close(g.stopped)
		for _, conn := range g.conns {
			conn.Close()
		}
		g.mu.Unlock()
		testwait.Returns(t, "the restore response gate's connections to end", g.wg.Wait)
	})
	proxied, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	proxied.Host = address
	query := proxied.Query()
	query.Set("sslmode", "disable")
	proxied.RawQuery = query.Encode()
	return g, proxied.String()
}

// restoreWireConnection is what the gate knows of one connection, which both its pumps read and
// write under mu. statements maps each prepared statement's name to its SQL, kept for the life of
// the connection: pgx sends the restore's set_config as a Bind of the statement PinSession
// prepared before the build.
type restoreWireConnection struct {
	mu         sync.Mutex
	statements map[string]string
	building   bool
	command    bool
	built      bool
	restoring  bool
	gated      bool
}

func (g *restoreResponseGate) serve(ctx context.Context, client net.Conn, network, upstream string, id int, migration pgmigrate.Migration) {
	defer client.Close()
	first, cancelRequest, err := restoreStartup(client)
	if err != nil {
		return
	}
	server, err := (&net.Dialer{}).DialContext(ctx, network, upstream)
	if err != nil {
		if ctx.Err() == nil {
			g.fail(fmt.Errorf("dial the restore gate's upstream: %w", err))
		}
		return
	}
	if !g.track(server) {
		return
	}
	defer server.Close()
	if _, err := server.Write(first); err != nil || cancelRequest {
		return
	}
	state := &restoreWireConnection{statements: make(map[string]string)}
	clientDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		defer server.Close()
		defer client.Close()
		for {
			frame, err := restoreFrame(client)
			if err != nil {
				return
			}
			if err := g.clientFrame(state, id, migration, frame); err != nil {
				g.fail(err)
				return
			}
			if _, err := server.Write(frame); err != nil {
				return
			}
		}
	}()
	// Closing both sockets ends the client pump too, whichever side stopped first.
	defer func() {
		server.Close()
		client.Close()
		<-clientDone
	}()
	for {
		frame, err := restoreFrame(server)
		if err != nil {
			return
		}
		state.mu.Lock()
		if state.building && frame[0] == 'C' && string(frame[5:]) == "CREATE INDEX\x00" {
			state.command = true
		}
		if state.building && state.command && frame[0] == 'Z' {
			state.building, state.built = false, true
			g.mu.Lock()
			g.buildConn = id
			g.mu.Unlock()
		}
		hold := state.built && state.restoring && !state.gated
		if hold {
			state.gated = true
		}
		state.mu.Unlock()
		if hold {
			g.mu.Lock()
			if g.restoreConn == 0 {
				g.restoreConn = id
				close(g.held)
			}
			g.mu.Unlock()
			select {
			case <-g.released:
			case <-g.stopped:
				return
			case <-clientDone:
				return
			}
		}
		if _, err := client.Write(frame); err != nil {
			return
		}
	}
}

// restoreStartup reads the client's startup packet whole and answers it with the bytes it read.
// It refuses an SSLRequest or a GSSEncRequest with 'N', as a server without either does, and reads
// the packet that follows. A CancelRequest is reported, so the gate passes it straight upstream
// and holds nothing of it.
func restoreStartup(client net.Conn) ([]byte, bool, error) {
	for {
		var length [4]byte
		if _, err := io.ReadFull(client, length[:]); err != nil {
			return nil, false, err
		}
		size := binary.BigEndian.Uint32(length[:])
		if size < 8 || size > maxPostgresFirstMessage {
			return nil, false, fmt.Errorf("invalid PostgreSQL startup length %d", size)
		}
		packet := make([]byte, int(size))
		copy(packet, length[:])
		if _, err := io.ReadFull(client, packet[4:]); err != nil {
			return nil, false, err
		}
		message, err := pgproto3.NewBackend(bytes.NewReader(packet), nil).ReceiveStartupMessage()
		if err != nil {
			return nil, false, err
		}
		switch message.(type) {
		case *pgproto3.SSLRequest, *pgproto3.GSSEncRequest:
			if _, err := client.Write([]byte{'N'}); err != nil {
				return nil, false, err
			}
		case *pgproto3.CancelRequest:
			return packet, true, nil
		case *pgproto3.StartupMessage:
			return packet, false, nil
		default:
			return nil, false, fmt.Errorf("unexpected PostgreSQL startup message %T", message)
		}
	}
}

// restoreFrame reads one message after the startup packet, either direction, as it came: its type
// byte, its int32 length, which counts itself, and the length less four bytes of payload.
func restoreFrame(src io.Reader) ([]byte, error) {
	var header [5]byte
	if _, err := io.ReadFull(src, header[:]); err != nil {
		return nil, err
	}
	length := binary.BigEndian.Uint32(header[1:])
	if length < 4 {
		return nil, fmt.Errorf("invalid PostgreSQL frame length %d", length)
	}
	frame := make([]byte, int(length)+1)
	copy(frame, header[:])
	_, err := io.ReadFull(src, frame[5:])
	return frame, err
}

// clientFrame reads one client frame on connection id before the gate forwards it: the build's
// Query or Bind, the restore's Bind once the build completed, and the version insert's Bind.
// pgx sends a statement with no arguments as a Query and one with arguments as a Bind of a
// statement a Parse named, the version insert's an unnamed one (pgx.QueryExecModeExec).
func (g *restoreResponseGate) clientFrame(state *restoreWireConnection, id int, migration pgmigrate.Migration, frame []byte) error {
	state.mu.Lock()
	defer state.mu.Unlock()
	var sql string
	var bind pgproto3.Bind
	switch frame[0] {
	case 'Q':
		var message pgproto3.Query
		if err := message.Decode(frame[5:]); err != nil {
			return err
		}
		sql = message.String
	case 'P':
		var message pgproto3.Parse
		if err := message.Decode(frame[5:]); err != nil {
			return err
		}
		state.statements[message.Name] = message.Query
		return nil
	case 'B':
		if err := bind.Decode(frame[5:]); err != nil {
			return err
		}
		sql = state.statements[bind.PreparedStatement]
	default:
		return nil
	}
	if sql == migration.SQL {
		state.building = true
	}
	if state.built && sql == "select set_config($1, $2, false)" && len(bind.Parameters) == 2 &&
		(string(bind.Parameters[0]) == "session_authorization" || string(bind.Parameters[0]) == "role") {
		state.restoring = true
	}
	if strings.HasPrefix(sql, `insert into "schema_migrations" (version, name, checksum, applied_checksum)`) && boundVersion(bind) == int64(migration.Version) {
		g.mu.Lock()
		g.recordConn = id
		select {
		case <-g.released:
		default:
			g.recordBeforeRelease = true
		}
		g.mu.Unlock()
	}
	return nil
}

// boundVersion is the first parameter of bind as a bigint, in text or binary format, and 0 when
// it is neither.
func boundVersion(bind pgproto3.Bind) int64 {
	if len(bind.Parameters) == 0 {
		return 0
	}
	value := bind.Parameters[0]
	if len(bind.ParameterFormatCodes) > 0 && bind.ParameterFormatCodes[0] == 1 {
		if len(value) != 8 {
			return 0
		}
		return int64(binary.BigEndian.Uint64(value))
	}
	version, err := strconv.ParseInt(string(value), 10, 64)
	if err != nil {
		return 0
	}
	return version
}

// waitHeld waits until the gate holds the restore's response, failing at once where the gate
// failed or the process exited without that.
func (g *restoreResponseGate) waitHeld(t *testing.T, process *dispatchProcess) {
	t.Helper()
	testwait.Until(t, "the restore response after the successful index build to be held", func() (bool, bool) {
		select {
		case <-g.held:
			return true, true
		default:
		}
		select {
		case err := <-g.failure:
			t.Fatalf("restore response gate: %v", err)
		case <-process.Exited:
			t.Fatalf("Dispatch exited before its restore response was held: %v", process.Cmd.ProcessState)
		default:
		}
		return false, false
	})
}

// pendingRestore is a database on which this tree's migrations are recorded but one, the newest
// embedded concurrent index build, whose index and version row were removed out of band.
type pendingRestore struct {
	dsn       string
	observer  *pgx.Conn
	migration pgmigrate.Migration
	index     string
}

// createdIndex reads the index name of a concurrent build's statement.
var createdIndex = regexp.MustCompile(`(?im)^create index concurrently if not exists ([a-z_][a-z_0-9]*)\s`)

// pendingRestoreName is the concurrent index build the restore test removes and Dispatch builds
// again, named rather than found as the newest build, so a later migration does not change which
// build the test reads: events_created_at, a plain index of events, which every schema keeps.
const pendingRestoreName = "20261120004317_events_created_at.up.sql"

// pendingRestoreMigration clones Open's template and closes the clone's pool, so Dispatch boots a
// zero-Deadline store of its own on it with no deadline of the setup store's. On a connection of
// its own it then drops pendingRestoreName's index and deletes that version's row, and reads both
// gone.
func pendingRestoreMigration(t *testing.T) pendingRestore {
	t.Helper()
	ctx := testwait.Context(t)
	migrations, err := pgmigrate.LoadBuilt(store.Migrations(), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	var pending pendingRestore
	for _, migration := range migrations {
		if migration.Name != pendingRestoreName {
			continue
		}
		match := createdIndex.FindStringSubmatch(migration.SQL)
		if !migration.NonTransactional || match == nil {
			t.Fatalf("embedded migration %s is no concurrent index build", pendingRestoreName)
		}
		pending.migration, pending.index = migration, match[1]
	}
	if pending.index == "" {
		t.Fatalf("no embedded migration is named %s", pendingRestoreName)
	}
	database := storetest.Open(t)
	pending.dsn = database.Pool.Config().ConnString()
	database.Pool.Close()
	pending.observer, err = pgx.Connect(ctx, pending.dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pending.observer.Close(context.Background()) })
	if _, err := pending.observer.Exec(ctx, "drop index if exists "+pgx.Identifier{"public", pending.index}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	tag, err := pending.observer.Exec(ctx, "delete from schema_migrations where version = $1", pending.migration.Version)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("delete the version row of %s: %v, %v", pending.migration.Name, tag, err)
	}
	var exists bool
	if err := pending.observer.QueryRow(ctx, "select to_regclass($1) is not null", "public."+pending.index).Scan(&exists); err != nil || exists {
		t.Fatalf("index %s still exists before the boot: %t, %v", pending.index, exists, err)
	}
	pending.requireVersionAbsent(t)
	return pending
}

func (p pendingRestore) requireVersionAbsent(t *testing.T) {
	t.Helper()
	var exists bool
	if err := p.observer.QueryRow(testwait.Context(t), "select exists(select 1 from schema_migrations where version = $1)", p.migration.Version).Scan(&exists); err != nil || exists {
		t.Fatalf("version %d of %s is recorded (%t, %v), want none until its restore succeeds", p.migration.Version, p.migration.Name, exists, err)
	}
}

// startRestoreBoot starts Dispatch on the database through a gate, with no test deadline of the
// store's, and logs its output if the row fails.
func startRestoreBoot(t *testing.T, pending pendingRestore) (*restoreResponseGate, *dispatchProcess) {
	t.Helper()
	gate, proxied := startRestoreResponseGate(t, pending.dsn, pending.migration)
	process := startDispatchProcessWith(t, proxied, dispatchOptions{})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s\n%s", dispatchOutputHeading, process.Output.String())
		}
	})
	return gate, process
}

// heldPastCleanupTimeout outlasts pgmigrate's one-second diagnosisCleanupTimeout cleanup bound,
// written independently of that constant.
const heldPastCleanupTimeout = 1500 * time.Millisecond

// A real Dispatch boot applies a pending concurrent index build through Store.Migrate on its own
// zero-Deadline store, and the gate holds the response to its restore of session settings.
// success_records_after_release holds it past the one-second cleanup bound: the index is
// valid and the version unrecorded meanwhile, and after release the store records the embedded
// identity on the connection that built and restored, and the process serves.
// sigterm_cancels_in_flight_restore sends SIGTERM with the restore held: startup's signal context
// cancels it, the boot fails naming the restore's cancellation, and no version is recorded.
//
//nolint:paralleltest // the success arm holds a quiet window (heldPastCleanupTimeout, 1.5 s) in which the old one-second restore bound would end the boot, and load from parallel tests could let that exit land past the window.
func TestDispatchBootRestoresAndRecordsNonTransactionalMigrationPastCleanupTimeout(t *testing.T) {
	t.Run("success_records_after_release", func(t *testing.T) {
		pending := pendingRestoreMigration(t)
		gate, process := startRestoreBoot(t, pending)
		gate.waitHeld(t, process)
		testwait.Quiet(t, "Dispatch's exit with its successful restore held", process.Exited, heldPastCleanupTimeout,
			"the process runs its restore on the real clock and caller context, so only time passing past the one-second cleanup bound reaches it")
		var valid bool
		if err := pending.observer.QueryRow(testwait.Context(t), "select exists(select 1 from pg_index where indexrelid = to_regclass($1) and indisvalid)", "public."+pending.index).Scan(&valid); err != nil || !valid {
			t.Fatalf("index %s with its restore held is valid: %t, %v; want a valid index", pending.index, valid, err)
		}
		pending.requireVersionAbsent(t)
		select {
		case <-process.Exited:
			t.Fatalf("Dispatch exited while the valid index's restore was still held: %v", process.Cmd.ProcessState)
		default:
		}
		gate.release()
		process.waitHealthy(t)
		var version int
		var name, checksum, applied string
		if err := pending.observer.QueryRow(testwait.Context(t), "select version, name, checksum, applied_checksum from schema_migrations where version = $1", pending.migration.Version).Scan(&version, &name, &checksum, &applied); err != nil {
			t.Fatalf("read the version row after release: %v", err)
		}
		identity := pending.migration.RecordedIdentity()
		if version != pending.migration.Version || name != identity.Name || checksum != identity.Checksum || applied != pending.migration.Checksum {
			t.Fatalf("recorded (%d, %q, %q, %q), want the embedded (%d, %q, %q, %q)", version, name, checksum, applied, pending.migration.Version, identity.Name, identity.Checksum, pending.migration.Checksum)
		}
		gate.mu.Lock()
		build, restore, record, early := gate.buildConn, gate.restoreConn, gate.recordConn, gate.recordBeforeRelease
		gate.mu.Unlock()
		if build == 0 || restore != build || record != build || early {
			t.Fatalf("connections: build %d, held restore %d, version insert %d, insert before release %t; want one connection, and the insert after release", build, restore, record, early)
		}
		t.Logf("held past %s: index %s valid, version %d unrecorded; after release recorded (%q, %s) on connection %d, which built and restored", heldPastCleanupTimeout, pending.index, pending.migration.Version, name, checksum, build)
	})
	t.Run("sigterm_cancels_in_flight_restore", func(t *testing.T) {
		pending := pendingRestoreMigration(t)
		gate, process := startRestoreBoot(t, pending)
		gate.waitHeld(t, process)
		// At once, with the restore still held: a restore that outlived the signal would end at a
		// bound of its own, which is not the outcome.
		process.Terminate(t)
		process.WaitExit(t, "SIGTERM with its restore held")
		output := process.Output.String()
		if code := process.Cmd.ProcessState.ExitCode(); code != 1 {
			t.Fatalf("Dispatch exited %d after SIGTERM with its restore held, want 1 from migration startup", code)
		}
		if !strings.Contains(output, `msg="dispatch: migrate database"`) || !strings.Contains(output, "restore") ||
			!strings.Contains(output, "context canceled") || strings.Contains(output, "context deadline exceeded") {
			t.Fatal("Dispatch's output does not fail migration startup on the restore's cancellation by SIGTERM, or names a deadline")
		}
		pending.requireVersionAbsent(t)
		gate.mu.Lock()
		record := gate.recordConn
		gate.mu.Unlock()
		if record != 0 {
			t.Fatalf("the store sent the version insert on connection %d after its restore was cancelled", record)
		}
		t.Logf("SIGTERM cancelled the held restore; exit 1 from migration startup, version %d unrecorded", pending.migration.Version)
	})
}
