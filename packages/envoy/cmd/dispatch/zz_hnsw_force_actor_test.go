//go:build hnswforce_hold

package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// forceHold is a forcing actor for the HNSW freeze rows, built only under the hnswforce_hold tag.
// On the server LEGION_TEST_PG_DSN names, it holds one transaction ID, X, open in the postgres
// database (the hold), and keeps a physical replication connection whose hot standby feedback sets
// that connection's xmin to X (the pin).
//
// PostgreSQL gives a new table the relfrozenxid of its creator's snapshot xmin, the oldest
// transaction ID running in any database, so each table a test makes on that server while X is
// the oldest running ID gets relfrozenxid X: the hold alone does that. A VACUUM's cutoff counts
// only the sessions of its own database, except a walsender connected to no database, whose xmin
// counts in every database: with the pin, every VACUUM there gets cutoff X, cannot advance such a
// table's relfrozenxid, and reports no new one. A test whose database is on another server meets
// neither.
type forceHold struct {
	pid       int
	pass      string
	dsn       string
	xid       uint64
	holder    pgx.Tx
	holderPID uint32
	monitor   *pgx.Conn
	sender    *pgconn.PgConn
	lsn       uint64
}

// forceBeat is the heartbeat interval: short enough that the Inventory row's window, about a
// second, holds several heartbeats.
const forceBeat = 100 * time.Millisecond

var forcePostgresEpoch = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

func init() {
	// A copy of this binary that a test starts as a Dispatch server runs main, not the tests.
	if os.Getenv(memoryTestServeEnv) == "1" || os.Getenv(iapFixtureServeEnv) == "1" {
		return
	}
	pass := os.Getenv("RT_PASS")
	if pass == "" {
		pass = "none"
	}
	h := &forceHold{pid: os.Getpid(), pass: pass}
	// init returns before TestMain runs, so whatever it establishes is in place before any test
	// makes a table, and the first heartbeat is written before any test starts.
	if err := h.hold(); err != nil {
		h.say("not established: %v", err)
		return
	}
	pinErr := h.pin()
	if err := h.instance(); err != nil {
		h.say("instance failed: %v", err)
	}
	if pinErr != nil {
		h.say("established xid=%d xid32=%d epoch=%d holder_backend=%d pin=unpinned pin_error=%q",
			h.xid, uint32(h.xid), uint32(h.xid>>32), h.holderPID, pinErr.Error())
	} else {
		h.say("established xid=%d xid32=%d epoch=%d holder_backend=%d pin=pinned pin_backend=%d",
			h.xid, uint32(h.xid), uint32(h.xid>>32), h.holderPID, h.sender.PID())
		go h.feed()
	}
	h.beatOnce(1)
	go h.beat()
}

func (h *forceHold) say(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "hnswforce: pid=%d pass=%s %s\n", h.pid, h.pass, fmt.Sprintf(format, args...))
}

// hold takes X and waits until it is the oldest running transaction ID. A hold it cannot complete
// it gives up at once, closing its connections, so X ends and nothing half-made stays.
func (h *forceHold) hold() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	h.dsn = os.Getenv("LEGION_TEST_PG_DSN")
	if h.dsn == "" {
		return errors.New("LEGION_TEST_PG_DSN is unset")
	}
	holder, err := forceConnect(ctx, h.dsn, "hnswforce holder")
	if err != nil {
		return fmt.Errorf("connect the holder: %w", err)
	}
	release := func(err error) error {
		_ = holder.Close(context.Background())
		if h.monitor != nil {
			_ = h.monitor.Close(context.Background())
			h.monitor = nil
		}
		return err
	}
	if h.holder, err = holder.Begin(ctx); err != nil {
		return release(fmt.Errorf("begin the holder's transaction: %w", err))
	}
	var full string
	if err := h.holder.QueryRow(ctx, `select pg_current_xact_id()::text`).Scan(&full); err != nil {
		return release(fmt.Errorf("take the held transaction ID: %w", err))
	}
	if h.xid, err = strconv.ParseUint(full, 10, 64); err != nil {
		return release(fmt.Errorf("read the held transaction ID %q: %w", full, err))
	}
	h.holderPID = holder.PgConn().PID()
	if h.monitor, err = forceConnect(ctx, h.dsn, "hnswforce monitor"); err != nil {
		return release(fmt.Errorf("connect the monitor: %w", err))
	}
	// Once no older ID runs, none can again while X runs, so from then on X is the xmin of every
	// snapshot on the server and the relfrozenxid of every table made there.
	if err := forceUntil(ctx, "X to be the oldest running transaction ID", func() (bool, error) {
		var oldest bool
		err := h.monitor.QueryRow(ctx, `select pg_snapshot_xmin(pg_current_snapshot()) = $1::text::xid8`, full).Scan(&oldest)
		return oldest, err
	}); err != nil {
		return release(err)
	}
	// A snapshot's xmax is one past the latest completed transaction ID, and an ID at or past xmax
	// is left out of its list of running IDs (procarray.c, GetSnapshotData). While X is the newest
	// ID, no snapshot lists it, so instance and the heartbeats would read it as not running. One ID
	// taken and committed after X puts X below every later xmax.
	if _, err := h.monitor.Exec(ctx, `select pg_current_xact_id()`); err != nil {
		return release(fmt.Errorf("commit one transaction ID after X: %w", err))
	}
	return nil
}

func forceConnect(ctx context.Context, dsn, name string) (*pgx.Conn, error) {
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		// pgx's parse error can quote the URL, password included.
		return nil, errors.New("the server URL does not parse")
	}
	config.RuntimeParams["application_name"] = name
	return pgx.ConnectConfig(ctx, config)
}

func forceUntil(ctx context.Context, what string, ready func() (bool, error)) error {
	for {
		ok, err := ready()
		if err != nil {
			return fmt.Errorf("wait for %s: %w", what, err)
		}
		if ok {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for %s: %w", what, ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// pin sets the pin, or, where it cannot, closes the replication connection so that no partial pin
// stays; the hold stands either way.
func (h *forceHold) pin() error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := h.startPin(ctx)
	if err != nil && h.sender != nil {
		_ = h.sender.Close(context.Background())
		h.sender = nil
	}
	return err
}

// startPin opens the replication connection, starts physical streaming at the server's current WAL
// position and sends feedback naming X, and returns once pg_stat_replication shows the walsender's
// xmin at X.
func (h *forceHold) startPin(ctx context.Context) error {
	config, err := pgconn.ParseConfig(h.dsn)
	if err != nil {
		return errors.New("the server URL does not parse")
	}
	// replication=true connects the walsender to no database, which is what makes PostgreSQL
	// count its xmin in every database's horizon. The login needs the REPLICATION attribute.
	config.RuntimeParams["replication"] = "true"
	config.RuntimeParams["application_name"] = "hnswforce pin"
	if h.sender, err = pgconn.ConnectConfig(ctx, config); err != nil {
		return fmt.Errorf("connect the replication connection: %w", err)
	}
	results, err := h.sender.Exec(ctx, "IDENTIFY_SYSTEM").ReadAll()
	if err != nil {
		return fmt.Errorf("IDENTIFY_SYSTEM: %w", err)
	}
	if len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) < 3 {
		return errors.New("IDENTIFY_SYSTEM answered no row of system, timeline and position")
	}
	row := results[0].Rows[0]
	timeline, position := string(row[1]), string(row[2])
	if h.lsn, err = forceParseLSN(position); err != nil {
		return err
	}
	frontend := h.sender.Frontend()
	frontend.Send(&pgproto3.Query{String: "START_REPLICATION PHYSICAL " + position + " TIMELINE " + timeline})
	if err := frontend.Flush(); err != nil {
		return fmt.Errorf("send START_REPLICATION: %w", err)
	}
	for started := false; !started; {
		msg, err := h.sender.ReceiveMessage(ctx)
		if err != nil {
			return fmt.Errorf("start streaming: %w", err)
		}
		switch msg := msg.(type) {
		case *pgproto3.CopyBothResponse:
			started = true
		case *pgproto3.ErrorResponse:
			return fmt.Errorf("START_REPLICATION: %s", msg.Message)
		}
	}
	if err := h.feedback(); err != nil {
		return err
	}
	want := strconv.FormatUint(uint64(uint32(h.xid)), 10)
	return forceUntil(ctx, "the walsender's xmin to be X", func() (bool, error) {
		var xmin *string
		err := h.monitor.QueryRow(ctx, `select backend_xmin::text from pg_stat_replication where pid = $1`,
			int32(h.sender.PID())).Scan(&xmin)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return err == nil && xmin != nil && *xmin == want, err
	})
}

// feedback sends a standby status update and hot standby feedback with xmin X and no catalog
// xmin; with no replication slot the walsender then sets its own xmin to X.
func (h *forceHold) feedback() error {
	now := uint64(time.Since(forcePostgresEpoch).Microseconds())
	status := []byte{'r'}
	for range 3 {
		status = binary.BigEndian.AppendUint64(status, h.lsn)
	}
	status = binary.BigEndian.AppendUint64(status, now)
	status = append(status, 0)
	feedback := []byte{'h'}
	feedback = binary.BigEndian.AppendUint64(feedback, now)
	feedback = binary.BigEndian.AppendUint32(feedback, uint32(h.xid))
	feedback = binary.BigEndian.AppendUint32(feedback, uint32(h.xid>>32))
	feedback = binary.BigEndian.AppendUint64(feedback, 0)
	frontend := h.sender.Frontend()
	frontend.Send(&pgproto3.CopyData{Data: status})
	frontend.Send(&pgproto3.CopyData{Data: feedback})
	if err := frontend.Flush(); err != nil {
		return fmt.Errorf("send feedback: %w", err)
	}
	return nil
}

// feed reads every message the walsender streams, so it never blocks on a full socket, and sends
// feedback each second and whenever the server asks for a reply, so wal_sender_timeout never ends
// the connection.
func (h *forceHold) feed() {
	next := time.Now().Add(time.Second)
	for {
		ctx, cancel := context.WithDeadline(context.Background(), next)
		msg, err := h.sender.ReceiveMessage(ctx)
		cancel()
		reply := false
		switch {
		case err != nil && !pgconn.Timeout(err):
			h.say("pin lost: %v", err)
			return
		case err == nil:
			switch msg := msg.(type) {
			case *pgproto3.CopyData:
				reply = h.read(msg.Data)
			case *pgproto3.ErrorResponse:
				h.say("pin lost: %s", msg.Message)
				return
			}
		}
		if reply || !time.Now().Before(next) {
			if err := h.feedback(); err != nil {
				h.say("pin lost: %v", err)
				return
			}
			next = time.Now().Add(time.Second)
		}
	}
}

// read moves the reported position past one streamed message ('w', WAL data; 'k', keepalive) and
// reports whether the server asked for a reply now.
func (h *forceHold) read(data []byte) bool {
	switch {
	case len(data) >= 25 && data[0] == 'w':
		h.lsn = max(h.lsn, binary.BigEndian.Uint64(data[1:9])+uint64(len(data)-25))
	case len(data) >= 18 && data[0] == 'k':
		h.lsn = max(h.lsn, binary.BigEndian.Uint64(data[1:9]))
		return data[17] == 1
	}
	return false
}

func (h *forceHold) beat() {
	tick := time.NewTicker(forceBeat)
	defer tick.Stop()
	for seq := 2; ; seq++ {
		<-tick.C
		h.beatOnce(seq)
	}
}

// beatOnce writes one heartbeat, read on the monitor, which holds no transaction ID: inside the
// holder's own transaction age(X) reads 0 and X is absent from its snapshot. Each call writes
// exactly one line, so the sequence numbers have no gaps.
func (h *forceHold) beatOnce(seq int) {
	xid32 := strconv.FormatUint(uint64(uint32(h.xid)), 10)
	full := strconv.FormatUint(h.xid, 10)
	var walsender int32
	if h.sender != nil {
		walsender = int32(h.sender.PID())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	var age, holders int64
	var running, oldest bool
	var xmin *string
	err := h.monitor.QueryRow(ctx, `select age($1::text::xid)::bigint,
		exists(select from pg_snapshot_xip(pg_current_snapshot()) x where x = $2::text::xid8),
		pg_snapshot_xmin(pg_current_snapshot()) = $2::text::xid8,
		(select backend_xmin::text from pg_stat_replication where pid = $3),
		(select count(*) from pg_stat_activity where backend_xmin = $1::text::xid)`,
		xid32, full, walsender).Scan(&age, &running, &oldest, &xmin, &holders)
	cancel()
	at := time.Now().UTC().Format(time.RFC3339Nano)
	if err != nil {
		h.say("hb seq=%d at=%s error=%q", seq, at, err.Error())
		return
	}
	pinned := "none"
	if xmin != nil {
		pinned = *xmin
	}
	h.say("hb seq=%d at=%s xid=%s age=%d running=%t oldest=%t pin_xmin=%s xmin_holders=%d",
		seq, at, xid32, age, running, oldest, pinned, holders)
}

// instance reads, once, the server the tests' databases are on, through the variable storetest
// reads (serverVariable): on a shared server it is the holder's own and its snapshot lists X; on a
// server of the tests' own it has another system identifier and port and lists no X.
func (h *forceHold) instance() error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	full := strconv.FormatUint(h.xid, 10)
	raw := os.Getenv(storetest.DatabaseURLEnv)
	if from := os.Getenv(storetest.DatabaseURLFromEnv); from != "" && os.Getenv(from) != "" {
		raw = os.Getenv(from)
	}
	server, err := url.Parse(raw)
	if raw == "" || err != nil {
		return errors.New("the tests' server variable is unset or does not parse")
	}
	server.Path = "/postgres"
	tests, err := forceConnect(ctx, server.String(), "hnswforce instance")
	if err != nil {
		return fmt.Errorf("connect the tests' server: %w", err)
	}
	defer tests.Close(ctx)
	var testsID, holderID string
	var testsPort, holderPort int32
	var listed bool
	if err := tests.QueryRow(ctx, `select system_identifier::text, inet_server_port(),
		exists(select from pg_snapshot_xip(pg_current_snapshot()) x where x = $1::text::xid8)
		from pg_control_system()`, full).Scan(&testsID, &testsPort, &listed); err != nil {
		return fmt.Errorf("read the tests' server: %w", err)
	}
	if err := h.monitor.QueryRow(ctx, `select system_identifier::text, inet_server_port() from pg_control_system()`).Scan(&holderID, &holderPort); err != nil {
		return fmt.Errorf("read the holder's server: %w", err)
	}
	h.say("instance holder_port=%d holder_system_identifier=%s tests_port=%d tests_system_identifier=%s xid_in_tests_snapshot=%t",
		holderPort, holderID, testsPort, testsID, listed)
	return nil
}

func forceParseLSN(text string) (uint64, error) {
	high, low, ok := strings.Cut(text, "/")
	if !ok {
		return 0, fmt.Errorf("WAL position %q is not <high>/<low>", text)
	}
	h, highErr := strconv.ParseUint(high, 16, 32)
	l, lowErr := strconv.ParseUint(low, 16, 32)
	if highErr != nil || lowErr != nil {
		return 0, fmt.Errorf("WAL position %q is not hexadecimal", text)
	}
	return h<<32 | l, nil
}
