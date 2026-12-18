//go:build e2e

package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// This file is part of the driver of scripts/e2e/legion-state-snapshot.sh
// (legion_state_snapshot_live_test.go): the stage of check k6, and its reads and its hold: a
// project's lane through its daemon's newest event, its cursor, its messages past the waiting cap
// and its moves compared move by move, which k6's negative control reads too, and the hold of a
// daemon's parts ledger (snapshotPartsHold).

// ---- k6 -----------------------------------------------------------------------------------------

// k6Beyond: Dispatch of this checkout with TESTS, whose address is typed and whose daemon runs the
// base build, and TESTU, which names no address and whose daemon runs this checkout's. Dispatch
// stopped; TESTS's daemon replaced by this checkout's, the body parts of its snapshot answers held
// after part 0; each issue moved 40 times; Dispatch started. While the parts of the read TESTS's
// daemon accepted are held, TESTS's issue moved 20 more times and GET daemon read; the parts
// released. Each project's messages that reached the waiting cap counted, a run of TESTU that
// counted 16 or fewer made again with more moves, and each issue's stored moves compared, move by
// move, with every move its daemon made.
func (r *snapshotRun) k6Beyond(tr *snapshotTranscript) {
	t := r.t
	d := r.startDispatch("k6", snapshotBuildHead)
	scratchProject(t, d.base, snapshotS, snapshotRepo)
	scratchProject(t, d.base, snapshotU, snapshotRepo)
	tr.say("Dispatch of this checkout on a database of its own; projects %s and %s", snapshotS, snapshotU)

	spec := r.daemonSpec(snapshotS, 2, r.listeners[snapshotBuildBase], r.proxy.url(), r.freePort(), filepath.Join(r.evidence, "daemon-TESTS-base.log"))
	r.hosted = startSnapshotHost(r, "TESTS's daemon of the base commit", spec)
	address := r.hosted.d.base
	tr.say("TESTS's daemon of the base commit serves %s in the base driver's process, its state through the base listener %s", address, spec.Envoy)
	mark := d.mark()
	if status, body := r.send(tr, "TESTS's address typed by hand", http.MethodPut, "/api/v1/projects/TESTS/legion/daemon", map[string]string{"state_url": address}); status != http.StatusOK {
		t.Fatalf("PUT /api/v1/projects/TESTS/legion/daemon answered %d %s", status, body)
	}
	r.awaitRecord(tr, mark, snapshotWholeReadLine, snapshotS, "the read of TESTS through its typed address", func(attrs map[string]string) bool {
		return attrs["ok"] == "true" && attrs["transport"] == "address"
	})
	if got := r.typedAddress(tr, "TESTS's setting while its daemon runs the base build", snapshotS); got != address {
		t.Fatalf("GET /api/v1/projects/TESTS/legion/daemon names %q; want the typed address %s", got, address)
	}
	s := r.createIssue(tr, "s1", snapshotS, "Invoice archive retention").Key
	r.move(tr, r.hosted, "admit", s)
	r.awaitPhases(tr, "TESTS's rows, recorded through its address", snapshotS, s, r.moves[s])

	r.testu = r.localDaemon(snapshotU, 2, r.listeners[snapshotBuildHead], r.proxy.url())
	r.testu.boot()
	tr.say("TESTU's daemon of this checkout serves %s, its state through the listener %s; TESTU names no address", r.testu.d.base, r.listeners[snapshotBuildHead])
	u := r.createIssue(tr, "u1", snapshotU, "Payout schedule digest").Key
	r.move(tr, r.testu, "admit", u)
	r.awaitPhases(tr, "TESTU's rows, recorded over the bus", snapshotU, u, r.moves[u])
	if setting := r.daemonSetting(tr, "TESTU's setting", snapshotU); setting != "null" {
		t.Fatalf("GET /api/v1/projects/TESTU/legion/daemon answered %s; want null", setting)
	}

	r.hosted.stop()
	r.hosted = nil
	head := spec
	head.Envoy = r.listeners[snapshotBuildHead]
	head.Log = filepath.Join(r.evidence, "daemon-TESTS-head.log")
	r.tests = newSnapshotDaemon(r.top, r.t, "TESTS's daemon of this checkout", head)
	holdPortAt(r.top, "127.0.0.1", head.Port)
	r.tests.holdState.Store(true)
	r.tests.boot()
	tr.say("TESTS's daemon of this checkout booted at %s over the same store, its state rows held in its outbox: a daemon's boot reads Dispatch, so it booted while Dispatch ran", r.tests.d.base)
	r.disp.halt()
	hold := r.holdParts(tr, head.Database, snapshotS)
	endS, endU := r.laneEnd(snapshotS), r.laneEnd(snapshotU)
	r.tests.holdState.Store(false)
	fromS, fromU := len(r.moves[s]), len(r.moves[u])
	r.toggle(tr, r.tests, s, snapshotStoppedMoves)
	r.toggle(tr, r.testu, u, snapshotStoppedMoves)
	if lane := r.awaitLaneThrough(tr, snapshotS, endS, r.tests); !slices.ContainsFunc(lane, snapshotLaneMessage.boots) {
		t.Fatalf("TESTS's state lane holds no boot of its daemon of this checkout after stream sequence %d", endS)
	}
	r.awaitLaneThrough(tr, snapshotU, endU, r.testu)
	r.awaitReadDue(tr, snapshotS)

	end := r.laneEnd(snapshotS)
	mark = r.disp.mark()
	r.disp.begin()
	accepted := r.awaitAccepted(tr, snapshotS, end)
	request := accepted.Snapshot.RequestID
	hold.awaitQueued(r, tr)
	r.toggle(tr, r.tests, s, snapshotHeldMoves)
	if got := r.typedAddress(tr, "TESTS's setting while the parts are held", snapshotS); got != address {
		t.Fatalf("while the parts of request %s are held, GET /api/v1/projects/TESTS/legion/daemon names %q; want the typed address %s", request, got, address)
	}
	tr.say("while the parts are held, Dispatch's fill lines of TESTS count %d of its messages past the waiting cap so far; a fill queued behind a read that holds the runner runs once the read lets it go",
		r.pastCap(tr, mark, snapshotS))
	tr.say("released the body parts of request %s: they were held %s from when the driver saw part 0, inside Dispatch's 60 s transfer bound", request, hold.release(r).Round(time.Millisecond))
	read := r.awaitRecord(tr, mark, snapshotWholeReadLine, snapshotS, "the whole read the released parts complete", func(attrs map[string]string) bool {
		return attrs["request"] == request
	})
	if read.attrs["ok"] != "true" || read.attrs["transport"] != "snapshot" {
		t.Fatalf("the whole read of request %s = %s; want a good read by snapshot", request, read.line)
	}
	r.awaitRecord(tr, mark, snapshotRetiredLine, snapshotS, "the retirement of TESTS's typed address by that read", func(attrs map[string]string) bool {
		return attrs["request"] == request
	})
	r.within(snapshotWait, "GET /api/v1/projects/TESTS/legion/daemon to answer null after the read the parts complete", func() (string, bool) {
		status, body := dispatchAnswerWith(t, r.disp.base, http.MethodGet, "/api/v1/projects/TESTS/legion/daemon", nil, signedInAsThePerson)
		return fmt.Sprintf("%d %s", status, strings.TrimSpace(string(body))), status == http.StatusOK && strings.TrimSpace(string(body)) == "null"
	})
	if got := r.typedAddress(tr, "TESTS's setting after the read the parts complete", snapshotS); got != "" {
		t.Fatalf("GET /api/v1/projects/TESTS/legion/daemon names %q after the read; want null", got)
	}

	r.awaitCaughtUp(tr, snapshotS, s, r.tests)
	r.awaitCaughtUp(tr, snapshotU, u, r.testu)
	pastS := r.pastCap(tr, mark, snapshotS)
	tr.say("TESTS's run: %d of its messages reached the waiting cap, as Dispatch's fill lines count them", pastS)
	if pastS <= snapshotCapMessages {
		t.Fatalf("in TESTS's run %d of its messages reached the waiting cap; k6 counts only a run where more than %d did", pastS, snapshotCapMessages)
	}
	r.compareMoves(tr, "TESTS's run", r.recordRows(tr, "TESTS's rows after its run", snapshotS), s, fromS)
	r.logExcerpt(tr, mark, snapshotWholeReadLine, snapshotS)
	r.logExcerpt(tr, mark, snapshotCutLine, snapshotS)
	r.logExcerpt(tr, mark, snapshotHeldLine, snapshotS)

	counts := []int{}
	runMark, moves := mark, snapshotStoppedMoves
	for run := 1; ; run++ {
		past := r.pastCap(tr, runMark, snapshotU)
		counts = append(counts, past)
		tr.say("TESTU's run %d: %d moves while Dispatch was stopped; %d of its messages reached the waiting cap, as Dispatch's fill lines count them", run, moves, past)
		if past > snapshotCapMessages {
			break
		}
		if run == snapshotRunsAtMost {
			t.Fatalf("in none of TESTU's %d runs did more than %d of its messages reach the waiting cap: the runs counted %v", run, snapshotCapMessages, counts)
		}
		moves += snapshotMoreMoves
		r.disp.halt()
		endU = r.laneEnd(snapshotU)
		fromU = len(r.moves[u])
		r.toggle(tr, r.testu, u, moves)
		r.awaitLaneThrough(tr, snapshotU, endU, r.testu)
		runMark = r.disp.mark()
		r.disp.begin()
		r.awaitCaughtUp(tr, snapshotU, u, r.testu)
	}
	r.compareMoves(tr, "TESTU's qualifying run", r.recordRows(tr, "TESTU's rows after its qualifying run", snapshotU), u, fromU)
	r.logExcerpt(tr, runMark, snapshotHeldLine, snapshotU)

	lastS, lastU := r.moves[s][len(r.moves[s])-1], r.moves[u][len(r.moves[u])-1]
	r.awaitBoardCard(tr, snapshotS, s, lastS, true)
	r.awaitBoardCard(tr, snapshotU, u, lastU, true)
	tr.say("k6 holds: in TESTS's run %d of its messages reached the waiting cap and the rows record every one of the %d moves its daemon made, in order; GET daemon named the typed address while the parts of request %s were held and answers null after the read they complete (transport=%s); in TESTU's runs %v of its messages reached the cap, and the rows record every one of the %d moves of the run that counts, in order; TESTS's board shows %s at %s and TESTU's %s at %s",
		pastS, len(r.moves[s])-fromS, request, read.attrs["transport"], counts, len(r.moves[u])-fromU, s, lastS, u, lastU)
}

// typedAddress reads GET /api/v1/projects/<project>/legion/daemon, which must answer 200, and
// answers the address its setting names, "" where it answers null.
func (r *snapshotRun) typedAddress(tr *snapshotTranscript, label, project string) string {
	r.t.Helper()
	body := r.daemonSetting(tr, label, project)
	if body == "null" {
		return ""
	}
	var setting struct {
		StateURL string `json:"state_url"`
	}
	if err := json.Unmarshal([]byte(body), &setting); err != nil {
		r.t.Fatalf("%s: decode GET /api/v1/projects/%s/legion/daemon %s: %v", label, project, body, err)
	}
	return setting.StateURL
}

// stateSeq is the sequence of the newest state event m's daemon committed, as its state route
// serves it.
func (r *snapshotRun) stateSeq(m snapshotMover) int64 {
	r.t.Helper()
	seq := m.api().state().Daemon.StateSeq
	if seq == nil {
		r.t.Fatalf("%s serves no daemon.stateSeq", m.name())
	}
	return *seq
}

// awaitLaneThrough waits for project's state lane to hold, after the stream sequence after, the
// message of the newest state event m's daemon committed, and records every message it holds there.
func (r *snapshotRun) awaitLaneThrough(tr *snapshotTranscript, project string, after uint64, m snapshotMover) []snapshotLaneMessage {
	r.t.Helper()
	seq := r.stateSeq(m)
	var lane []snapshotLaneMessage
	r.within(time.Minute, fmt.Sprintf("%s's state lane to hold the message of its daemon's state sequence %d", project, seq), func() (string, bool) {
		lane = r.laneMessages(project, after)
		for _, message := range lane {
			if message.Snapshot == nil && message.Seq >= seq {
				return fmt.Sprintf("%d messages", len(lane)), true
			}
		}
		return fmt.Sprintf("%d messages after stream sequence %d", len(lane), after), false
	})
	described := make([]string, len(lane))
	for i, message := range lane {
		described[i] = message.describe()
	}
	tr.block(fmt.Sprintf("%s's state lane while Dispatch was stopped, through its daemon's state sequence %d", project, seq), strings.Join(described, "\n"))
	return lane
}

// snapshotCursor is the part of a project's legion_event_cursors row k6 reads: the sequence the
// cursor stands at, whether it owes a whole read, and when the project's newest whole read began.
type snapshotCursor struct {
	LastSeq     *int64     `json:"last_seq"`
	ReadOwed    bool       `json:"read_owed"`
	ReadStarted *time.Time `json:"last_read_started_at"`
}

// cursor is project's cursor, the zero cursor where Dispatch holds none.
func (r *snapshotRun) cursor(project string) snapshotCursor {
	r.t.Helper()
	var row string
	err := r.disp.pool.QueryRow(r.t.Context(), `select to_jsonb(c)::text from legion_event_cursors c where project = $1`, project).Scan(&row)
	if errors.Is(err, pgx.ErrNoRows) {
		return snapshotCursor{}
	}
	if err != nil {
		r.t.Fatalf("read %s's legion_event_cursors row: %v", project, err)
	}
	var cursor snapshotCursor
	if err := json.Unmarshal([]byte(row), &cursor); err != nil {
		r.t.Fatalf("decode %s's legion_event_cursors row %s: %v", project, row, err)
	}
	return cursor
}

// awaitReadDue waits until snapshotReadDue has passed since project's newest whole read began, as
// its cursor records it, so that the take-over of the Dispatch started next makes the project's
// address read rather than deferring it.
func (r *snapshotRun) awaitReadDue(tr *snapshotTranscript, project string) {
	r.t.Helper()
	began := r.cursor(project).ReadStarted
	if began == nil {
		r.t.Fatalf("Dispatch's cursor of %s names no whole read", project)
	}
	due := began.Add(snapshotReadDue)
	tr.say("%s's newest whole read began at %s; Dispatch starts again at %s or later, more than a minute after it", project,
		began.UTC().Format(time.RFC3339Nano), due.UTC().Format(time.RFC3339Nano))
	time.Sleep(time.Until(due))
}

// awaitAccepted waits for project's state lane to hold, after the stream sequence after, part 0 of
// an answer to a snapshot request, its daemon's acceptance of the request, and answers that part.
func (r *snapshotRun) awaitAccepted(tr *snapshotTranscript, project string, after uint64) snapshotLaneMessage {
	r.t.Helper()
	var accepted snapshotLaneMessage
	var others []string
	next := after
	r.within(snapshotWait, fmt.Sprintf("%s's daemon to accept a snapshot request (part 0) after stream sequence %d", project, after), func() (string, bool) {
		for _, message := range r.laneMessages(project, next) {
			next = message.StreamSeq
			if message.Snapshot == nil {
				continue
			}
			if message.Snapshot.Part == 0 && message.Snapshot.Error == "" {
				accepted = message
				return message.describe(), true
			}
			others = append(others, message.describe())
		}
		return fmt.Sprintf("no part 0; the answers' other messages %v", others), false
	})
	tr.say("%s's daemon accepted the snapshot request of a whole read: %s", project, accepted.describe())
	return accepted
}

// awaitCaughtUp waits for Dispatch's cursor of project to stand at the newest state event m's
// daemon committed with no whole read owed, and for the rows to record key at its last move, and
// records the cursor.
func (r *snapshotRun) awaitCaughtUp(tr *snapshotTranscript, project, key string, m snapshotMover) {
	r.t.Helper()
	seq, last := r.stateSeq(m), strconv.Quote(r.moves[key][len(r.moves[key])-1])
	settled := r.within(snapshotWait, fmt.Sprintf("Dispatch's cursor of %s at its daemon's state sequence %d with no whole read owed, and the rows at %s's last move", project, seq, key), func() (string, bool) {
		cursor, latest := r.cursor(project), snapshotLatest(r.observations(project), key, "phase")
		at := "none"
		if cursor.LastSeq != nil {
			at = strconv.FormatInt(*cursor.LastSeq, 10)
		}
		return fmt.Sprintf("the cursor at %s of %d, a read owed %v; %s's newest phase %s of %s", at, seq, cursor.ReadOwed, key, cmp.Or(latest, "none"), last),
			cursor.LastSeq != nil && *cursor.LastSeq >= seq && !cursor.ReadOwed && latest == last
	})
	tr.say("%s caught up: %s", project, settled)
	r.cursorRow(tr, fmt.Sprintf("Dispatch's cursor of %s once caught up", project), project)
}

// pastCap is how many of project's messages reached Dispatch's waiting cap after mark, as Dispatch
// counts them: the sum of pastCap over the fill lines of project it logged since (snapshotFillLine),
// each naming the messages past the cap that were acknowledged beside the project's runner and
// queued that fill. It records those lines and the lines of the messages past the cap
// (snapshotCrowdedLine), which Dispatch logs once per project and hour.
func (r *snapshotRun) pastCap(tr *snapshotTranscript, mark int, project string) int {
	r.t.Helper()
	count := 0
	for _, line := range r.logExcerpt(tr, mark, snapshotFillLine, project) {
		value, named := line.attrs["pastCap"]
		if !named {
			continue
		}
		n, err := strconv.Atoi(value)
		if err != nil {
			r.t.Fatalf("a fill line names pastCap %q: %s", value, line.line)
		}
		count += n
	}
	r.logExcerpt(tr, mark, snapshotCrowdedLine, project)
	return count
}

// compareMoves records key's moves (movesTable) and fails unless the rows record every move its
// daemon made, in order, none missing or repeated.
func (r *snapshotRun) compareMoves(tr *snapshotTranscript, label string, rows []snapshotObservation, key string, from int) {
	r.t.Helper()
	made, stored := r.moves[key], snapshotPhases(rows, key)
	if first := movesTable(tr, label, key, made, stored, from); first >= 0 {
		r.t.Fatalf("%s: from move %d on, the rows record %s's moves %v; its daemon made %v", label, first+1, key, stored[min(first, len(stored)):], made[min(first, len(made)):])
	}
	tr.say("%s: the rows record every one of %s's %d moves in order, none missing or repeated, the run's %d among them (moves %d to %d)",
		label, key, len(made), len(made)-from, from+1, len(made))
}

// movesTable records, move by move, every move of key its daemon made beside the moves the rows
// record, marking those from from on as the run's, and answers the index of the first move where
// the two differ, -1 where they are the same.
func movesTable(tr *snapshotTranscript, label, key string, made, stored []string, from int) int {
	at := func(moves []string, i int) string {
		if i < len(moves) {
			return moves[i]
		}
		return "(none)"
	}
	first := -1
	lines := []string{"move | the daemon made | the rows record"}
	for i := range max(len(made), len(stored)) {
		note := ""
		if i >= from {
			note = " (the run's)"
		}
		if at(made, i) != at(stored, i) {
			note += " DIFFERS"
			if first < 0 {
				first = i
			}
		}
		lines = append(lines, fmt.Sprintf("%d | %s | %s%s", i+1, at(made, i), at(stored, i), note))
	}
	tr.block(fmt.Sprintf("%s: %s's moves as its daemon made them and as the rows record them", label, key), strings.Join(lines, "\n"))
	return first
}

// snapshotPartsHold is a transaction of the driver's on a daemon's store that holds the advisory
// lock the daemon takes on its parts ledger before it counts and publishes the body parts of a
// snapshot answer (store.Store.ReserveStateSnapshotParts): while it is open, the daemon publishes
// part 0 of an answer and the answer's body waits. pool reads, outside that transaction, which
// backends queue behind it, and since is when the wait for one began (awaitQueued).
type snapshotPartsHold struct {
	conn  *pgx.Conn
	tx    pgx.Tx
	pid   int32
	pool  *pgxpool.Pool
	since time.Time
	ended bool
}

// holdParts opens the hold of project's parts ledger on the daemon's store database, which the
// top-level test ends at the latest.
func (r *snapshotRun) holdParts(tr *snapshotTranscript, database, project string) *snapshotPartsHold {
	r.t.Helper()
	// The daemon's DSN can carry pgxpool's keys (pool_max_conns), which pgx.Connect would send to
	// the server as settings it refuses; pgxpool.ParseConfig takes them out.
	config, err := pgxpool.ParseConfig(database)
	if err != nil {
		r.t.Fatalf("parse the store DSN of %s's daemon: %v", project, err)
	}
	conn, err := pgx.ConnectConfig(context.Background(), config.ConnConfig)
	if err != nil {
		r.t.Fatalf("connect to the store of %s's daemon: %v", project, err)
	}
	h := &snapshotPartsHold{conn: conn}
	r.top.Cleanup(func() { _ = h.end() })
	if err := conn.QueryRow(context.Background(), `select pg_backend_pid()`).Scan(&h.pid); err != nil {
		r.t.Fatalf("read the hold's backend: %v", err)
	}
	if h.tx, err = conn.Begin(context.Background()); err != nil {
		r.t.Fatalf("open the hold's transaction: %v", err)
	}
	if _, err := h.tx.Exec(context.Background(), `select pg_advisory_xact_lock(hashtext('legion.state_snapshot_parts'), hashtext($1::text))`, project); err != nil {
		r.t.Fatalf("take the advisory lock of %s's parts ledger: %v", project, err)
	}
	if h.pool, err = pgxpool.New(context.Background(), database); err != nil {
		r.t.Fatalf("open the store of %s's daemon: %v", project, err)
	}
	r.top.Cleanup(h.pool.Close)
	tr.say("holding the advisory lock of %s's parts ledger (pg_advisory_xact_lock(hashtext('legion.state_snapshot_parts'), hashtext('%s'))) in a transaction of the driver's on its daemon's store, backend %d: the daemon publishes part 0 of an answer and its body waits",
		project, project, h.pid)
	return h
}

// awaitQueued waits for a backend of the daemon's store to queue behind the hold (pg_blocking_pids):
// the daemon counting the body parts of the answer it accepted.
func (h *snapshotPartsHold) awaitQueued(r *snapshotRun, tr *snapshotTranscript) {
	r.t.Helper()
	h.since = time.Now()
	queued := r.within(30*time.Second, "a backend of the daemon's store to queue behind the hold of its parts ledger", func() (string, bool) {
		var queued int
		if err := h.pool.QueryRow(r.t.Context(), `select count(*) from pg_stat_activity where $1::integer = any(pg_blocking_pids(pid))`, h.pid).Scan(&queued); err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%d backends queued behind backend %d", queued, h.pid), queued > 0
	})
	tr.say("the answer's body waits: %s", queued)
}

// release ends the hold and answers how long it held the parts since awaitQueued began, which k6
// calls once it saw part 0.
func (h *snapshotPartsHold) release(r *snapshotRun) time.Duration {
	r.t.Helper()
	if err := h.end(); err != nil {
		r.t.Fatalf("end the hold of the parts ledger: %v", err)
	}
	return time.Since(h.since)
}

// end rolls the hold's transaction back, which lets the lock go, and closes its connection, once.
func (h *snapshotPartsHold) end() error {
	if h.ended {
		return nil
	}
	h.ended = true
	var err error
	if h.tx != nil {
		err = h.tx.Rollback(context.Background())
	}
	return errors.Join(err, h.conn.Close(context.Background()))
}
