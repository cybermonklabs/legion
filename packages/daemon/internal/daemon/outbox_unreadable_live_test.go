//go:build e2e

// The live proof's driver for outbox rows a build cannot read, made by
// scripts/e2e/outbox-unreadable-two-builds.sh across two builds: this checkout's and the one its
// --base-commit names. The script owns the nats-server, named in LEGION_E2E_NATS_URL, and one
// database of its own on the loopback PostgreSQL, named in LEGION_E2E_OUTBOX_UNREADABLE_DSN, on
// which every case runs, so each case reads what the cases before it left.
//
// The daemon is the whole daemon: run, the function `legion start` calls, booted through this
// package's whole-daemon harness (startDaemonLogging) on the real PostgreSQL and the script's
// nats-server, with liveProof's stand-ins of Dispatch and the Envoy listener and the fake runtime.
// Each row is written and read by SQL, with its kind and lane as string literals, and the count is
// read through an interface of one method on the booted daemon. So the file names no symbol of
// record or store, and none the base lacks: the script lays it over the base tree under that
// tree's import prefix, and it builds there as it builds here.
//
// Each step runs as a subtest of its own, so a step that fails ends there and the next step still
// runs, and a failure names the assertion it failed at (fails): the script requires the base to
// fail one step at one assertion, and prints the others as they came.
package daemon

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// outboxUnreadableProject is the project every case's daemon runs: the cases share one database,
// and the rows one case writes are the next case's.
const outboxUnreadableProject = "OUTBOX"

// outboxUnreadableDSNEnv names the database the script made for the run.
const outboxUnreadableDSNEnv = "LEGION_E2E_OUTBOX_UNREADABLE_DSN"

// outboxUnreadableWindow is how long after /readyz answers 200 a case watches its rows: two of the
// outbox's 30 s sweeps and a margin.
const outboxUnreadableWindow = 75 * time.Second

// outboxUnreadableBootWait bounds the wait for /readyz once the daemon serves HTTP.
const outboxUnreadableBootWait = 2 * time.Minute

// outboxUnreadableLogText is the message of the line a build that leaves an unreadable row in place
// logs for it, written out because the base tree this file is laid over has no constant of it.
const outboxUnreadableLogText = "this build cannot read the outbox row, so the row stays in place, unrun, and its lane waits behind it"

// The rows' payloads. This build reads each but two: it leaves unread the crit notice, whose crit
// names its key probeKey, and the merge forward, whose why is probe-why. The earlier build refuses
// both, and the other notice too, for its key probeOther, which no crit names and this build
// ignores.
const (
	outboxUnreadableNotice       = `{"kind":"pr-blocked","role":"architect","reason":"review_round_cap"}`
	outboxUnreadableCritNotice   = `{"kind":"pr-blocked","role":"architect","reason":"review_round_cap","probeKey":1,"crit":["probeKey"]}`
	outboxUnreadableOtherNotice  = `{"kind":"pr-blocked","role":"architect","reason":"review_round_cap","probeOther":1}`
	outboxUnreadableMergeForward = `{"role":"merger","step":"ask","head":"4c1d0b9a7e52f38610d4c2b7a9e5f0318d6b2c47","base":"main","phase":"merging","pullRequest":86,"why":"probe-why"}`
	outboxUnreadableRetroBound   = `{"generation":1}`
)

// outboxUnreadableLive is one case's run: the liveProof the daemon boots from, a connection of its
// own to the run's database, when /readyz first answered 200, and the assertion the running step
// failed at.
type outboxUnreadableLive struct {
	liveProof
	db       *pgx.Conn
	ready    time.Time
	failedAt string
}

// outboxUnreadableRow is one row a case writes or finds, and what it held before the daemon booted.
// id 0 is a row the outbox no longer holds.
type outboxUnreadableRow struct {
	name, issue, kind, lane, payload string
	id                               int64
	before                           outboxUnreadableColumns
}

// outboxUnreadableColumns is every column of a row a claim, a retry or a finish writes.
type outboxUnreadableColumns struct {
	present    bool
	attempts   int
	nextAt     time.Time
	lastError  string
	leaseToken string
	leaseUntil *time.Time
	payload    string
}

// TestOutboxUnreadableHeadMigrates migrates the run's database with the build's migrations, the
// stored lane among them, and stops: it writes no row.
func TestOutboxUnreadableHeadMigrates(t *testing.T) {
	// Not parallel: a live proof on the one database LEGION_E2E_OUTBOX_UNREADABLE_DSN names.
	r := newOutboxUnreadableLive(t)
	r.step("migrates", func() {
		if !r.laneColumn() {
			r.fails("lane-column", "the migrated outbox has no column lane")
		}
		r.note("the outbox has the column lane")
	})
}

// TestOutboxUnreadableBaseOnHeadSchema writes a notice and a row of the lifecycle lane, each with no
// stored lane, as a build before the stored lane writes them, and boots on the database the
// head migrated: the daemon serves, each row leaves the outbox or records an attempt, and the
// daemon still runs at the end of the window.
func TestOutboxUnreadableBaseOnHeadSchema(t *testing.T) {
	// Not parallel: a live proof on the one database LEGION_E2E_OUTBOX_UNREADABLE_DSN names, the one
	// NATS server LEGION_E2E_NATS_URL names and the file LEGION_E2E_DAEMON_LOG names.
	r := newOutboxUnreadableLive(t)
	rows := []*outboxUnreadableRow{
		{name: "the notice", issue: r.key(5), kind: "notice", payload: outboxUnreadableNotice},
		{name: "the lifecycle row", issue: r.key(5), kind: "retro_bound", payload: outboxUnreadableRetroBound},
	}
	for _, row := range rows {
		r.write(row, false)
	}
	r.boot(rows)
	r.step("boots-and-serves", r.bootsAndServes)
	r.step("each-row-runs", func() {
		left := ""
		bound := testwait.Bounded(r.t, max(time.Until(r.ready.Add(outboxUnreadableWindow)), 0), time.Second)
		if testwait.Holds(bound, 500*time.Millisecond, func() bool {
			left = r.notRun(rows)
			return left == ""
		}) {
			r.note("each row left the outbox or recorded an attempt")
			return
		}
		r.fails("row-runs", "within %s of /readyz, %s", outboxUnreadableWindow, left)
	})
	r.step("runs-the-window", r.runsTheWindow)
}

// TestOutboxUnreadableRows writes, where no row of the project's issue 1 stands yet, the rows the
// build cannot read beside rows it reads, boots, and holds each row to what a build that leaves an
// unreadable row in place does with it over the window:
//  1. the kind probe_unknown_kind goes into outbox_kinds, where that table exists;
//  2. a probe_unknown_kind row on issue 1 stores the lane board;
//  3. a later notice on issue 1 waits behind it on that lane;
//  4. a notice on issue 2 carries the key probeKey, and its crit names it;
//  5. a merge_forward on issue 3 carries the why probe-why;
//  6. a retro_bound on issue 1, of its lifecycle lane, and a notice on issue 4 are due now;
//  7. a notice on issue 6 carries the key probeOther, which no crit names.
//
// Where rows 1 to 6 stand already, an earlier case wrote them, and the case reads them as it finds
// them. Row 7 is written wherever the outbox holds none: this build finishes it, so the earlier
// build, which runs after this build on the same rows, meets a row 7 of its own.
func TestOutboxUnreadableRows(t *testing.T) {
	// Not parallel: a live proof on the one database LEGION_E2E_OUTBOX_UNREADABLE_DSN names, the one
	// NATS server LEGION_E2E_NATS_URL names and the file LEGION_E2E_DAEMON_LOG names.
	r := newOutboxUnreadableLive(t)
	kind, crit, why := r.row("row 2", r.key(1), "probe_unknown_kind", "board", `{"probeKey":1}`),
		r.row("row 4", r.key(2), "notice", "board", outboxUnreadableCritNotice),
		r.row("row 5", r.key(3), "merge_forward", "role_message", outboxUnreadableMergeForward)
	later := r.row("row 3", r.key(1), "notice", "board", outboxUnreadableNotice)
	lifecycle, notice := r.row("row 6's lifecycle row", r.key(1), "retro_bound", "lifecycle", outboxUnreadableRetroBound),
		r.row("row 6's notice", r.key(4), "notice", "board", outboxUnreadableNotice)
	other := r.row("row 7", r.key(6), "notice", "board", outboxUnreadableOtherNotice)
	ordered := []*outboxUnreadableRow{kind, later, crit, why, lifecycle, notice}
	if r.count(`select count(*) from outbox where issue = $1`, r.key(1)) == 0 {
		if r.exists(`select to_regclass('outbox_kinds') is not null`) {
			r.exec("put probe_unknown_kind into outbox_kinds", `insert into outbox_kinds (kind) values ('probe_unknown_kind') on conflict do nothing`)
		}
		for _, row := range ordered {
			r.write(row, true)
		}
		r.note("wrote rows 1-6")
	} else {
		for _, row := range ordered {
			r.find(row)
		}
		r.note("found rows 1-6: %s", r.ids(ordered))
	}
	if r.find(other); other.id == 0 {
		r.write(other, true)
		r.note("wrote row 7, as row %d", other.id)
	} else {
		r.note("found row 7: row %d", other.id)
	}
	watched := []*outboxUnreadableRow{kind, later, crit, why, lifecycle, notice, other}
	r.boot(watched)

	r.step("boots-and-serves", r.bootsAndServes)
	r.step("crit-row-unread", func() {
		r.awaitWindow()
		if got := r.columns(crit.id); got.attempts != 0 {
			r.fails("row-4-attempts", "row %d has %d attempts", crit.id, got.attempts)
		}
		r.kept("row-4-kept", crit)
	})
	r.step("runs-the-window", r.runsTheWindow)
	r.step("unknown-kind-holds-its-lane", func() {
		r.kept("row-2-kept", kind)
		r.kept("row-3-waits", later)
	})
	r.step("unknown-why-unread", func() { r.kept("row-5-kept", why) })
	r.step("other-lanes-run", func() {
		if left := r.notRun([]*outboxUnreadableRow{lifecycle, notice}); left != "" {
			r.fails("row-6-runs", "at the end of the window, %s", left)
		}
		r.note("%s and %s each left the outbox or recorded an attempt", lifecycle.name, notice.name)
	})
	r.step("unknown-field-runs", func() {
		r.awaitWindow()
		if got := r.columns(other.id); got.present {
			r.fails("row-7-runs", "row %d stands with %d attempts", other.id, got.attempts)
		}
		r.note("row 7 (row %d) left the outbox", other.id)
	})
	r.step("one-line-each", func() {
		lines := r.unreadableLines()
		for _, row := range watched {
			want := 0
			if row == kind || row == crit || row == why {
				want = 1
			}
			if got := lines[row.id]; row.id != 0 && got != want {
				r.fails("one-line", "%s (row %d) is named in %d lines that the build cannot read it, want %d", row.name, row.id, got, want)
			}
		}
		r.note("one line for each of rows %d, %d and %d, and none for any other", kind.id, crit.id, why.id)
	})
	r.step("count-by-kind", func() {
		counter, ok := any(r.d).(interface{ UnreadableRows() map[string]int })
		if !ok {
			r.fails("count", "the daemon answers no count of the rows it cannot read")
		}
		want := map[string]int{"probe_unknown_kind": 1, "notice": 1, "merge_forward": 1}
		if got := counter.UnreadableRows(); !maps.Equal(got, want) {
			r.fails("count", "the count is %v, want %v", got, want)
		}
		r.note("the count is %v", want)
	})
}

// newOutboxUnreadableLive readies a case over the script's broker and database: the configuration
// of a workflow daemon of outboxUnreadableProject on that database, migrated with this build's
// migrations, and a connection of the case's own. With either named by no variable, the case skips,
// naming the script that names both.
func newOutboxUnreadableLive(t *testing.T) *outboxUnreadableLive {
	t.Helper()
	natsURL, dsn := os.Getenv(liveNATSURLEnv), os.Getenv(outboxUnreadableDSNEnv)
	if natsURL == "" || dsn == "" {
		t.Skipf("%s or %s is unset; scripts/e2e/outbox-unreadable-two-builds.sh starts a nats-server, makes the run's database and sets both",
			liveNATSURLEnv, outboxUnreadableDSNEnv)
	}
	cfg := workflowConfig(t, natsURL)
	project := cfg.Projects[cfg.Project]
	delete(cfg.Projects, cfg.Project)
	cfg.Project, cfg.PostgresDSN = outboxUnreadableProject, dsn
	cfg.Projects[cfg.Project] = project
	r := &outboxUnreadableLive{liveProof: newLiveProofWithConfig(t, cfg, true, true)}
	db, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatalf("connect to the run's database: %v", err)
	}
	t.Cleanup(func() { db.Close(context.Background()) })
	r.db = db
	return r
}

// boot reads what each of rows holds, then boots the daemon on the run's database.
func (r *outboxUnreadableLive) boot(rows []*outboxUnreadableRow) {
	r.t.Helper()
	for _, row := range rows {
		row.before = r.columns(row.id)
	}
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	r.d = startDaemonLogging(r.t, r.cfg, o, r.log())
	r.note("daemon %s of project %s on the run's database", r.d.base, r.cfg.Project)
}

// key is the project's issue n.
func (r *outboxUnreadableLive) key(n int) string {
	return fmt.Sprintf("%s-%d", outboxUnreadableProject, n)
}

func (r *outboxUnreadableLive) row(name, issue, kind, lane, payload string) *outboxUnreadableRow {
	return &outboxUnreadableRow{name: name, issue: issue, kind: kind, lane: lane, payload: payload}
}

// ---- how a step runs and fails ------------------------------------------------------------------

// step runs one step as a subtest of its own, between its `== name` and `ok name (<s>s)` lines,
// with every read failing that subtest rather than the whole run. A step that fails prints
// `FAIL name at <assertion> (<s>s)`, naming the assertion it failed at (fails), and the next step
// runs.
func (r *outboxUnreadableLive) step(name string, body func()) {
	parent := r.t
	parent.Run(name, func(t *testing.T) {
		r.t, r.failedAt = t, ""
		if r.d != nil {
			r.d.t = t
		}
		started := time.Now()
		defer func() {
			r.t = parent
			if r.d != nil {
				r.d.t = parent
			}
			if t.Failed() {
				at := r.failedAt
				if at == "" {
					at = "none of its named assertions (a wait or a read of its own)"
				}
				fmt.Printf("FAIL %s at %s (%ds)\n", name, at, int(time.Since(started).Seconds()))
			}
		}()
		fmt.Printf("== %s\n", name)
		body()
		fmt.Printf("ok %s (%ds)\n", name, int(time.Since(started).Seconds()))
	})
}

// fails ends the running step at its named assertion, which step prints and the script reads back.
func (r *outboxUnreadableLive) fails(assertion, format string, args ...any) {
	r.t.Helper()
	r.failedAt = assertion
	r.t.Fatalf(assertion+": "+format, args...)
}

// bootsAndServes holds the daemon to /readyz 200 and GET /legion/v1/state 200, and starts the
// window at the first 200 of /readyz.
func (r *outboxUnreadableLive) bootsAndServes() {
	defer func() {
		if r.ready.IsZero() {
			r.ready = time.Now()
		}
	}()
	status := 0
	if !testwait.Holds(testwait.Bounded(r.t, outboxUnreadableBootWait, time.Second), 250*time.Millisecond, func() bool {
		status, _ = r.d.request(http.MethodGet, "/readyz", nil, false)
		return status == http.StatusOK
	}) {
		r.fails("readyz", "GET /readyz answered %d for %s", status, outboxUnreadableBootWait)
	}
	r.ready = time.Now()
	if status, body := r.d.request(http.MethodGet, "/legion/v1/state", nil, true); status != http.StatusOK {
		r.fails("state", "GET /legion/v1/state answered %d: %s", status, body)
	}
	r.note("GET /readyz and GET /legion/v1/state answered 200")
}

// awaitWindow waits for the end of the window that began when /readyz answered 200.
func (r *outboxUnreadableLive) awaitWindow() {
	if wait := time.Until(r.ready.Add(outboxUnreadableWindow)); wait > 0 {
		r.note("watching the rows for %s more, to the end of the %s window", wait.Round(time.Second), outboxUnreadableWindow)
		time.Sleep(wait)
	}
}

// runsTheWindow fails the step at daemon-runs unless the daemon still runs at the end of the
// window: its run has not returned, and GET /readyz answers 200. A daemon that stopped early makes
// fewer lists than the window's two sweeps, and the steps after this one read nothing it did not
// do. The run's result is put back for the daemon's stop to read; the run is read before the
// request, since a request to a daemon that no longer serves ends the step at no named assertion
// (the request's own Fatalf), where this read names daemon-runs and gives the run's error.
func (r *outboxUnreadableLive) runsTheWindow() {
	r.awaitWindow()
	select {
	case err := <-r.d.done:
		r.d.done <- err
		r.fails("daemon-runs", "the daemon's run returned before the end of the %s window: %v", outboxUnreadableWindow, err)
	default:
	}
	if status, _ := r.d.request(http.MethodGet, "/readyz", nil, false); status != http.StatusOK {
		r.fails("daemon-runs", "GET /readyz answered %d at the end of the %s window", status, outboxUnreadableWindow)
	}
	r.note("the daemon still runs, and GET /readyz answered 200, at the end of the %s window", outboxUnreadableWindow)
}

// kept fails the step at assertion unless row stands as it stood before the boot: in the outbox,
// with its attempts, next_at, last_error and payload, and no lease.
func (r *outboxUnreadableLive) kept(assertion string, row *outboxUnreadableRow) {
	r.t.Helper()
	got, before := r.columns(row.id), row.before
	if !got.present || got.attempts != before.attempts || !got.nextAt.Equal(before.nextAt) || got.lastError != before.lastError ||
		got.leaseToken != "" || got.leaseUntil != nil || got.payload != before.payload {
		r.fails(assertion, "%s (row %d) holds %+v, want it as it stood before the boot, %+v, with no lease", row.name, row.id, got, before)
	}
	r.note("%s (row %d) stands as it did, with %d attempts and no lease", row.name, row.id, got.attempts)
}

// notRun says which of rows stands in the outbox with no attempt more than before the boot, "" when
// each left the outbox or recorded an attempt.
func (r *outboxUnreadableLive) notRun(rows []*outboxUnreadableRow) string {
	var left []string
	for _, row := range rows {
		if got := r.columns(row.id); got.present && got.attempts <= row.before.attempts {
			left = append(left, fmt.Sprintf("%s (row %d) stands with %d attempts", row.name, row.id, got.attempts))
		}
	}
	return strings.Join(left, "; ")
}

// unreadableLines counts, by row, the lines of the daemon's log that say the build cannot read it.
func (r *outboxUnreadableLive) unreadableLines() map[int64]int {
	r.t.Helper()
	path := os.Getenv(liveDaemonLogEnv)
	if path == "" {
		r.fails("one-line", "%s names no daemon log to read", liveDaemonLogEnv)
	}
	text, err := os.ReadFile(path)
	if err != nil {
		r.fails("one-line", "read the daemon's log: %v", err)
	}
	rowAttr := regexp.MustCompile(`(?:^| )row=([0-9]+)(?: |$)`)
	lines := map[int64]int{}
	for line := range strings.SplitSeq(string(text), "\n") {
		if !strings.Contains(line, outboxUnreadableLogText) {
			continue
		}
		if match := rowAttr.FindStringSubmatch(line); match != nil {
			if id, err := strconv.ParseInt(match[1], 10, 64); err == nil {
				lines[id]++
			}
		}
	}
	return lines
}

// ---- the rows, by SQL -----------------------------------------------------------------------------

// write puts row into the outbox, due a second ago, with its stored lane where withLane says and
// the outbox has the column.
func (r *outboxUnreadableLive) write(row *outboxUnreadableRow, withLane bool) {
	r.t.Helper()
	due := time.Now().UTC().Add(-time.Second).Truncate(time.Microsecond)
	statement, args := `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ($1, $2, $3::jsonb, 0, $4, '') returning id`, []any{row.kind, row.issue, row.payload, due}
	if withLane && r.laneColumn() {
		statement, args = `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lane)
			values ($1, $2, $3::jsonb, 0, $4, '', $5) returning id`, append(args, row.lane)
	}
	if err := r.db.QueryRow(context.Background(), statement, args...).Scan(&row.id); err != nil {
		r.t.Fatalf("write %s, a %s row of %s: %v", row.name, row.kind, row.issue, err)
	}
}

// find reads the id of the row an earlier case wrote as row, 0 where it has left the outbox.
func (r *outboxUnreadableLive) find(row *outboxUnreadableRow) {
	r.t.Helper()
	err := r.db.QueryRow(context.Background(), `select id from outbox where issue = $1 and kind = $2 order by id limit 1`, row.issue, row.kind).Scan(&row.id)
	if err != nil && err != pgx.ErrNoRows {
		r.t.Fatalf("find %s, a %s row of %s: %v", row.name, row.kind, row.issue, err)
	}
}

// columns reads row id's columns; a row the outbox does not hold is not present.
func (r *outboxUnreadableLive) columns(id int64) outboxUnreadableColumns {
	r.t.Helper()
	c := outboxUnreadableColumns{present: true}
	err := r.db.QueryRow(context.Background(), `select attempts, next_at, last_error, lease_token, lease_until, payload::text from outbox where id = $1`, id).
		Scan(&c.attempts, &c.nextAt, &c.lastError, &c.leaseToken, &c.leaseUntil, &c.payload)
	if err == pgx.ErrNoRows {
		return outboxUnreadableColumns{}
	}
	if err != nil {
		r.t.Fatalf("read outbox row %d: %v", id, err)
	}
	return c
}

func (r *outboxUnreadableLive) laneColumn() bool {
	return r.exists(`select exists (select 1 from information_schema.columns where table_name = 'outbox' and column_name = 'lane')`)
}

func (r *outboxUnreadableLive) exists(query string) bool {
	r.t.Helper()
	var yes bool
	if err := r.db.QueryRow(context.Background(), query).Scan(&yes); err != nil {
		r.t.Fatalf("read %q: %v", query, err)
	}
	return yes
}

func (r *outboxUnreadableLive) count(query string, args ...any) int {
	r.t.Helper()
	var n int
	if err := r.db.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		r.t.Fatalf("read %q: %v", query, err)
	}
	return n
}

func (r *outboxUnreadableLive) exec(what, statement string) {
	r.t.Helper()
	if _, err := r.db.Exec(context.Background(), statement); err != nil {
		r.t.Fatalf("%s: %v", what, err)
	}
}

// ids names each row with its id, "gone" for one the outbox no longer holds.
func (r *outboxUnreadableLive) ids(rows []*outboxUnreadableRow) string {
	named := make([]string, 0, len(rows))
	for _, row := range rows {
		id := "gone"
		if row.id != 0 {
			id = fmt.Sprint(row.id)
		}
		named = append(named, row.name+" "+id)
	}
	return strings.Join(named, ", ")
}
