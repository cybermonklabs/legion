//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// repairSettleDelay is the settle delay (DISPATCH_TEST_SETTLE_DELAY) of this tree's process in the
// row below: long enough that the timer each window's edit arms fires once the window's write
// holds the issue's owner, past the round trip that begins the repair and takes its rows, the
// write's send and its hold, which the window logs the start of. Under the whole twobuild set at
// -parallel 4, five round trips between an edit and a write's send have taken 3.4 s. A timer that
// fired first would settle the document before the write took the owner, and the window would
// fail at its wait for this tree's settlement to queue behind that owner.
const repairSettleDelay = 2 * time.Second

// The previous build's owner repair (meaning_vectors_repair_owner, migration 20261212052520)
// holds its owner's source rows FOR SHARE for its whole transaction. With the previous build
// serving and this tree's process booted beside it, the database migrated forward, a repair of the
// previous build holds an issue's, a comment's and a message's rows. This tree's comment delete and
// message delete each take those rows before their transaction begins and wait for them outside it,
// holding the issue's owner meanwhile. Its issue title PATCH takes neither the rows nor the issue's
// meaning vector owner key: on this tree's schema a title write of an issue whose row holds a vector
// writes no embeddings row and owes the issue its embedding (embeddings_enqueue_issue, migration
// 20261221032447), so it answers while the repair holds them, and the issue stays owed until the
// repair has ended (titleBesideTheRepair).
//
// Each delete runs in a window of its own (repairWindow), the only write of this tree in it: an
// edit this tree serves arms its settlement of the issue's spec, the repair takes the rows, the
// write is sent, and the settlement waits outside its transaction for the owner the write holds.
// The repair holds the rows for 6 s from the moment that settlement queued. Meanwhile no
// transaction of this tree's process stays open five seconds or more, a settlement's or any other,
// and the write lands once the repair has ended. The writes take the issue's owner one at a time,
// so in a window shared by both only the write that took the owner first would wait for the
// repair's rows, and the other would reach them only once the repair had ended.
//
// A transaction is this tree's where its backend is one of this tree's process, every connection
// of which reaches Postgres through a relay that reads its backend's process id (connectionRelay).
// The previous build's transactions are left out. Its settlement takes the issue's owner lock inside
// its transaction, so it waits there for as long as a write of this tree holds that lock while it
// waits for the repair's rows: 5.6 to 5.9 s in the runs that found it, the repair holding the rows
// 6 s. That wait is the previous build's own shipped code, and this tree does not lengthen it: the
// previous build alone takes the owner lock inside its PATCH's transaction and waits there for the
// same row, so its settlement waits as long behind its own PATCH.
func TestAnEarlierBuildsRepairKeepsNoWriteOfThisBuildWaitingInItsTransaction(t *testing.T) {
	t.Parallel()
	build := openPreviousBuild(t)
	database := storetest.OpenFrom(t, "the previous build alone, "+build.dir, func(url string) error {
		migrateInOrder(t, url, laneStep{build.executable(), "boot"})
		return nil
	})
	builds := &twoBuilds{dispatchPair: newPairOn(t, database), build: build, executable: currentTwoBuildExecutable(t)}
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
	project := uniqueProjectKey(t, "MVRF")
	previous.createProject(t, project, "Meaning repair across the migration")
	issue, spec := previous.createIssueIn(t, project, "Before the repair", "before")
	comment := blockItemKinds[0].write(t, previous, issue, "A comment an earlier repair holds.")
	message := blockItemKinds[1].write(t, previous, issue, "A message an earlier repair holds.")
	ctx := testwait.Context(t)
	owners := [][2]string{{"issue", issue}, {"comment_block", "comment/" + comment}, {"message_block", "message/" + message}}
	for _, owner := range owners[1:] {
		if _, err := database.Pool.Exec(ctx, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
			values ($1, $2 || '#w1', 'A window', 'h1', 'h1', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'first', now())
			on conflict (kind, id) do nothing`, owner[0], owner[1]); err != nil {
			t.Fatalf("seed a window of %s: %v", owner[1], err)
		}
	}
	relay := startConnectionRelay(t, builds.databaseURL(t))
	options := builds.options(nil)
	options.SettleDelay = repairSettleDelay
	builds.b = builds.executable.start(t, relay.url, options)
	waitTwoBuildHealthy(t, builds.b)
	current := builds.b
	var replaced bool
	if err := database.Pool.QueryRow(ctx, `select prosrc like '%pg_try_advisory_xact_lock%' from pg_proc where proname = 'meaning_vectors_repair_owner'`).Scan(&replaced); err != nil || !replaced {
		t.Fatalf("this tree's boot replaced the repair's body %t, %v; want 20261215120225's", replaced, err)
	}
	// A block index writes the comment's and the message's windows a tick behind their writes, in a
	// transaction that locks every window row of the item until it commits
	// (refs.TryLockOwnerWindows): this tree's tick at boot, where the previous build served an
	// earlier lease period, or the previous build's every docs.BlockIndexReconcileInterval. A
	// repair's lock of those rows that met such a transaction would answer 55P03 before its window
	// began, so the windows begin once both items' windows are written.
	served := time.Now()
	testwait.Until(t, "a block index to write the comment's and the message's windows", func() (bool, bool) {
		var written bool
		if err := database.Pool.QueryRow(ctx, `select
			exists (select from comment_block_state where comment_id = $1::uuid and windows_owed_at is null)
			and exists (select from message_block_state where message_id = $2::uuid and windows_owed_at is null)`, comment, message).Scan(&written); err != nil {
			t.Fatalf("read whether the comment's and the message's windows are written: %v", err)
		}
		return written, written
	})
	t.Logf("a block index wrote the comment's and the message's windows %s after this tree served", time.Since(served))
	t.Run("the issue's title PATCH", func(t *testing.T) {
		titleBesideTheRepair(t, database, current, relay, issue, owners)
	})
	windows := []repairWindow{
		{write: "the comment's delete", method: http.MethodDelete, path: "/api/v1/comments/" + comment, from: "before", to: "first"},
		{write: "the message's delete", method: http.MethodDelete, path: "/api/v1/messages/" + message, from: "first", to: "second"},
	}
	for _, window := range windows {
		t.Run(window.write, func(t *testing.T) {
			window.run(t, database, current, relay, spec, issue, owners)
		})
	}
}

// titleBesideTheRepair sends this tree's title PATCH of issue while a transaction holds what the
// previous build's repair holds: owners' source rows FOR SHARE, and the issue's meaning vector owner
// key, which the repair's body this tree's boot wrote takes (pg_try_advisory_xact_lock). The PATCH
// must answer while both are held, so it waited for neither, and leave the issue owed, which no
// write of its embeddings row can settle while the repair holds that row. Then no transaction of
// this tree stayed open 5 s or more.
func titleBesideTheRepair(t *testing.T, database *store.Store, current *dispatchProcess, relay *connectionRelay, issue string, owners [][2]string) {
	ctx := testwait.Context(t)
	sampled := sampleRelayedTransactions(t, database, relay)
	repair, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = repair.Exec(context.Background(), `rollback`)
		repair.Release()
	}()
	locks := &pgx.Batch{}
	locks.Queue(`begin`)
	for _, owner := range owners {
		locks.Queue(`select e.kind, e.id from public.embeddings e
			where e.kind = $1 and ($1 = 'issue' and e.id = $2 or $1 <> 'issue' and split_part(e.id, '#', 1) = $2)
			order by e.kind, e.id for share nowait`, owner[0], owner[1])
	}
	locks.Queue(`select pg_advisory_xact_lock(hashtextextended('meaning_vectors:issue/' || split_part($1, '#', 1), 0))`, issue)
	if err := repair.SendBatch(ctx, locks).Close(); err != nil {
		t.Fatalf("the previous build's repair's lock of its owners' rows and the issue's key: %v", err)
	}
	answered := make(chan error, 1)
	sent := time.Now()
	go func() {
		_, err := current.tryCall(http.MethodPatch, "/api/v1/issues/"+issue, `{"title":"After the repair"}`, http.StatusOK)
		answered <- err
	}()
	if err := testwait.Receive(t, "this tree's title PATCH to answer while the previous build's repair holds the issue's row and its meaning vector owner key", answered); err != nil {
		t.Fatalf("the title PATCH beside the repair: %v", err)
	}
	t.Logf("the title PATCH answered %s after it was sent, the repair holding the issue's row and key", time.Since(sent))
	var owed bool
	if err := database.Pool.QueryRow(ctx, `select exists (select 1 from embeddings_issue_owed where issue_key = $1)`, issue).Scan(&owed); err != nil || !owed {
		t.Fatalf("after the title PATCH beside the repair the issue is owed %t (%v), want owed: the repair holds its embeddings row", owed, err)
	}
	if _, err := repair.Exec(ctx, `rollback`); err != nil {
		t.Fatal(err)
	}
	settled, other := sampled()
	if settled.age >= 5*time.Second || other.age >= 5*time.Second {
		t.Errorf("a transaction of this tree stayed open %s (a settlement's) or %s (another's) beside the earlier repair, want under 5 s: %s; %s",
			settled.age, other.age, settled.what, other.what)
	}
}

// repairWindow is one write of this tree beside the earlier repair, the only write of this tree in
// its window: write names it, method, path and body are its call, and the edit of the issue's spec
// that arms this tree's settlement in the window replaces from with to.
type repairWindow struct {
	write, method, path, body, from, to string
}

// run arms this tree's settlement of spec by an edit, takes owners' rows as the previous build's
// repair takes them, sends the window's write, and holds the rows 6 s from the moment the
// settlement queued behind the issue's owner, which the write holds while it waits for them. It
// fails the test where a transaction of this tree, the settlement's or another, stayed open 5 s or
// more meanwhile, and at once where the settlement settled before the write held the owner: the
// window could judge nothing, and waiting on would hold the repair's rows, and the xid its row
// locks took, until the test binary's deadline.
func (w repairWindow) run(t *testing.T, database *store.Store, current *dispatchProcess, relay *connectionRelay, spec, issue string, owners [][2]string) {
	ctx := testwait.Context(t)
	sampled := sampleRelayedTransactions(t, database, relay)
	repair, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = repair.Exec(context.Background(), `rollback`)
		repair.Release()
	}()
	current.call(t, http.MethodPost, "/api/v1/artifacts/"+spec+"/edits",
		`{"ops":[{"op":"replace","find":"`+w.from+`","with":"`+w.to+`"}]}`, http.StatusOK)
	edited := time.Now()
	// The edit's settle timer runs from here, so the repair begins and takes its rows in one round
	// trip before the write is sent. The boot replaced the previous build's repair body, so its
	// lock of each owner's source rows is sent as that body sent it.
	locks := &pgx.Batch{}
	locks.Queue(`begin`)
	for _, owner := range owners {
		locks.Queue(`select e.kind, e.id from public.embeddings e
			where e.kind = $1 and ($1 = 'issue' and e.id = $2 or $1 <> 'issue' and split_part(e.id, '#', 1) = $2)
			order by e.kind, e.id for share nowait`, owner[0], owner[1])
	}
	if err := repair.SendBatch(ctx, locks).Close(); err != nil {
		t.Fatalf("the previous build's repair's lock of its owners' rows: %v", err)
	}
	answered := make(chan error, 1)
	go func() {
		_, err := current.tryCall(w.method, w.path, w.body, http.StatusOK)
		answered <- err
	}()
	sent := time.Since(edited)
	t.Logf("%s was sent %s after the edit", w.write, sent)
	if _, err := database.Pool.Exec(ctx, `select 1 from embeddings where kind = 'issue' and id = $1 for update nowait`, issue); !store.IsLockNotAvailable(err) {
		t.Fatalf("the previous build's repair holds the issue's row: a try of it answered %v, want 55P03", err)
	}
	settlement := testwait.Until(t, "this tree's settlement of the spec, armed by its edit, to queue behind the issue's owner, which the write holds while it waits for the repair's rows (the settlement backend's PID)", func() (uint32, bool) {
		var pids []uint32
		rows, err := database.Pool.Query(ctx, `select pid from pg_stat_activity
			where datname = current_database() and pid = any($1::int[]) and split_part(application_name, ':', 1) = $2
			  and query = any($3::text[]) and `+lockwaittest.Waiting,
			relay.backendPIDs(), docs.SettlementApplicationName, []string{store.OwnerHoldStatement, store.OwnerLockStatement})
		if err == nil {
			for rows.Next() {
				var pid uint32
				if rows.Scan(&pid) == nil {
					pids = append(pids, pid)
				}
			}
			rows.Close()
		}
		if len(pids) > 0 {
			return pids[0], true
		}
		if !settlementOwed(t, database, spec) {
			t.Fatalf("no settlement of the spec is owed and none of this tree queued behind the issue's owner: the edit armed none, or its timer (repairSettleDelay, %s) fired before %s, sent %s after the edit, held the owner:\n%s",
				repairSettleDelay, w.write, sent, current.Output.String())
		}
		return 0, false
	})
	t.Logf("this tree's settlement (backend %d) queued behind the issue's owner %s after the edit", settlement, time.Since(edited))
	testwait.Span(t, 6*time.Second, "the previous build's repair holds the issue's owner 6 s, past a transaction's bound, the stimulus the settlement's transactions are measured against; nothing of the settlement shows the hold has lasted it")
	if _, err := repair.Exec(ctx, `rollback`); err != nil {
		t.Fatal(err)
	}
	written := testwait.Receive(t, "the write once the repair ended", answered)
	settled, other := sampled()
	if written != nil {
		t.Fatalf("%s failed: %v", w.write, written)
	}
	if settled.age >= 5*time.Second {
		t.Errorf("a settlement of this tree stayed open %s while the earlier repair held its rows, want under 5 s: %s", settled.age, settled.what)
	}
	if other.age >= 5*time.Second {
		t.Errorf("a transaction of this tree other than a settlement stayed open %s while the earlier repair held its rows, want under 5 s: %s", other.age, other.what)
	}
	t.Logf("the oldest transactions of this tree beside the earlier repair: a settlement's %s (%s), another's %s (%s)", settled.age, settled.what, other.age, other.what)
}

// sampledTransaction is a transaction a sampler read: how long it had been open, and what
// pg_stat_activity said of its backend then.
type sampledTransaction struct {
	age  time.Duration
	what string
}

// sampleRelayedTransactions reads, every 50 ms until the returned stop is called, the transactions
// open on the backends of relay's connections (connectionRelay.backendPIDs). stop answers the
// oldest one a settlement held, by the writer its application_name names
// (docs.SettlementApplicationName), and the oldest one any other held, and fails the test on a read
// that failed. The test's cleanup stops the reads too, for a test that ends before it calls stop.
func sampleRelayedTransactions(t *testing.T, database *store.Store, relay *connectionRelay) (stop func() (settlement, other sampledTransaction)) {
	t.Helper()
	done, finished := make(chan struct{}), make(chan struct{})
	var settlement, other sampledTransaction
	var failed error
	go func() {
		defer close(finished)
		for {
			if failed = readRelayedTransactions(database, relay, &settlement, &other); failed != nil {
				return
			}
			select {
			case <-done:
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	}()
	halt := sync.OnceFunc(func() {
		close(done)
		<-finished
	})
	t.Cleanup(halt)
	return func() (sampledTransaction, sampledTransaction) {
		halt()
		if failed != nil {
			t.Fatalf("read the transactions of this tree's backends: %v", failed)
		}
		return settlement, other
	}
}

// readRelayedTransactions reads once the transactions open on relay's backends, and keeps in
// settlement and other the oldest of each it has read.
func readRelayedTransactions(database *store.Store, relay *connectionRelay, settlement, other *sampledTransaction) error {
	rows, err := database.Pool.Query(context.Background(), `
		select split_part(application_name, ':', 1) = $2, extract(epoch from clock_timestamp() - xact_start)::float8,
			format('backend %s (%s, application %L, wait %s/%s) running %L', pid, state, application_name,
				wait_event_type, wait_event, left(query, 160))
		from pg_stat_activity
		where datname = current_database() and pid = any($1::int[]) and xact_start is not null and state <> 'idle'`,
		relay.backendPIDs(), docs.SettlementApplicationName)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var settles bool
		var seconds float64
		var what string
		if err := rows.Scan(&settles, &seconds, &what); err != nil {
			return fmt.Errorf("scan a transaction: %w", err)
		}
		read, oldest := sampledTransaction{age: time.Duration(seconds * float64(time.Second)), what: what}, other
		if settles {
			oldest = settlement
		}
		if read.age > oldest.age {
			*oldest = read
		}
	}
	return rows.Err()
}

// backendPIDs is the process id of the backend of every connection the relay holds open.
func (r *connectionRelay) backendPIDs() []int32 {
	var pids []int32
	r.backends.Range(func(pid, _ any) bool {
		pids = append(pids, pid.(int32))
		return true
	})
	return pids
}

// The migration 20261216010614 replaces the vector trigger's functions, so with the previous build
// serving and this tree's process booted beside it, the database migrated forward, a write of a
// meaning source runs this tree's sync, whichever build sends it. A test session holds the attach
// key, which both builds' index passes try, so neither attaches the new project's partition
// meanwhile. The previous build's edit of a comment whose window rows hold a vector and no project,
// as rows the project-key fill has not reached hold, owes the comment its windows, and the window
// arm writes each window's new text through embeddings_enqueue_window, which labels it: the sync
// copies nothing into the default partition and queues an owner repair awaiting the project's
// partition. Either build's arm can write them, as the windows of the comment's first text were
// written. The edit carries its block ids (base_revision and blocks), so each window keeps its id
// and its vector. An issue's title is not the stimulus: a title write of an issue whose row holds a
// vector writes no embeddings row on this tree's schema and owes the issue its embedding
// (embeddings_enqueue_issue, migration 20261221032447). The call the previous build's repair sends for
// the comment (meaning_vectors_repair_owner) answers 55P03. Only the previous build runs the
// maintenance pass, every second (DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL; this tree's waits an
// hour): once it has observed the entry, five more seconds of its passes leave the entry queued, copy
// nothing and log no failed repair, so that build reads the answer as a busy owner. A pass of the
// previous build that reads a transaction start it cannot see leaves every queued owner for its next
// pass and logs a failed repair at WARN (store.ErrMeaningVectorOwnerRepairStatisticsUnavailable): the
// backends of either process show one for a moment as their batches' transactions begin and end, and
// this tree waits such a start out (meaningVectorOwnerUnreadableStartWait). That line is the previous
// build's shipped answer to its own read, not to the 55P03, so it is not counted. Once the attach
// makes the partition, a repair copies each window's vector there, once.
func TestAnEarlierBuildsWriteRunsThisTreesVectorTrigger(t *testing.T) {
	t.Parallel()
	build := openPreviousBuild(t)
	database := storetest.OpenFrom(t, "the previous build alone, "+build.dir, func(url string) error {
		migrateInOrder(t, url, laneStep{build.executable(), "boot"})
		return nil
	})
	builds := &twoBuilds{dispatchPair: newPairOn(t, database), build: build, executable: currentTwoBuildExecutable(t)}
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, map[string]string{"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": "1s"})
	builds.startCurrent(t, map[string]string{"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": "1h"})
	ctx := testwait.Context(t)
	var replaced bool
	if err := database.Pool.QueryRow(ctx, `select prosrc like '%meaning_vectors_partition_attached%' from pg_proc where proname = 'meaning_vectors_sync'`).Scan(&replaced); err != nil || !replaced {
		t.Fatalf("this tree's boot replaced the sync's body %t, %v; want 20261216010614's", replaced, err)
	}
	attaches, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer attaches.Release()
	const attachKey = 0x4d56454350415254
	if _, err := attaches.Exec(ctx, `select pg_advisory_lock($1)`, int64(attachKey)); err != nil {
		t.Fatal(err)
	}
	project := uniqueProjectKey(t, "MVTT")
	previous.createProject(t, project, "Meaning trigger across the migration")
	issue, _ := previous.createIssueIn(t, project, "Beside the comment", "A spec.")
	comment := blockItemKinds[0].write(t, previous, issue, "Before the edit.")
	const kind = "comment_block"
	owner := "comment/" + comment
	var blocks struct {
		Revision *int `json:"revision"`
		Indexed  bool `json:"indexed"`
		Blocks   []struct {
			ID string `json:"id"`
		} `json:"blocks"`
	}
	testwait.Eventually(t, "the previous build to index the comment's blocks", func() bool {
		answer := previous.call(t, http.MethodGet, "/api/v1/comments/"+comment+"/blocks", "", http.StatusOK)
		return json.Unmarshal(answer, &blocks) == nil && blocks.Indexed && blocks.Revision != nil && len(blocks.Blocks) == 1
	})
	var windows int
	testwait.Eventually(t, "the window arm to write the comment's windows", func() bool {
		return database.Pool.QueryRow(ctx, `select count(*) from embeddings where kind = $1 and split_part(id, '#', 1) = $2`,
			kind, owner).Scan(&windows) == nil && windows > 0
	})
	for _, sql := range []string{
		`update embeddings set embedding = ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector,
			embedded_hash = content_hash, model = 'first', embedded_at = now() where kind = $1 and split_part(id, '#', 1) = $2`,
		`update embeddings set project_key = null where kind = $1 and split_part(id, '#', 1) = $2`,
		`delete from meaning_vectors_owner_repairs where kind = $1 and owner_id = $2`,
	} {
		if _, err := database.Pool.Exec(ctx, sql, kind, owner); err != nil {
			t.Fatalf("seed the comment's window vectors: %v", err)
		}
	}
	edit := jsonBody(t, map[string]any{"body": "After the edit.", "base_revision": *blocks.Revision,
		"blocks": []map[string]any{{"id": blocks.Blocks[0].ID, "from": 0}}})
	if _, err := previous.tryCall(http.MethodPatch, "/api/v1/comments/"+comment, edit, http.StatusOK); err != nil {
		t.Fatalf("the previous build's comment edit: %v", err)
	}
	testwait.Eventually(t, "the window arm to write the edited comment's windows", func() bool {
		var relabelled bool
		return database.Pool.QueryRow(ctx, `select bool_and(project_key is not null and text_snapshot like '%After the edit%') from embeddings where kind = $1 and split_part(id, '#', 1) = $2`,
			kind, owner).Scan(&relabelled) == nil && relabelled
	})
	var copies, inDefault, awaiting, kept int
	if err := database.Pool.QueryRow(ctx, `select (select count(*) from meaning_vectors where kind = $1 and split_part(id, '#', 1) = $2),
		(select count(*) from only meaning_vectors_default where project_key = $3),
		(select count(*) from meaning_vectors_owner_repairs where kind = $1 and owner_id = $2 and awaiting_partition = $3),
		(select count(*) from embeddings where kind = $1 and split_part(id, '#', 1) = $2 and embedding is not null)`,
		kind, owner, project).Scan(&copies, &inDefault, &awaiting, &kept); err != nil {
		t.Fatal(err)
	}
	if kept != windows || copies != 0 || inDefault != 0 || awaiting != 1 {
		t.Fatalf("after the edit's windows were written: %d of %d windows hold their vector, %d copies of them, %d rows of the project in the default partition, %d entries awaiting its partition; want all, 0, 0 and 1",
			kept, windows, copies, inDefault, awaiting)
	}
	if _, err := database.Pool.Exec(ctx, `select public.meaning_vectors_repair_owner($1, $2)`, kind, owner); !store.IsLockNotAvailable(err) {
		t.Fatalf("the previous build's repair call for an owner whose project has no partition answered %v, want 55P03", err)
	}
	testwait.Eventually(t, "the previous build's maintenance pass to observe the entry", func() bool {
		var observed bool
		return database.Pool.QueryRow(ctx, `select exists (select 1 from meaning_vectors_owner_repairs where kind = $1 and owner_id = $2 and seen_at is not null)`,
			kind, owner).Scan(&observed) == nil && observed
	})
	testwait.Span(t, 5*time.Second, "the previous build's maintenance passes keep running for this long and must copy nothing for an owner whose project has no partition; no state reports a copy that is not made")
	if err := database.Pool.QueryRow(ctx, `select (select count(*) from meaning_vectors where kind = $1 and split_part(id, '#', 1) = $2),
		(select count(*) from meaning_vectors_owner_repairs where kind = $1 and owner_id = $2 and awaiting_partition = $3)`,
		kind, owner, project).Scan(&copies, &awaiting); err != nil {
		t.Fatal(err)
	}
	var failed []string
	for _, line := range previous.logLines("dispatch: meaning vector owner repair failed") {
		if !strings.Contains(line, store.ErrMeaningVectorOwnerRepairStatisticsUnavailable.Error()) {
			failed = append(failed, line)
		}
	}
	if copies != 0 || awaiting != 1 || len(failed) > 0 {
		t.Fatalf("after five seconds of the previous build's repair passes: %d copies of the comment's windows, %d entries awaiting its partition, failed repairs %q; want 0, 1 and none",
			copies, awaiting, failed)
	}
	if _, err := attaches.Exec(ctx, `select pg_advisory_unlock($1)`, int64(attachKey)); err != nil {
		t.Fatal(err)
	}
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "this tree's repair to copy the comment's window vectors into its project's partition", func() bool {
		if _, err := store.RepairMeaningVectorOwners(ctx, database.Pool, 10, store.DefaultMeaningVectorOwnerRepairCopies); err != nil {
			t.Fatal(err)
		}
		return database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where kind = $1 and split_part(id, '#', 1) = $2 and tableoid = to_regclass('public.' || meaning_vectors_partition_name($3))`,
			kind, owner, project).Scan(&copies) == nil && copies == windows
	})
	if err := database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where kind = $1 and split_part(id, '#', 1) = $2`, kind, owner).Scan(&copies); err != nil || copies != windows {
		t.Fatalf("the comment's windows have %d copies (%v), want %d, one each", copies, err, windows)
	}
}
