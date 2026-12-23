package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// compared is whether the scenario's run is compared whole with a run of another build: a merge
// GitHub refuses (Refuse) or a stack merge it fails (StackFailure). Such a run holds every
// background pass it does not need, so what the two runs differ in is what their builds do.
func (s runtimeScenario) compared() bool {
	return len(s.Refuse) != 0 || s.StackFailure != ""
}

// holdDuties takes each duty lease of names on a connection of its own, as duty.Exclusive takes
// it, so a pass that tries the lease skips; the answer releases them all.
func (h *mergeBotRuntime) holdDuties(names []string) func() {
	h.t.Helper()
	conn, err := pgx.Connect(h.t.Context(), h.database.Pool.Config().ConnString())
	if err != nil {
		h.t.Fatal(err)
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := conn.Close(ctx); err != nil {
				h.t.Error(err)
			}
		})
	}
	h.t.Cleanup(release)
	for _, name := range names {
		if _, err := conn.Exec(h.t.Context(), `select pg_advisory_lock($1,hashtext($2))`, int32(0x4C4F4F50), name); err != nil {
			h.t.Fatal(err)
		}
	}
	return release
}

// runtimeIdleHolds are the duty_holds rows a compared run places before Dispatch starts, each the
// hold of a loop that takes it before it does anything and retries while another holder holds it
// live: the CI intake's, which it takes before it binds its durable (duty.TryHold,
// delivery/ci_event_intake.go:179-192 and held_durable.go:63 at 298a7f84). Held so, the intake
// never binds, so it writes no ci_event_positions or ci_event_projections row, and each tree's
// dump compares those tables empty.
var runtimeIdleHolds = []string{"delivery-intake-" + bus.DispatchCIDurable}

// runtimeIdleHolder holds runtimeIdleHolds: a holder no process draws, the same in every run, so the
// rows compare equal across trees.
var runtimeIdleHolder = uuid.MustParse("6d657267-6542-4f74-8000-0000000000c1")

// placeIdleHolds inserts each of runtimeIdleHolds, held by runtimeIdleHolder with no expiry, so no
// take finds it lapsed.
func placeIdleHolds(ctx context.Context, db duty.Holds) error {
	for _, name := range runtimeIdleHolds {
		if _, err := db.Exec(ctx, `insert into duty_holds(name,holder,expires_at) values($1,$2,'infinity')`, name, runtimeIdleHolder); err != nil {
			return fmt.Errorf("place the idle hold %s: %w", name, err)
		}
	}
	return nil
}

// holdStagingClaim moves the bot's staging claim a day ahead from inside the stand-in's answer to
// the run's final merge request: the step that reads the answer still ends the landing, and no
// later step stages the same heads again. It keeps the claim's earlier value, which must not be
// later than the staging's end.
func (h *mergeBotRuntime) holdStagingClaim() error {
	if !h.heldStagingClaim.IsZero() {
		return fmt.Errorf("the final merge answer repeated after the staging claim was held at %s", h.heldStagingClaim)
	}
	return h.database.Pool.QueryRow(h.t.Context(), `with prior as materialized (
		select claimed_at from merge_bot_staging_claims where repo=$1 for update
	) update merge_bot_staging_claims c set claimed_at=clock_timestamp()+interval '1 day'
	from prior where c.repo=$1 returning prior.claimed_at`, runtimeRepo).Scan(&h.heldStagingClaim)
}

// runtimeHorizonBound bounds runtimeAwaitHorizon. The server's horizon writes its row at the first
// observation a second past its last try (horizonPersistEvery, events/horizon.go) and gives that
// write up to horizonPersistTimeout (2 s); a wake each r4EventLogResetPoll brings the observation
// within a poll of the earliest it can write. So one try ends within 1 s + 2 s + a poll of the
// wait's start, and the bound allows a second try after one that fails.
const runtimeHorizonBound = 2 * (time.Second + 2*time.Second + r4EventLogResetPoll)

// runtimeHorizonOwed names the events of the run's log that the persisted event horizon does not
// cover, and "" once it stands at the newest. The row stands at an event only while that event
// still carries the row's safe_at (persistedHorizonSQL, events/horizon.go).
func runtimeHorizonOwed(ctx context.Context, db r4FactReader) (string, error) {
	var safe int64
	if err := db.QueryRow(ctx, `select coalesce((select h.safe from event_horizon h
		join events e on e.id = h.safe and e.created_at = h.safe_at where h.id = 1), 0)`).Scan(&safe); err != nil {
		return "", fmt.Errorf("read the persisted event horizon: %w", err)
	}
	rows, err := db.Query(ctx, `select id, type from events where id > $1 order by id`, safe)
	if err != nil {
		return "", fmt.Errorf("read the events above the persisted event horizon: %w", err)
	}
	lacked, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var id int64
		var kind string
		err := row.Scan(&id, &kind)
		return fmt.Sprintf("%d (%s)", id, kind), err
	})
	if err != nil {
		return "", fmt.Errorf("read the events above the persisted event horizon: %w", err)
	}
	if len(lacked) == 0 {
		return "", nil
	}
	return fmt.Sprintf("event_horizon stands at safe %d, short of events %s", safe, strings.Join(lacked, ", ")), nil
}

// runtimeAwaitHorizon waits until the persisted event horizon covers every event of db's log, and
// fails naming the events it lacks once bound has passed. The horizon writes its row only from an
// observation, and a run's last event can come within a second of the write before it, so with no
// later event the row would stay short in some runs and not others. Each poll that finds events
// lacked sends the notification an event's insert sends (api.EventsChannel; the events_notify
// trigger, migration 0107, fires on insert alone), which wakes the event log's readers and with
// them an observation of the horizon.
func runtimeAwaitHorizon(ctx context.Context, db r4EventLogReaders, bound, poll time.Duration) error {
	start := time.Now()
	for {
		owed, err := runtimeHorizonOwed(ctx, db)
		if err != nil {
			return err
		}
		if owed == "" {
			return nil
		}
		if time.Since(start) >= bound {
			return fmt.Errorf("the event horizon did not cover the run's events within %s: %s", bound, owed)
		}
		if _, err := db.Exec(ctx, `select pg_notify($1, '')`, api.EventsChannel); err != nil {
			return fmt.Errorf("wake the event log's readers: %w", err)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the event horizon: %w", ctx.Err())
		case <-time.After(poll):
		}
	}
}

// runtimePublishBound bounds runtimeAwaitPublished. Each event's insert wakes the outbox (the
// events_notify trigger of migration 0107 notifies dispatch_events, which the outbox listens on,
// outbox/lease.go:25 at B ccd91893 and H), whose batch waits for an undecided mention at most
// mentionPendingDelay, 2 s, and records what it published within recordTimeout, 5 s
// (outbox/publisher.go:49,55 at B ccd91893, :50,56 at H); the bound allows a second batch after one
// that fails, and a poll.
const runtimePublishBound = 2*(2*time.Second+5*time.Second) + r4EventLogResetPoll

// runtimeUnpublished names each event of db's log the outbox has not published (events.published_at
// null), with its type and the time it backs off until, or "" where it published them all.
func runtimeUnpublished(ctx context.Context, db r4FactReader) (string, error) {
	rows, err := db.Query(ctx, `select id, type, coalesce(next_attempt_at::text, '') from events where published_at is null order by id`)
	if err != nil {
		return "", fmt.Errorf("read the run's unpublished events: %w", err)
	}
	owed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var id int64
		var kind, next string
		err := row.Scan(&id, &kind, &next)
		if next != "" {
			return fmt.Sprintf("%d (%s, backing off until %s)", id, kind, next), err
		}
		return fmt.Sprintf("%d (%s)", id, kind), err
	})
	if err != nil {
		return "", fmt.Errorf("read the run's unpublished events: %w", err)
	}
	if len(owed) == 0 {
		return "", nil
	}
	return "the outbox has not published events " + strings.Join(owed, ", "), nil
}

// runtimeAwaitPublished waits until the outbox has published every event of db's log, the end of a
// compared run's span, and fails naming each event it has not once bound has passed. It wakes
// nothing: each event's own insert woke the outbox.
func runtimeAwaitPublished(ctx context.Context, db r4FactReader, bound, poll time.Duration) error {
	start := time.Now()
	for {
		owed, err := runtimeUnpublished(ctx, db)
		if err != nil {
			return err
		}
		if owed == "" {
			return nil
		}
		if time.Since(start) >= bound {
			return fmt.Errorf("within %s, %s", bound, owed)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the outbox's publication: %w", ctx.Err())
		case <-time.After(poll):
		}
	}
}

// captureRefusal keeps a compared run for runtimeComparison: every table of the database, and the
// run's generated values by role, which the comparison binds to the other build's. The persisted
// event horizon must still cover the run's log, and the outbox must have published each of its
// events, as the dump is read.
func (h *mergeBotRuntime) captureRefusal(name string, staging mergebot.Staging) {
	h.t.Helper()
	for _, owedOf := range []func(context.Context, r4FactReader) (string, error){runtimeHorizonOwed, runtimeUnpublished} {
		if owed, err := owedOf(h.t.Context(), h.database.Pool); err != nil {
			h.t.Fatal(err)
		} else if owed != "" {
			h.t.Fatalf("right before the dump, %s", owed)
		}
	}
	if err := storetest.WriteDatabaseDump(h.t.Context(), h.database.Pool, filepath.Join(h.trace, "tables.json"), h.startedAt); err != nil {
		h.t.Fatal(err)
	}
	commits := map[string]string{"base": h.base}
	for _, pull := range h.pulls {
		commits[fmt.Sprintf("pull-%d", pull.Number)] = pull.Head
		if pull.MergeCommit != "" {
			commits[fmt.Sprintf("squash-%d", pull.Number)] = pull.MergeCommit
		}
	}
	for i, commit := range staging.Commits {
		commits[fmt.Sprintf("staging-%d", i+1)] = commit
	}
	buildCommit := os.Getenv("MERGE_BOT_RUNTIME_SERVER_COMMIT")
	if buildCommit == "" {
		buildCommit = h.origin.Git(h.t, h.root, "rev-parse", "HEAD")
	}
	ca, err := os.ReadFile(h.broker.CAFile)
	if err != nil {
		h.t.Fatal(err)
	}
	runtimeWrite(h.t, filepath.Join(h.trace, "run.json"), runtimeJSON(h.t, map[string]any{
		"case": name, "role": os.Getenv("MERGE_BOT_RUNTIME_ROLE"), "run_id": os.Getenv("MERGE_BOT_RUNTIME_RUN_ID"),
		"commits": commits, "staging": staging.ID, "group": staging.Group,
		"github_url": h.githubURL, "worker_url": h.workerURL, "origin_url": h.origin.URL(),
		"broker_proxy_url": h.broker.ProxyURL, "broker_ca": string(ca),
		"binary": h.binary, "build_commit": buildCommit, "day": h.day, "old_claimed_at": h.heldStagingClaim,
	}))
}
