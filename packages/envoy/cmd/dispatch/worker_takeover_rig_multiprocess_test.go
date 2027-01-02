//go:build multiprocess && testhooks

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	dispatchversions "github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
	"github.com/sjawhar/envoy/testnatsstream"
)

const outboxPublisherHold = "dispatch-outbox"

func workerHoldIs(t *testing.T, database *store.Store, name, holder string) bool {
	t.Helper()
	if holder == "" {
		t.Fatalf("no holder identity for %s", name)
	}
	var held bool
	if err := database.Pool.QueryRow(testwait.Context(t), `
		select exists (select from duty_holds where name = $1 and holder::text = $2 and expires_at > now())
	`, name, holder).Scan(&held); err != nil {
		t.Fatalf("read hold %s: %v", name, err)
	}
	return held
}

//nolint:paralleltest // the case cap measures the takeover, without a wait for Dispatch process slots.
func TestAWorkerTakesOverThePullRequestIntakeWithoutGitHub(t *testing.T) {
	dispatchSlots.reserve(t, 2)
	database := storetest.Open(t)
	natsServer, natsURL := multiprocessNATS(t)
	makeCIStateBucket(t, natsURL)
	nc := testnats.Connect(t, natsURL)
	t.Cleanup(nc.Close)
	js, err := nc.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	pair := &dispatchPair{database: database, natsServer: natsServer}
	rig := workerTakeoverRig{t: t, database: database, js: js}
	const durable = bus.DispatchPullRequestDurable
	const holdName = "delivery-intake-" + durable

	options := dispatchOptions{NATSURL: natsURL, SigningKey: multiprocessSigningKey,
		Env: map[string]string{"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": "2s"}}
	c := startTaggedRole(t, database, takeoverWorkerC, "worker", options)
	c.waitHealthy(t)
	reading := testwait.ReadingContext(t)
	before := testwait.Until(t, "C to bind the pull request durable", func() (durableBinding, bool) {
		binding := readDurableBinding(reading, pair, js, durable)
		return binding, binding.bound() && len(deliveryOutcomeFor(c, durable).bound) > 0
	})
	testwait.Until(t, "C to run the separate pull replay duty", func() (bool, bool) {
		ran := rig.sqlBool(`select exists (select from duty_passes where lease = 'delivery-pull-replay')`)
		return ran, ran
	})

	frozenAt := rig.freeze(c)
	publishMergedPullRequests(t, js, "pull-takeover", pullTakeoverNumber, 1, 0)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into delivery_owed_envelopes (delivery_guid, subject, payload, kind, action, next_attempt_at)
		values ('pull-replay-takeover', 'notifications.github.acme.deploy.pr.76543',
			json_build_object('kind', 'pr', 'action', 'opened', 'number', '76543', 'repo', 'acme/deploy',
				'head_repo', 'acme/deploy', 'head_sha', repeat('a', 40), 'head_ref', 'work',
				'base_ref', 'main', 'pull_request_id', '76543', 'pull_repository_id', '7100')::text,
			'pr', 'opened', now() + interval '1 hour')`); err != nil {
		t.Fatalf("keep a pull request envelope while C is frozen: %v", err)
	}
	testwait.Until(t, "C's durable to count the pending pull event", func() (*natsgo.ConsumerInfo, bool) {
		info := rig.consumer(durable)
		return info, info.NumPending+uint64(info.NumAckPending) > 0
	})
	if rig.sqlBool(pullTakeoverDone) {
		t.Fatal("C stored the pull request of the event that it has to leave pending")
	}
	rig.renewInPlaceOfC(frozenAt, map[string]string{holdName: before.hold.holder})
	c.signal(t, syscall.SIGKILL)
	c.WaitExit(t, "SIGKILL")

	d := startTaggedRole(t, database, takeoverWorkerD, "worker", options)
	d.waitHealthy(t)
	testwait.Until(t, "D to bind under a new fenced hold", func() (durableBinding, bool) {
		binding := readDurableBinding(reading, pair, js, durable)
		return binding, binding.bound() && binding.hold.holder != before.hold.holder &&
			len(deliveryOutcomeFor(d, durable).bound) > 0 &&
			rig.sqlBool(`select coalesce((select generation >= 2 from duty_lease_generations where name = $1), false)`, holdName)
	})
	testwait.Until(t, "D to acknowledge C's pending pull event", func() (*natsgo.ConsumerInfo, bool) {
		info := rig.consumer(durable)
		return info, info.NumPending == 0 && info.NumAckPending == 0
	})
	if !rig.sqlBool(pullTakeoverDone) {
		t.Fatal("D acknowledged C's pending pull event without storing the pull request")
	}
	testwait.Until(t, "D to replay the saved pull head while leaving the reader's envelope", func() (bool, bool) {
		stored := rig.sqlBool(`select exists (select from pull_request_heads where repo = 'acme/deploy' and number = 76543 and pull_request_id = 76543)
			and exists (select from delivery_owed_envelopes where delivery_guid = 'pull-replay-takeover' and attempts = 0 and next_attempt_at > now())
			and not exists (select from duty_passes where lease = 'delivery-reconcile')`)
		return stored, stored
	})
}

//nolint:paralleltest // the take-over of the hold is held to frozenHolderTakeOverWithin.
func TestAWorkerWithNoAppKeyTakesTheCIRecordWatchOfAKilledOne(t *testing.T) {
	dispatchSlots.reserve(t, 2)
	database := storetest.Open(t)
	_, natsURL := multiprocessNATS(t)
	records := makeCIStateBucket(t, natsURL)
	textversionstest.SeedIssue(t, database)
	migrateSQL(t, database, `insert into pull_request_heads (repo, number, head_sha, state, issue_key) values ($1, 7, $2, 'open', $3)`,
		ciReconcileRepository, ciReconcileHeadSHA, textversionstest.Issue)
	rig := workerTakeoverRig{t: t, database: database}
	settler := rig.begin()
	rig.exec(settler, `select pg_advisory_xact_lock($1, hashtext($2))`,
		advisorystore.LeaseNamespace, apidelivery.CheckStatesLeasePrefixForTest+textversionstest.Issue)

	took := logLine("dispatch delivery: took the CI record watch's hold")
	options := dispatchOptions{NATSURL: natsURL, SigningKey: multiprocessSigningKey}
	c := startTaggedRole(t, database, "record-watch-c", "worker", options)
	c.awaitLoggedLine(t, took)
	first := rig.holder(ciRecordWatchHold)
	d := startTaggedRole(t, database, "record-watch-d", "worker", options)
	d.awaitLoggedLine(t, logLine("dispatch delivery: the CI record watch's hold is held by another process; standing by"))
	if !workerHoldIs(t, database, ciRecordWatchHold, first) {
		t.Fatal("C does not hold the CI record watch's hold at the kill")
	}
	killed := c.signal(t, syscall.SIGKILL)
	c.WaitExit(t, "SIGKILL")
	d.waitForLoggedLine(t, time.Until(killed.Add(frozenHolderTakeOverWithin)), took)
	second := rig.holder(ciRecordWatchHold)
	if second == "" || second == first {
		t.Fatalf("D logged that it took the CI record watch's hold, whose live holder is %q; C's was %q", second, first)
	}
	d.awaitLoggedLine(t, logLine("dispatch delivery: the CI record watch attached and marked every issue with an open head"))

	const recorded = `select ci_record_expires_at is not null from pull_request_heads where repo = $1 and number = 7`
	if migrateRead[bool](t, database, recorded, ciReconcileRepository) {
		t.Fatal("the head already carries the expiry of a CI record, before one is written")
	}
	if _, err := records.Record(testnats.Context(t), contracts.CIObservation{
		Owner: ciReconcileOwner, Repo: ciReconcileName, Number: "7", SHA: ciReconcileHeadSHA, CheckName: "unit", CheckRunID: 901,
		URL: "https://github.com/Acme/Widgets/runs/901", Status: "completed", Conclusion: "success",
		ObservedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "D to mark the issue owed in the write that keeps the expiry of the CI record", func() bool {
		return rig.sqlBool(`select exists (select from pull_request_heads h join check_states_owed o on o.xmin = h.xmin
			where h.repo = $1 and h.number = 7 and h.ci_record_expires_at is not null and o.issue_key = $2)`,
			ciReconcileRepository, textversionstest.Issue)
	})
	if !workerHoldIs(t, database, ciRecordWatchHold, second) {
		t.Fatal("D does not hold the CI record watch's hold after its mark")
	}
}

const shortestWorkerHold = 6 * time.Second

const unpacedWALBytesPerSecond = int64(1) << 40

func requireMergeWindowOff(t *testing.T, p *dispatchProcess) {
	t.Helper()
	started := p.startedJobs(t)
	if name := jobs[jobMergeWindow].name; slices.Contains(started, name) {
		t.Fatalf("%s started without a merge window list", name)
	}
}

func (r *workerTakeoverRig) sqlBool(query string, args ...any) bool {
	r.t.Helper()
	var yes bool
	if err := r.database.Pool.QueryRow(testwait.Context(r.t), query, args...).Scan(&yes); err != nil {
		r.t.Fatalf("read %s: %v", query, err)
	}
	return yes
}

func (r *workerTakeoverRig) holder(hold string) string {
	r.t.Helper()
	var holder string
	if err := r.database.Pool.QueryRow(testwait.Context(r.t), `
		select coalesce((select holder::text from duty_holds where name = $1 and expires_at > now()), '')
	`, hold).Scan(&holder); err != nil {
		r.t.Fatalf("read the holder of %s: %v", hold, err)
	}
	return holder
}

func (r *workerTakeoverRig) fillPending(row workerTakeover) bool {
	switch row.fill {
	case "search_word_projects":
		return r.sqlBool(`select listed from search_word_projects where project_key = 'TAKE'`)
	case "text_tree_rebuild":
		return r.sqlBool(`select not done from text_tree_rebuild where version = $1`, pmdoc.DisplayTreeVersion)
	case "key_fills":
		return !r.sqlBool(row.doneSQL)
	case "document_block_text_compaction":
		return r.sqlBool(`select whole_due_at is null from document_block_text_compaction`)
	}
	return r.sqlBool("select not done from " + row.fill)
}

func (r *workerTakeoverRig) fillHeld(row workerTakeover, p *dispatchProcess, tag string) bool {
	return r.sqlBool(`select exists (
		select from pg_locks l join pg_stat_activity a using (pid)
		where a.application_name = $1 and a.datname = current_database()
		  and l.locktype = 'advisory' and l.granted and l.objsubid = 2
		  and l.classid = $3::int::oid and l.objid = hashtext($2)::oid
	)`, sessionName(r.t, p, tag+"/dispatch-leases"), row.name, advisorystore.LeaseNamespace)
}

func (r *workerTakeoverRig) waitForFillLock(row workerTakeover, p *dispatchProcess, tag string) {
	r.t.Helper()
	testwait.Eventually(r.t, tag+" to hold "+row.name+" with its fill still owed", func() bool {
		if !r.fillPending(row) {
			r.t.Fatalf("%s finished before %s was observed holding its lock", row.name, tag)
		}
		return r.fillHeld(row, p, tag)
	})
}

func (r *workerTakeoverRig) wakeAfterPass(p *dispatchProcess, row workerTakeover) {
	r.t.Helper()
	testwait.Eventually(r.t, row.name+" boot pass before the wake", func() bool {
		return countLease(p, leaseRan, row.name) > 0
	})
	before := countLease(p, leaseRan, row.name)
	if _, err := r.database.Pool.Exec(testwait.Context(r.t), `select pg_notify($1, '')`, row.wake); err != nil {
		r.t.Fatalf("wake %s: %v", row.name, err)
	}
	testwait.Eventually(r.t, row.name+" pass after the wake", func() bool {
		return countLease(p, leaseRan, row.name) > before
	})
}

func (r *workerTakeoverRig) ciCopyConsumer() *natsgo.ConsumerInfo {
	r.t.Helper()
	info, err := r.js.ConsumerInfo(cievidence.CopiesStream, envoybustest.DispatchCIDurable)
	if err != nil {
		r.t.Fatalf("read consumer %s of %s: %v", envoybustest.DispatchCIDurable, cievidence.CopiesStream, err)
	}
	return info
}

func (r *workerTakeoverRig) consumer(name string) *natsgo.ConsumerInfo {
	r.t.Helper()
	info, err := r.js.ConsumerInfo(testnatsstream.NotificationsStream, name)
	if err != nil {
		r.t.Fatalf("read consumer %s: %v", name, err)
	}
	return info
}

func requireWorkerOutboxTakeover(t *testing.T, database *store.Store, d *dispatchProcess, previous string, killed time.Time) {
	t.Helper()
	const message = "dispatch outbox: took the publisher hold"
	deadline := killed.Add(10 * time.Second)
	testwait.WithinPolling(t, time.Until(deadline), 25*time.Millisecond, "D's live outbox hold", func() bool {
		lines := d.linesMatching(logLine(message))
		if len(lines) == 0 {
			return false
		}
		at := lineTime(t, lines[0])
		holder := roleLogFields(t, d, message)["instance"]
		return !at.Before(killed.Truncate(time.Millisecond)) && !at.After(deadline) &&
			holder != previous && workerHoldIs(t, database, outboxPublisherHold, holder)
	})
}

func (r *workerTakeoverRig) freeze(p *dispatchProcess) time.Time {
	r.t.Helper()
	var at time.Time
	if err := r.database.Pool.QueryRow(testwait.Context(r.t), `select clock_timestamp()`).Scan(&at); err != nil {
		r.t.Fatalf("read the database's time before the freeze: %v", err)
	}
	p.signal(r.t, syscall.SIGSTOP)
	r.t.Cleanup(func() { _ = p.Cmd.Process.Signal(syscall.SIGCONT) })
	waitFrozen(r.t, p, 5*time.Second)
	return at
}

func (r *workerTakeoverRig) renewInPlaceOfC(frozenAt time.Time, held map[string]string) {
	r.t.Helper()
	lost := maps.Clone(held)
	var names, holders []string
	for name, holder := range held {
		names, holders = append(names, name), append(holders, holder)
	}
	rows, err := r.database.Pool.Query(testwait.Context(r.t), `
		update duty_holds h set expires_at = greatest(h.expires_at, now() + make_interval(secs => $4))
		from unnest($1::text[], $2::text[]) as c (name, holder)
		where h.name = c.name and h.holder::text = c.holder and h.expires_at > $3
		returning h.name
	`, names, holders, frozenAt, shortestWorkerHold.Seconds())
	if err != nil {
		r.t.Fatalf("renew C's holds: %v", err)
	}
	renewed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatalf("renew C's holds: %v", err)
	}
	for _, name := range renewed {
		delete(lost, name)
	}
	if len(lost) != 0 {
		r.t.Fatalf("C did not hold these when it was frozen, or another process has taken them since (name and C's holder): %v", lost)
	}
}

func (r *workerTakeoverRig) requireHoldsAfterKill(d *dispatchProcess, killed time.Time) {
	t := r.t
	t.Helper()
	requireWorkerOutboxTakeover(t, r.database, d, r.outboxC, killed)
	remaining := maps.Clone(r.bindings)
	deadline := killed.Add(17 * time.Second)
	reading := testwait.ReadingContext(t)
	testwait.WithinPolling(t, time.Until(deadline), 25*time.Millisecond, "D's intake holds", func() bool {
		for name, before := range remaining {
			hold, err := readDurableHold(reading, r.database, name)
			if err != nil {
				t.Fatal(err)
			}
			takes := d.linesMatching(logLine("dispatch delivery: took the intake's hold", "name", name))
			if hold.live && hold.holder != before.hold.holder && len(takes) != 0 {
				at := lineTime(t, takes[0])
				if !at.Before(killed.Truncate(time.Millisecond)) && !at.After(deadline) {
					delete(remaining, name)
				}
			}
		}
		for durable, before := range r.pulls {
			hold, err := readDurableHold(reading, r.database, durable)
			if err != nil {
				t.Fatal(err)
			}
			takes := d.linesMatching(logLine("dispatch ci intake: took the hold", "durable", envoybustest.DispatchCIDurable))
			if !hold.live || hold.holder == before.holder || len(takes) == 0 {
				return false
			}
			if at := lineTime(t, takes[0]); at.Before(killed.Truncate(time.Millisecond)) || at.After(deadline) {
				return false
			}
		}
		return len(remaining) == 0
	})
}

func (r *workerTakeoverRig) awaitPullHold(p *dispatchProcess, durable string) durableHold {
	r.t.Helper()
	type holdReading struct {
		Hold durableHold
		Err  error
	}
	reading := testwait.ReadingContext(r.t)
	return testwait.Until(r.t, "the process to take "+durable+"'s hold", func() (holdReading, bool) {
		hold, err := readDurableHold(reading, r.database, durable)
		failOnAnswer(r.t, err)
		if err == nil {
			_, err = r.js.ConsumerInfo(cievidence.CopiesStream, envoybustest.DispatchCIDurable)
		}
		return holdReading{Hold: hold, Err: err}, hold.live && err == nil &&
			len(p.linesMatching(logLine("dispatch ci intake: took the hold", "durable", envoybustest.DispatchCIDurable))) > 0
	}).Hold
}

const (
	takeoverStateID     = "3f6b2c8e-91d4-4a7b-b5e0-6c2d8f1a9e47"
	takeoverStateRun    = "5f0c7a3e-2b9d-4e61-8c47-1d3a9b6e2f80"
	takeoverStateSchema = 20261126163320
)

func (r *workerTakeoverRig) seed(a *dispatchProcess) {
	t := r.t
	t.Helper()
	a.createProject(t, "TAKE", "Worker takeover")
	specs := []string{
		"Compaction base.", "Settlement base.", "Ask repair base.", "Edit-notice base.",
		"See dispatch://TAKE-1.", "Block index base.", "Read dispatch://TAKE-1/spec.",
	}
	for i, spec := range specs {
		key, _ := a.createIssueIn(t, "TAKE", fmt.Sprintf("Test document %d", i+1), spec)
		if want := fmt.Sprintf("TAKE-%d", i+1); key != want {
			t.Fatalf("created %s, want %s", key, want)
		}
	}
	a.call(t, http.MethodPost, "/api/v1/issues/TAKE-3/asks",
		`{"question":"What did the closer decide?","options":[{"label":"Keep"},{"label":"Drop"}]}`, http.StatusCreated)
	seedMergedPullRequestSettings(t, r.database)
	seedCIReconcileHead(t, r.database)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /legion/v1/state", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"daemon":{"project":"TAKE","schemaVersion":%d,"stateSeq":1,"stateId":%q,"stateRun":%q},
			"settings":{"dispatch_url":"http://dispatch.internal.example"},
			"issues":{"TAKE-1":{"key":"TAKE-1","phase":"planning","tree":"TAKE-1","status":"doing","slot":{"index":0}}}}`,
			takeoverStateSchema, takeoverStateID, takeoverStateRun)
	})
	legion := httptest.NewServer(mux)
	t.Cleanup(legion.Close)
	tx := r.begin()
	r.exec(tx, `insert into legion_settings (project, state_url, created_by) values ('TAKE', $1, '{"kind":"user","id":"alice"}')`, legion.URL)
	r.exec(tx, `update meaning_vectors_fill set kind = '', id = '', done = false, paused = false, requires_backup = false`)
	r.exec(tx, `update anchor_artifact_spelling_fill set done = false, started_at = null`)
	r.exec(tx, `update key_fill_control set duty = 1, wal_bytes_per_second = $1`, unpacedWALBytesPerSecond)
	r.exec(tx, `insert into check_states_owed (issue_key) values ('TAKE-1')`)
	r.exec(tx, `insert into text_tree_rebuild (version, through, done) values ($1, now(), false)
		on conflict (version) do update set through = excluded.through, done = false`, pmdoc.DisplayTreeVersion)
	seedPastBlockText(func(query string, args ...any) { r.exec(tx, query, args...) }, "TAKE-1")
	if err := tx.Commit(testwait.Context(t)); err != nil {
		t.Fatalf("commit the fill seeds: %v", err)
	}
	listSearchWordCounts(t, r.database, "TAKE")
}

func listSearchWordCounts(t *testing.T, database *store.Store, project string) {
	t.Helper()
	ctx := testwait.Context(t)
	for {
		taken, err := database.DrainSearchItemsQueue(ctx, dispatchversions.HeadForm)
		if err != nil {
			t.Fatalf("drain the search items queue: %v", err)
		}
		if taken == 0 {
			break
		}
	}
	if err := database.RecountSearchWordCounts(ctx, project); err != nil {
		t.Fatal(err)
	}
}

func (r *workerTakeoverRig) holdFillCursors() pgx.Tx {
	r.t.Helper()
	tx := r.begin()
	for _, row := range workerTakeovers {
		switch row.fill {
		case "":
		case "search_word_projects":
			r.exec(tx, `select pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0)`)
		case "text_tree_rebuild":
			r.exec(tx, `select 1 from text_tree_rebuild where version = $1 for update`, pmdoc.DisplayTreeVersion)
		case "key_fills":
			r.exec(tx, `select pg_advisory_xact_lock(8150071)`)
		default:
			r.exec(tx, `select 1 from `+row.fill+` for update`)
		}
	}
	return tx
}

func (r *workerTakeoverRig) stageOwedWork() pgx.Tx {
	r.t.Helper()
	tx := r.begin()
	for _, statement := range []string{
		`insert into architecture_sources (project_key, repo, branch, enabled, installation_id, created_by)
			values ('TAKE', 'acme/arch', 'main', true, 77, '{"kind":"user","id":"alice"}')`,
		`update delivery_settings set last_reconcile_at = null, last_error = null`,
		`insert into comments (issue_key, author, body) values ('TAKE-1', '{"kind":"user","id":"alice"}', 'zqxpl')`,
		`update refs set excerpt_version = null where from_kind = 'artifact' and from_id = ` + takeoverExcerptDoc + `::text and to_kind = 'issue' and to_id = 'TAKE-1'`,
		`insert into artifact_versions (artifact_id, number, markdown, authors)
			select artifact_id, max(number) + 1, 'After a human edit.', '[]' from artifact_versions
			where artifact_id = ` + takeoverNoticeDoc + ` group by artifact_id`,
		`insert into document_edit_notices (artifact_id, from_version, to_version, editors, last_editor, due_at)
			select artifact_id, max(number) - 1, max(number), '["alice"]', '{"kind":"user","id":"alice"}', now() - interval '1 second'
			from artifact_versions where artifact_id = ` + takeoverNoticeDoc + ` group by artifact_id`,
		`insert into document_block_versions (artifact_id) values (` + takeoverBlockDoc + `)
			on conflict (artifact_id) do update set version = null, store_owed_at = now()`,
		`insert into refs_forms_owed (kind, id) values ('artifact', ` + takeoverFormsDoc + `)
			on conflict (kind, id) do update set enqueued_at = now()`,
		`update issues set status = 'done', closed_at = now(), updated_at = now() where key = 'TAKE-3'`,
		`insert into request_keys (login, idempotency_key, request_digest, method, path, created_at)
			values ('alice', 'takeover-expired', 'digest', 'POST', '/api/v1/issues', now() - interval '2 days')`,
		`insert into dpop_proofs values ('takeover-expired', 'https://dispatch.test/', now() - interval '1 hour')`,
		`with stale as (
				insert into server_processes (instance, commit, heartbeat_at, signing_keys, owner_lock_protocol)
				values (gen_random_uuid(), 'takeover-stale', now() - interval '11 minutes', '{stale}', ` + strconv.Itoa(store.OwnerLockProtocol) + `)
				returning instance
			)
			insert into server_process_session_recording (instance, session_recording) select instance, 1 from stale`,
		`insert into check_states_owed (issue_key) values ('TAKE-2'), ('TAKE-5')`,
	} {
		r.exec(tx, statement)
	}
	r.exec(tx, `with comment as (
		insert into comments (issue_key, author, body)
		values ('TAKE-1', '{"kind":"user","id":"alice"}', 'Owed at takeover')
		returning id
	)
	insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at)
	select id, 'session:' || $1, 1, 'steer', $1, 'pending', now() - interval '10 minutes', now() - interval '10 minutes' from comment`, resumeSession.SessionID)
	appendUpdates := func(docQuery string, texts ...string) int64 {
		r.t.Helper()
		ctx := poolguard.WithTransactionTracking(testwait.Context(r.t))
		var artifact string
		if err := tx.QueryRow(ctx, `select `+docQuery+`::text`).Scan(&artifact); err != nil {
			r.t.Fatal(err)
		}
		return appendDocUpdates(r.t, ctx, r.database, tx, artifact, texts...)
	}
	r.compactionHead = appendUpdates(takeoverCompactionDoc, "Fold one.", "Fold two.", "Fold three.")
	r.exec(tx, `update doc_updates set created_at = now() - interval '1 hour' where artifact_id = `+takeoverCompactionDoc)
	r.exec(tx, `delete from doc_settlements_pending where artifact_id = `+takeoverCompactionDoc)
	appendUpdates(takeoverSettlementDoc, "The version that the surviving worker settles.")
	r.exec(tx, `update doc_settlements_pending set marked_at = now() - interval '2 minutes' where artifact_id = `+takeoverSettlementDoc)
	r.appendEvent(tx, "TAKE-1", "issue.updated", model.IssueEventPayload{Issue: model.Issue{Key: "TAKE-1", Title: takeoverOutboxTitle}})
	var nodeless string
	if err := tx.QueryRow(testwait.Context(r.t), `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('TAKE-1', 'TAKE', 'nodeless', 'Nodeless.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&nodeless); err != nil {
		r.t.Fatalf("write a document with no node, as an older build does: %v", err)
	}
	r.appendEvent(tx, "TAKE-1", "artifact.created", model.ArtifactCreatedEventPayload{Artifact: model.Artifact{ID: nodeless}})
	seedDuePush(func(query string, args ...any) { r.exec(tx, query, args...) }, "TPUSH", r.pushDevice)
	return tx
}

func (r *workerTakeoverRig) cancelStagedWaiters(ctx context.Context, seed pgx.Tx, p *dispatchProcess, tag string) {
	r.t.Helper()
	var blocker int32
	if err := seed.QueryRow(ctx, `select pg_backend_pid()`).Scan(&blocker); err != nil {
		r.t.Fatalf("read the staged transaction's backend PID: %v", err)
	}
	process := roleProcessID(r.t, p)
	var before []string
	testwait.Until(r.t, "each backend of "+tag+" to wait for its client or to stand behind another transaction than the staged one, and to have run nothing since the reading before",
		func() ([]string, bool) {
			pending, backends := r.cancelBehind(ctx, blocker, process, tag)
			unchanged := slices.Equal(backends, before)
			before = backends
			return pending, len(pending) == 0 && unchanged
		})
}

func (r *workerTakeoverRig) awaitKilledBackendsGone(ctx context.Context, blocker int32, process, tag string) {
	r.t.Helper()
	testwait.Until(r.t, "each backend of "+tag+", which was killed, to be gone", func() ([]string, bool) {
		_, backends := r.cancelBehind(ctx, blocker, process, tag)
		return backends, len(backends) == 0
	})
}

func (r *workerTakeoverRig) cancelBehind(ctx context.Context, blocker int32, process, tag string) (pending, backends []string) {
	r.t.Helper()
	if err := r.database.Pool.QueryRow(ctx, `
		with activity as materialized (
			select pid, application_name, query, wait_event, state_change,
			       pg_blocking_pids(pid) as blockers
			from pg_stat_activity
			where datname = current_database() and right(application_name, 36) = $1
		)
		select array_agg(format('%s (pid %s, %s): %s', application_name, pid,
		                         case when $2 = any(blockers) then 'cancel sent: ' || pg_cancel_backend(pid)::text
		                              else 'waits for ' || coalesce(wait_event, 'nothing') end, query))
		         filter (where $2 = any(blockers) or (wait_event is distinct from 'ClientRead' and cardinality(blockers) = 0)),
		       array_agg(format('pid %s since %s: %s', pid, state_change, query) order by pid)
		from activity
	`, process, blocker).Scan(&pending, &backends); err != nil {
		r.t.Fatalf("read %s's statements and cancel those behind the staged work: %v", tag, err)
	}
	return pending, backends
}

func (r *workerTakeoverRig) begin() pgx.Tx {
	r.t.Helper()
	tx, err := r.database.Pool.Begin(testwait.Context(r.t))
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.t.Context()), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(ctx)
	})
	return tx
}

func (r *workerTakeoverRig) exec(tx pgx.Tx, query string, args ...any) {
	r.t.Helper()
	if _, err := tx.Exec(testwait.Context(r.t), query, args...); err != nil {
		r.t.Fatalf("seed %s: %v", query, err)
	}
}

func appendDocUpdates(t *testing.T, ctx context.Context, database *store.Store, tx pgx.Tx, artifact string, texts ...string) int64 {
	t.Helper()
	versioned := docs.NewPgVersioned(database)
	document := crdt.New()
	fragment := document.GetXmlFragment("prosemirror")
	var head int64
	for _, text := range texts {
		tree, err := pmdoc.Parse(text)
		if err != nil {
			t.Fatal(err)
		}
		prior := document.StateVector()
		if err := document.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, tree) }); err != nil {
			t.Fatal(err)
		}
		version, err := versioned.AppendUpdateTx(ctx, tx, artifact, crdt.EncodeStateAsUpdateV1(document, prior), true)
		if err != nil {
			t.Fatalf("append update to %s: %v", artifact, err)
		}
		head = int64(version)
	}
	return head
}

func (r *workerTakeoverRig) appendEvent(tx pgx.Tx, issue, kind string, payload any) {
	r.t.Helper()
	if _, err := events.NewBroker().Append(poolguard.WithTransactionTracking(testwait.Context(r.t)), tx, model.Event{
		IssueKey: &issue, Type: kind, Actor: model.Actor{Kind: "user", ID: "alice"}, Notify: true, Payload: payload,
	}); err != nil {
		r.t.Fatalf("append %s to %s: %v", kind, issue, err)
	}
}

func (r *workerTakeoverRig) appendClose() {
	r.t.Helper()
	tx := r.begin()
	r.appendEvent(tx, "TAKE-3", "issue.closed", model.IssueEventPayload{Issue: model.Issue{Key: "TAKE-3", Title: "Test document 3", Status: "done"}})
	if err := tx.Commit(testwait.Context(r.t)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *workerTakeoverRig) requestVerify() uint64 {
	r.t.Helper()
	key := cirecord.Key(ciReconcileOwner, ciReconcileName, "8", ciReconcileHeadSHA)
	value := fmt.Sprintf(`{"kind":"verify","owner":%q,"repo":%q,"number":"8","sha":%q,"generation":1}`,
		ciReconcileOwner, ciReconcileName, ciReconcileHeadSHA)
	revision, err := r.ci.Put("verify."+key, []byte(value))
	if err != nil {
		r.t.Fatalf("request CI verification: %v", err)
	}
	return revision
}

func (r *workerTakeoverRig) verified(revision uint64) bool {
	r.t.Helper()
	key := cirecord.Key(ciReconcileOwner, ciReconcileName, "8", ciReconcileHeadSHA)
	entry, err := r.ci.Get(key)
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return false
	}
	if err != nil {
		r.t.Fatal(err)
	}
	var state cirecord.State
	if err := json.Unmarshal(entry.Value(), &state); err != nil {
		r.t.Fatal(err)
	}
	return state.VerifiedRev >= revision
}

func (r *workerTakeoverRig) publishIntakes() {
	r.t.Helper()
	publishMergedPullRequests(r.t, r.js, "takeover", 9, 1, 0)
	publishEnvelope(r.t, r.js, "agent", contracts.LegionStateSubject("take"), "takeover-state", fmt.Sprintf(
		`{"project":"TAKE","run":%q,"stateId":%q,"firstSeq":2,"seq":2,"at":%q,"events":[
			{"seq":2,"kind":"change","issue":"TAKE-1","changes":[{"field":"phase","old":"planning","new":"implementing"}]}]}`,
		takeoverStateRun, takeoverStateID, time.Now().UTC().Format(time.RFC3339Nano)))
	testwait.Until(r.t, "C's last fetch of "+envoybustest.DispatchCIDurable+" to expire", func() (int, bool) {
		waiting := r.ciCopyConsumer().NumWaiting
		return waiting, waiting == 0
	})
	subject := contracts.GitHubCICopyReferenceStreamSubject(contracts.GithubCICopySubject("acme", "takeover", "workflow_job", "completed"))
	data, err := json.Marshal(contracts.Envelope{
		EventID: "event-ci-takeover", Source: "github", SourceEventID: "ci-takeover", Topic: subject,
		DedupeKey: contracts.GithubCICopyDedupeKey("ci-takeover"), IssuedAt: 1, PayloadSummary: "workflow_job", Payload: `{}`,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.js.PublishMsg(&natsgo.Msg{Subject: subject, Data: data, Header: natsgo.Header{natsgo.MsgIdHdr: []string{"ci-takeover"}}}); err != nil {
		r.t.Fatalf("publish a CI copy: %v", err)
	}
}

func publishEnvelope(t *testing.T, js natsgo.JetStreamContext, source, subject, id, payload string) {
	t.Helper()
	envelope, err := json.Marshal(contracts.Envelope{
		EventID: id, Source: source, SourceEventID: id, Topic: subject, DedupeKey: id,
		IssuedAt: time.Now().UnixMilli(), Payload: payload, TraceID: id,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish(subject, envelope, natsgo.MsgId(id)); err != nil {
		t.Fatalf("publish %s: %v", subject, err)
	}
}

func takeoverGitHub(t *testing.T, architectureURL string) (map[string]string, *githubtest.Webhook) {
	t.Helper()
	return workerGitHub(t, architectureURL, newMergedPullRequestFake(), false)
}

func workerGitHub(t *testing.T, architectureURL string, pulls *mergedPullRequestFake, rateReadings bool) (map[string]string, *githubtest.Webhook) {
	t.Helper()
	key, pem := githubtest.Key(t)
	const clientID = "Iv1.multiprocess"
	webhook := githubtest.NewWebhook(t, &key.PublicKey, clientID, nil)
	ci := startCIReconcileGitHub(t)
	proxy := func(address string) *httputil.ReverseProxy {
		target, err := url.Parse(address)
		if err != nil {
			t.Fatal(err)
		}
		return httputil.NewSingleHostReverseProxy(target)
	}
	hookProxy, architectureProxy, ciProxy := proxy(webhook.URL()), proxy(architectureURL), proxy(ci.URL)
	pullProxy := proxy(pulls.serve(t, "worker"))
	reset := time.Now().Add(time.Hour)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		path := req.URL.Path
		switch {
		case strings.HasPrefix(path, "/app/hook/deliveries"):
			hookProxy.ServeHTTP(w, req)
		case rateReadings && req.Method == http.MethodPost && path == "/app/installations/77/access_tokens":
			// The rig's default fake mints ghs_multiprocess for installation 1, and the counter names a
			// reply's installation by its token, so a shared token would count 77's replies under 1.
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"token":"ghs_worker_alone_77","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		case strings.HasPrefix(path, "/repos/acme/arch/"), strings.HasPrefix(path, "/app/installations/77/"):
			if rateReadings && strings.HasPrefix(req.Header.Get("Authorization"), "Bearer ghs_") {
				writeTestRateHeaders(w.Header(), githubrate.Core, 19, 5000, reset)
			}
			architectureProxy.ServeHTTP(w, req)
		case rateReadings && path == "/app/installations":
			_, _ = io.WriteString(w, `[{"id":77,"app_id":4242,"app_slug":"example-app","account":{"login":"acme"},"permissions":{"contents":"read"}}]`)
		case strings.HasPrefix(strings.ToLower(path), "/repos/"+strings.ToLower(ciReconcileRepository)+"/"):
			ciProxy.ServeHTTP(w, req)
		case req.Method == http.MethodPost && path == "/graphql":
			body, err := io.ReadAll(req.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if answer, ok := workerAloneMergeStateAnswer(body); ok {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, answer)
				return
			}
			req.Body = io.NopCloser(bytes.NewReader(body))
			pullProxy.ServeHTTP(w, req)
		default:
			pullProxy.ServeHTTP(w, req)
		}
	}))
	t.Cleanup(server.Close)
	env := githubAppEnv(t, server.URL)
	env["DISPATCH_APP_PEM_B64"] = base64.StdEncoding.EncodeToString([]byte(pem))
	env["DISPATCH_VERDICT_APP_ID"] = ciReconcileVerdictApp
	return env, webhook
}
