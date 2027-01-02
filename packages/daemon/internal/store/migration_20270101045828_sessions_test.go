package store

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// Step 3 of the way back in the header of the actor_owners migration ends each session that was open on Agent
// Substrate's database at <end>, because an insert that is still on its way to the database commits only in the
// session that it was sent on. Each subtest makes that case with a stand-in for Agent Substrate's database: pgx sends
// the insert of CreateActor with a deadline of 1 s through a proxy that holds the insert's bytes, so the insert's
// session is idle with no transaction when step 3 runs. The proxy sends the bytes on after step 3. The login of the
// stand-in takes its role for writing with SET ROLE, as Agent Substrate's logins do, and the operator has
// pg_read_all_stats and pg_signal_backend, as step 3 asks. The statements of step 3 are read from the header.
func TestTheWayBackEndsTheSessionOfAnInsertStillOnItsWay(t *testing.T) {
	t.Parallel()
	clock, terminate, confirm := sessionStatements(t)
	roles := newStandInRoles(t)

	t.Run("step 3 ends the session, and the held insert never commits", func(t *testing.T) {
		t.Parallel()
		db := roles.standIn(t)
		late := db.lateInsert(t)
		operator := db.connect(t, roles.operator, "")
		end := readEnd(t, operator, clock, db.name)
		ended := readSessions(t, operator, atEnd(t, terminate, end))
		if !slices.ContainsFunc(ended, func(s stepSession) bool {
			return s.pid == late.pid && s.ended && s.user != nil && *s.user == roles.login
		}) {
			t.Fatalf("3b ended %v, want the session %d of %s, whose insert is on its way", ended, late.pid, roles.login)
		}
		testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "3c to return no row", func() bool {
			return len(readSessions(t, operator, atEnd(t, confirm, end))) == 0
		})
		if got := db.actors(t); !slices.Equal(got, []string{"warmup"}) {
			t.Fatalf("the actors after 3c are %q, want only warmup", got)
		}
		late.release(t)
		if got := db.actors(t); !slices.Equal(got, []string{"warmup"}) {
			t.Fatalf("the actors once the held insert reached the database are %q, want only warmup: its session had ended", got)
		}
	})

	// The control of the subtest above: without 3b the insert's session stays, 3c shows it, and the insert commits once
	// its bytes reach the database.
	t.Run("without 3b, 3c shows the session, and the held insert commits", func(t *testing.T) {
		t.Parallel()
		db := roles.standIn(t)
		late := db.lateInsert(t)
		operator := db.connect(t, roles.operator, "")
		end := readEnd(t, operator, clock, db.name)
		open := readSessions(t, operator, atEnd(t, confirm, end))
		if !slices.ContainsFunc(open, func(s stepSession) bool { return s.pid == late.pid && s.state != nil && *s.state == "idle" }) {
			t.Fatalf("3c without 3b returned %v, want the idle session %d, whose insert is on its way", open, late.pid)
		}
		late.release(t)
		if got := db.actors(t); !slices.Equal(got, []string{"actor-late", "warmup"}) {
			t.Fatalf("the actors once the held insert reached the database are %q, want actor-late and warmup", got)
		}
	})

	// A role without pg_read_all_stats sees another role's session with no backend_start. 3b cannot pick it, and 3c
	// shows it only by its clause for a session with no backend_start: without that clause, 3c reads clean.
	t.Run("a reader without pg_read_all_stats sees the session in 3c with no backend_start", func(t *testing.T) {
		t.Parallel()
		db := roles.standIn(t)
		late := db.lateInsert(t)
		reader := db.connect(t, roles.reader, "")
		end := readEnd(t, reader, clock, db.name)
		if ended := readSessions(t, reader, atEnd(t, terminate, end)); len(ended) != 0 {
			t.Fatalf("3b as %s ended %v, want no session: the reader cannot see when a session began", roles.reader, ended)
		}
		hidden := readSessions(t, reader, atEnd(t, confirm, end))
		if !slices.ContainsFunc(hidden, func(s stepSession) bool { return s.pid == late.pid && s.start == nil }) {
			t.Fatalf("3c as %s returned %v, want the session %d with no backend_start", roles.reader, hidden, late.pid)
		}
		blind := strings.Replace(confirm, "backend_start is null or ", "", 1)
		if blind == confirm {
			t.Fatalf("3c has no clause for a session with no backend_start: %s", confirm)
		}
		if got := readSessions(t, reader, atEnd(t, blind, end)); len(got) != 0 {
			t.Fatalf("3c without its clause for a session with no backend_start returned %v, want no row", got)
		}
	})
}

// sessionStatements reads the statements of step 3 from the header of the actor_owners migration: 3a reads the
// database's name and clock, 3b ends each client session that began at or before <end>, and 3c confirms that each of
// them has exited.
func sessionStatements(t *testing.T) (clock, terminate, confirm string) {
	t.Helper()
	name, lines := headerLines(t)
	for _, line := range lines {
		var statement *string
		switch {
		case strings.HasPrefix(line, "select current_database(), clock_timestamp()"):
			statement = &clock
		case strings.HasPrefix(line, "select pid, ") && strings.Contains(line, " pg_terminate_backend(pid) from pg_stat_activity "):
			statement = &terminate
		case strings.HasPrefix(line, "select pid, ") && strings.Contains(line, " from pg_stat_activity "):
			statement = &confirm
		default:
			continue
		}
		if *statement != "" {
			t.Fatalf("the header of %s gives two statements of one part of step 3: %q and %q", name, *statement, line)
		}
		*statement = line
	}
	if clock == "" || terminate == "" || confirm == "" {
		t.Fatalf("the header of %s gives 3a %q, 3b %q and 3c %q, want each", name, clock, terminate, confirm)
	}
	return clock, terminate, confirm
}

// atEnd puts end in place of <end> in a statement of step 3.
func atEnd(t *testing.T, statement, end string) string {
	t.Helper()
	if !strings.Contains(statement, "<end>") {
		t.Fatalf("the statement has no <end>: %s", statement)
	}
	return strings.ReplaceAll(statement, "<end>", end)
}

// readEnd runs 3a and returns the database's clock as a literal for <end>.
func readEnd(t *testing.T, conn *pgx.Conn, clock, database string) string {
	t.Helper()
	var (
		name string
		now  time.Time
	)
	if err := conn.QueryRow(t.Context(), clock).Scan(&name, &now); err != nil {
		t.Fatalf("3a: %v", err)
	}
	if name != database {
		t.Fatalf("3a read the database %s, want %s", name, database)
	}
	return now.UTC().Format("2006-01-02 15:04:05.999999Z07:00")
}

// stepSession is a row of 3b or 3c: 3c has no column ended.
type stepSession struct {
	pid   int64
	user  *string
	state *string
	start *time.Time
	ended bool
}

func (s stepSession) String() string {
	text := func(p *string) string {
		if p == nil {
			return "null"
		}
		return *p
	}
	start := "null"
	if s.start != nil {
		start = s.start.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("{pid %d, user %s, state %s, backend_start %s, ended %t}", s.pid, text(s.user), text(s.state), start, s.ended)
}

func readSessions(t *testing.T, conn *pgx.Conn, statement string) []stepSession {
	t.Helper()
	rows, err := conn.Query(t.Context(), statement)
	if err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	defer rows.Close()
	var sessions []stepSession
	for rows.Next() {
		var s stepSession
		into := []any{&s.pid, &s.user, &s.state, &s.start}
		if len(rows.FieldDescriptions()) == 5 {
			into = append(into, &s.ended)
		}
		if err := rows.Scan(into...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
		sessions = append(sessions, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	return sessions
}

// standInRoles are the roles of a stand-in for Agent Substrate's database, with names of their own for each run. The
// login takes the role writer with SET ROLE when it connects.
type standInRoles struct {
	login, writer, operator, reader string
	password                        string
}

func newStandInRoles(t *testing.T) *standInRoles {
	t.Helper()
	suffix := randomSuffix(t)
	r := &standInRoles{
		login:    "standin_login_" + suffix,
		writer:   "standin_writer_" + suffix,
		operator: "standin_operator_" + suffix,
		reader:   "standin_reader_" + suffix,
		password: randomSuffix(t),
	}
	config, err := pgxpool.ParseConfig(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.Database = "postgres"
	admin, err := pgx.ConnectConfig(t.Context(), config.ConnConfig)
	if err != nil {
		t.Fatalf("connect to the database postgres: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := testwait.TeardownContext(t)
		defer cancel()
		if _, err := admin.Exec(ctx, "drop role if exists "+strings.Join([]string{r.login, r.writer, r.operator, r.reader}, ", ")); err != nil {
			t.Errorf("drop the roles of the stand-in: %v", err)
		}
		_ = admin.Close(ctx)
	})
	for _, statement := range []string{
		"create role " + r.writer + " nologin",
		"create role " + r.login + " login password '" + r.password + "'",
		"grant " + r.writer + " to " + r.login,
		"alter role " + r.login + " set role = '" + r.writer + "'",
		"create role " + r.operator + " login password '" + r.password + "'",
		"grant pg_read_all_stats, pg_signal_backend to " + r.operator,
		"create role " + r.reader + " login password '" + r.password + "'",
	} {
		if _, err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v (the test needs a login that can make roles and grant pg_read_all_stats and pg_signal_backend)", statement, err)
		}
	}
	return r
}

// standIn is a database of its own with the table actors, as Agent Substrate's database has.
type standIn struct {
	roles  *standInRoles
	name   string
	config *pgx.ConnConfig
}

func (r *standInRoles) standIn(t *testing.T) *standIn {
	t.Helper()
	config, err := pgxpool.ParseConfig(emptyDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgx.ConnectConfig(t.Context(), config.ConnConfig)
	if err != nil {
		t.Fatalf("connect to the stand-in: %v", err)
	}
	defer func() { _ = admin.Close(context.Background()) }()
	for _, statement := range []string{
		"create table actors (name text primary key)",
		"grant select, insert on actors to " + r.writer,
		"grant select on actors to " + r.operator + ", " + r.reader,
	} {
		if _, err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	return &standIn{roles: r, name: config.ConnConfig.Database, config: config.ConnConfig}
}

// connect connects to the stand-in as user, through the proxy at address where it is not empty.
func (d *standIn) connect(t *testing.T, user, address string) *pgx.Conn {
	t.Helper()
	config := d.config.Copy()
	config.User, config.Password = user, d.roles.password
	if address != "" {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			t.Fatal(err)
		}
		number, err := strconv.ParseUint(port, 10, 16)
		if err != nil {
			t.Fatal(err)
		}
		config.Host, config.Port, config.TLSConfig, config.Fallbacks = host, uint16(number), nil, nil
	}
	conn, err := pgx.ConnectConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("connect to the stand-in as %s: %v", user, err)
	}
	t.Cleanup(func() {
		ctx, cancel := testwait.TeardownContext(t)
		defer cancel()
		_ = conn.Close(ctx)
	})
	return conn
}

// actors reads the names in the table actors, as the test's own login: the stand-in for GetActor.
func (d *standIn) actors(t *testing.T) []string {
	t.Helper()
	conn, err := pgx.ConnectConfig(t.Context(), d.config)
	if err != nil {
		t.Fatalf("connect to the stand-in: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	rows, err := conn.Query(t.Context(), "select name from actors order by name")
	if err != nil {
		t.Fatalf("read the actors: %v", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the actors: %v", err)
	}
	return names
}

// lateInsert is an insert of the actor actor-late whose deadline has passed while a proxy held its bytes on their way
// to the database.
type lateInsert struct {
	pid   int64
	proxy *holdingProxy
}

// lateInsert inserts warmup as the login through a proxy, and then actor-late with a deadline of 1 s, which passes
// while the proxy holds the insert's bytes. It returns once pgx has sent its cancel of the insert, which reaches the
// session while the session is idle.
func (d *standIn) lateInsert(t *testing.T) *lateInsert {
	t.Helper()
	proxy := startHoldingProxy(t, net.JoinHostPort(d.config.Host, strconv.Itoa(int(d.config.Port))), "actor-late")
	client := d.connect(t, d.roles.login, proxy.address)
	const insert = "insert into actors (name) values ($1)"
	if _, err := client.Exec(t.Context(), insert, "warmup"); err != nil {
		t.Fatalf("insert warmup as %s: %v", d.roles.login, err)
	}
	pid := int64(client.PgConn().PID())
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := client.Exec(ctx, insert, "actor-late"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the insert of actor-late whose bytes the proxy holds returned %v, want its deadline", err)
	}
	testwait.ReceiveWithin(t, 10*time.Second, "the proxy's hold of the insert of actor-late", "pgx sent it before its deadline", proxy.held)
	testwait.ReceiveWithin(t, 10*time.Second, "the cancel of the insert", "pgx sends it once the deadline passed", proxy.cancelled)
	return &lateInsert{pid: pid, proxy: proxy}
}

// release sends the held bytes on, on the connection that the insert was sent on, and returns once that connection has
// ended both ways: when an insert that runs has committed.
func (l *lateInsert) release(t *testing.T) {
	t.Helper()
	l.proxy.releaseHeld()
	testwait.ReceiveWithin(t, 10*time.Second, "the end of the held insert's connection", "the proxy sent the held bytes on", l.proxy.settled)
}

// cancelRequestCode opens a cancel request of the Postgres protocol, in place of the protocol version.
const cancelRequestCode = 80877102

// holdingProxy passes connections to Postgres, and holds the first chunk that a client sends with marker in it until
// releaseHeld. A cancel request passes at once, on a connection of its own. Once Postgres ends a connection, the proxy
// ends the client's side too, as a proxy does: pgx, closing a connection after a deadline, reads until the end.
type holdingProxy struct {
	address   string
	marker    []byte
	holding   atomic.Bool
	held      chan struct{}
	release   chan struct{}
	cancelled chan struct{}
	settled   chan struct{}
	released  sync.Once
	cancel    sync.Once
}

func startHoldingProxy(t *testing.T, upstream, marker string) *holdingProxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the proxy: %v", err)
	}
	p := &holdingProxy{address: listener.Addr().String(), marker: []byte(marker), held: make(chan struct{}),
		release: make(chan struct{}), cancelled: make(chan struct{}), settled: make(chan struct{})}
	var (
		mu     sync.Mutex
		conns  []net.Conn
		closed bool
		wg     sync.WaitGroup
	)
	t.Cleanup(func() {
		_ = listener.Close()
		p.releaseHeld()
		mu.Lock()
		closed = true
		for _, conn := range conns {
			_ = conn.Close()
		}
		mu.Unlock()
		wg.Wait()
	})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", upstream)
			if err != nil {
				_ = client.Close()
				continue
			}
			mu.Lock()
			if closed {
				mu.Unlock()
				_ = client.Close()
				_ = server.Close()
				return
			}
			conns = append(conns, client, server)
			wg.Add(1)
			mu.Unlock()
			go func() {
				defer wg.Done()
				p.relay(client, server)
			}()
		}
	}()
	return p
}

func (p *holdingProxy) releaseHeld() { p.released.Do(func() { close(p.release) }) }

func (p *holdingProxy) relay(client, server net.Conn) {
	defer func() { _ = client.Close() }()
	defer func() { _ = server.Close() }()
	var start [8]byte
	if _, err := io.ReadFull(client, start[:]); err != nil {
		return
	}
	if _, err := server.Write(start[:]); err != nil {
		return
	}
	if binary.BigEndian.Uint32(start[4:]) == cancelRequestCode {
		if _, err := io.CopyN(server, client, int64(binary.BigEndian.Uint32(start[:4]))-8); err != nil {
			return
		}
		// Postgres closes the connection of a cancel request once it has sent the cancel on.
		_, _ = io.Copy(io.Discard, server)
		p.cancel.Do(func() { close(p.cancelled) })
		return
	}
	toClient := make(chan struct{})
	go func() {
		defer close(toClient)
		defer func() { _ = client.Close() }()
		buffer := make([]byte, 64<<10)
		for {
			n, err := server.Read(buffer)
			if n > 0 {
				// The client may be gone: read on until the server ends the connection.
				_, _ = client.Write(buffer[:n])
			}
			if err != nil {
				return
			}
		}
	}()
	holds := false
	buffer := make([]byte, 64<<10)
	for {
		n, err := client.Read(buffer)
		if n > 0 {
			if !holds && bytes.Contains(buffer[:n], p.marker) && p.holding.CompareAndSwap(false, true) {
				holds = true
				close(p.held)
				<-p.release
			}
			if _, err := server.Write(buffer[:n]); err != nil {
				break
			}
		}
		if err != nil {
			break
		}
	}
	if tcp, ok := server.(*net.TCPConn); ok {
		_ = tcp.CloseWrite()
	}
	<-toClient
	if holds {
		close(p.settled)
	}
}
