package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/dispatch/internal/duty"
	"github.com/cybermonklabs/legion/dispatch/internal/events"
	"github.com/cybermonklabs/legion/dispatch/internal/github"
	"github.com/cybermonklabs/legion/dispatch/internal/github/githubtest"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/commitfaulttest"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/metrics"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func TestATokenWriteOfAnEarlierHoldLeavesTheStartALaterHoldOfTheSameDurableRecorded(t *testing.T) {
	t.Parallel()
	for _, built := range []struct {
		name    string
		durable func(t *testing.T, leases DurableLeases, config natsgo.ConsumerConfig) *heldDurable
	}{
		{"an intake's durable", func(t *testing.T, leases DurableLeases, config natsgo.ConsumerConfig) *heldDurable {
			d := newHeldDurable(tuningFor(t), intakeTestClient(t), leases, func(*intakeTuning) natsgo.ConsumerConfig { return config },
				intakeKeyWithoutWindow, func(*intakeDelivery, intakeMessage) {})
			return &d
		}},
		{"the Legion state intake's durable", func(t *testing.T, leases DurableLeases, config natsgo.ConsumerConfig) *heldDurable {
			held := NewHeldDurable(intakeTestClient(t), leases, func() natsgo.ConsumerConfig { return config },
				intakeKeyWithoutWindow, func(HeldMessage) {}, nil, nil)
			return &held.heldDurable
		}},
	} {
		for _, seeded := range []bool{false, true} {
			name := built.name + ", a start of the later hold's own"
			if seeded {
				name = built.name + ", the start the row recorded before, recorded again"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				pool, ctx := deliveryTestPool(t)
				config := deliveryConsumerConfig(tuningFor(t))
				d := built.durable(t, deliveryTestLeases(t, pool), config)
				d.holdClock = fakeIntakeClock()
				holdName := intakeHoldName(d.name)
				pending := intakeHoldToken{subject: config.DeliverSubject, start: 7}
				if seeded {
					if _, err := pool.Exec(ctx, `insert into duty_holds (name, holder, token, expires_at) values ($1, gen_random_uuid(), $2, now())`,
						holdName, pending.String()); err != nil {
						t.Fatalf("record a start in a lapsed row of another holder: %v", err)
					}
				}

				if d.takeHold(ctx); !d.holds() {
					t.Fatal("control: the durable's first take did not take its hold")
				}
				first := d.hold
				t.Cleanup(func() { _ = first.Release(context.Background()) })
				lapseHoldRow(t, pool, d.holder)
				d.hold, d.settled = nil, nil

				if d.takeHold(ctx); !d.holds() {
					t.Fatal("control: the durable's second take did not take the lapsed hold")
				}
				second := d.hold
				t.Cleanup(func() { _ = second.Release(context.Background()) })
				if err := second.SetToken(ctx, pending.String()); err != nil {
					t.Fatalf("record the second hold's take-over start: %v", err)
				}

				late := first.SetToken(ctx, intakeHoldToken{subject: config.DeliverSubject}.String())
				token, _, err := duty.HoldToken(ctx, pool, holdName)
				if err != nil {
					t.Fatalf("read the hold's token: %v", err)
				}
				if got := parseIntakeHoldToken(token); got.start != pending.start {
					t.Fatalf("the first hold's late token write (error %v) left the token %q; want the second hold's %q, start %d",
						late, token, pending.String(), pending.start)
				}
				if !errors.Is(late, duty.ErrHoldLost) {
					t.Fatalf("the first hold's late token write answered %v, want duty.ErrHoldLost", late)
				}
			})
		}
	}
}

func TestTheHandlingOfAHolderThatLostItsFencedHoldWritesNothingOnceASuccessorBound(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	if _, err := pool.Exec(ctx, `create table fenced_writes (holder text primary key)`); err != nil {
		t.Fatal(err)
	}
	config := deliveryConsumerConfig(tuningFor(t))
	bind := func(who string) (*heldDurable, context.Context) {
		t.Helper()
		d := newHeldDurable(tuningFor(t), nil, deliveryTestLeases(t, pool), func(*intakeTuning) natsgo.ConsumerConfig { return config },
			intakeKeyWithoutWindow, func(*intakeDelivery, intakeMessage) {})
		d.fencedHold, d.holdClock = true, fakeIntakeClock()
		if d.takeHold(ctx); !d.holds() {
			t.Fatalf("control: the %s did not take the durable's hold", who)
		}
		hold := d.hold
		t.Cleanup(func() { _ = hold.Release(context.Background()) })
		handling, abandon, err := d.handlingContext(ctx)
		if err != nil {
			t.Fatalf("the %s's bind: %v", who, err)
		}
		t.Cleanup(abandon)
		return &d, handling
	}
	former, formerHandling := bind("former holder")
	lapseHoldRow(t, pool, former.holder)
	_, successorHandling := bind("successor")

	if _, err := duty.ExecFenced(formerHandling, pool, `insert into fenced_writes (holder) values ('former')`); !errors.Is(err, duty.ErrFenced) {
		t.Fatalf("the former holder's handling wrote with %v, want %v", err, duty.ErrFenced)
	}
	if cause := context.Cause(formerHandling); !errors.Is(cause, duty.ErrFenced) {
		t.Errorf("the former holder's handling goes on after its refused write (cause %v), want it ended by %v", cause, duty.ErrFenced)
	}
	if _, err := duty.ExecFenced(successorHandling, pool, `insert into fenced_writes (holder) values ('successor')`); err != nil {
		t.Fatalf("the successor's handling: %v", err)
	}
	rows, err := pool.Query(ctx, `select holder from fenced_writes order by holder`)
	if err != nil {
		t.Fatal(err)
	}
	written, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || !slices.Equal(written, []string{"successor"}) {
		t.Fatalf("written by %q (%v), want the successor alone", written, err)
	}
}

// The floor-age gauge of a held durable reads 0 at a check that sees no message wait for its
// acknowledgement, and after the process stops, loses its hold, or checks with no subscription held,
// whatever it read before. The age of a waiting message, which needs the stream, is read by
// TestTheAckFloorAgeOfANewSubscriptionIsTheStreamAgeOfTheMessageItsDurableWaitsOn.
//
// Fails where a check that sees no message wait sets no gauge, and where a stop or the loss of the
// hold leaves the last sample, as it does at e2d631e0.
func TestTheAckFloorAgeReadsZeroWhileNoMessageWaitsAndOnceTheProcessLetsGo(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	WithMetrics(registry)(tuningFor(t))
	d := &heldDurable{name: "delivery-events-under-test", tuning: tuningFor(t), holdClock: fakeIntakeClock(), subject: "_INBOX.first"}
	floorAge := func() string { return registryValue(registry, floorAgeGauge, `name="delivery-events-under-test"`) }
	seed := func(before string) {
		t.Helper()
		d.tuning.metrics.ackFloorAge(d.name, time.Minute)
		if got := floorAge(); got != "60" {
			t.Fatalf("control: before %s the floor age reads %q, want the 60 set", before, got)
		}
	}
	seed("a check with no message waiting")
	d.observeAckFloor(t.Context(), &natsgo.ConsumerInfo{AckFloor: natsgo.SequenceInfo{Stream: 11}})
	if got := floorAge(); got != "0" {
		t.Fatalf("after a check with no message waiting the floor age reads %q, want 0:\n%s", got, registry.Text(floorAgeGauge))
	}
	for _, ending := range []struct {
		what string
		end  func()
	}{
		{what: "a stop", end: func() { d.stop(t.Context()) }},
		{what: "the loss of the hold", end: d.letGoOfLostHold},
		{what: "a check with no subscription held", end: func() {
			d.subject = ""
			d.check(t.Context())
		}},
	} {
		d.subject = "_INBOX.before " + ending.what
		seed(ending.what)
		ending.end()
		if got := floorAge(); got != "0" {
			t.Fatalf("after %s the floor age reads %q, want 0", ending.what, got)
		}
	}
}

// A check of a held durable that still delivers to the intake's subscription sets the durable's
// floor-age gauge from the consumer it reads.
//
// Fails where a check reads the durable and sets no gauge.
func TestACheckOfAHeldDurableSetsItsFloorAge(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	WithMetrics(registry)(tuningFor(t))
	client := intakeTestClient(t)
	config := deliveryConsumerConfig(tuningFor(t))
	if _, err := client.JS().AddConsumer(testnatsstream.NotificationsStream, &config); err != nil {
		t.Fatalf("create the durable: %v", err)
	}
	d := newHeldDurable(tuningFor(t), client, nil, deliveryConsumerConfig, nil, nil)
	d.subject = config.DeliverSubject
	d.check(t.Context())
	if d.subject != config.DeliverSubject {
		t.Fatalf("control: the check let go of the subscription the durable delivers to: %q, want %q", d.subject, config.DeliverSubject)
	}
	if got := registryValue(registry, "dispatch_delivery_ack_floor_age_seconds", `name="`+config.Durable+`"`); got != "0" {
		t.Fatalf("after a check of a durable with no message waiting the floor age reads %q, want 0:\n%s", got, registry.Text("dispatch_delivery_ack_floor_age_seconds"))
	}
}

func TestAFoundDurablesSavedFloorControlsItsGapAndAFailedGapWriteKeepsThatFloor(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		start uint64
		fails bool
	}{
		{name: "no saved floor"},
		{name: "saved floor at first", start: 11},
		{name: "saved floor above first", start: 12},
		{name: "a failed gap write below first", start: 10, fails: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			logs := captureIntakeLogs(t)
			pool, ctx := deliveryTestPool(t)
			if row.start == 0 {
				if _, err := pool.Exec(ctx, `insert into merge_window_event_positions (repo, stream_seq, applied_at) values ('acme/widgets', 1, clock_timestamp())`); err != nil {
					t.Fatalf("record a position before the durable with no saved start: %v", err)
				}
			}
			client := intakeTestClient(t)
			for range 9 {
				if _, err := client.JS().Publish(envoybustest.DispatchTopicPrefix+"prior-floor", []byte(`{}`)); err != nil {
					t.Fatalf("publish before the saved start: %v", err)
				}
			}
			config := startingAt(deliveryConsumerConfig(tuningFor(t)), 10)
			created, err := client.JS().AddConsumer(testnatsstream.NotificationsStream, &config)
			if err != nil {
				t.Fatalf("create the unbound durable at 10: %v", err)
			}
			publishWindowBody(t, client, "pr.8", "pull_request", windowPullRequestBody("opened", 8, "head-8", "2026-09-03T12:02:00Z", 1, 3, 0))
			if err := client.JS().PurgeStream(testnatsstream.NotificationsStream); err != nil {
				t.Fatalf("purge through sequence 10: %v", err)
			}
			stream, err := client.JS().StreamInfo(testnatsstream.NotificationsStream)
			if err != nil || stream.State.FirstSeq != 11 {
				t.Fatalf("control: stream %+v (%v), want first 11", stream, err)
			}
			saved := intakeHoldToken{subject: config.DeliverSubject, start: row.start}
			holdName := intakeHoldName(consumernames.DispatchDeliveryDurable)
			if _, err := pool.Exec(ctx, `insert into duty_holds (name, holder, token, expires_at) values ($1, gen_random_uuid(), $2, now())`, holdName, saved.String()); err != nil {
				t.Fatalf("save the previous floor: %v", err)
			}
			fault := commitfaulttest.New()
			faulty := storetest.Reopened(t, &store.Store{Pool: pool}, fault.Configure).Pool
			in := newIntake(tuningFor(t), client, faulty, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
			in.windowRepos, in.holdClock = []string{"acme/widgets"}, fakeIntakeClock()
			t.Cleanup(func() { in.stop(context.Background()) })
			if in.takeHold(ctx); !in.holds() {
				t.Fatal("control: the intake did not take its saved hold")
			}
			if row.fails {
				fault.Arm(commitfaulttest.Unsent, "insert into merge_window_event_gaps")
			}
			in.takeOver(ctx)
			if got := windowGapsRecorded(t, ctx, pool); got != 0 {
				t.Errorf("the found durable recorded %d gaps, want none for an absent or at/above-first floor, or a failed gap write", got)
			}
			if !row.fails {
				if in.subject == "" {
					t.Fatalf("the at/above-first takeover bound nothing: %v", logs())
				}
				return
			}
			token, _, err := duty.HoldToken(ctx, pool, holdName)
			if err != nil || token != saved.String() || in.recorded != saved || in.subject != "" {
				t.Fatalf("the failed gap write changed the old start: token=%q local=%+v subject=%q error=%v, want %q unchanged and unbound", token, in.recorded, in.subject, err, saved.String())
			}
			unchanged, err := client.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
			if err != nil || !unchanged.Created.Equal(created.Created) || unchanged.Config.DeliverSubject != config.DeliverSubject {
				t.Fatalf("the failed gap write replaced the durable before recording its loss: consumer=%+v error=%v", unchanged, err)
			}
			in.takeOver(ctx)
			if got := windowGapsRecorded(t, ctx, pool); got == 0 || in.subject == "" {
				t.Errorf("the retry after the unsent gap write left %d gaps and subject %q, want a recorded gap and a bound durable", got, in.subject)
			}
		})
	}
}

func TestAFormerHoldersWriteOfADeliveryIsRefusedAndItsSuccessorsLands(t *testing.T) {
	t.Parallel()
	created := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	merged := created.Add(2 * time.Hour)
	mergedPull := DeliveryPullRequest{Repo: deliveryRepo, Number: 42, Title: "feat: a widget", URL: "https://github.com/acme/widgets/pull/42",
		Author: "octocat", CreatedAt: &created, MergedAt: &merged, Attribution: &AttributionInputs{}}
	exec := func(t *testing.T, ctx context.Context, pool *store.Pool, sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	text := func(statement string) func(*testing.T, context.Context, *store.Pool) string {
		return func(t *testing.T, ctx context.Context, pool *store.Pool) string {
			t.Helper()
			var rows string
			if err := pool.QueryRow(ctx, statement).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			return rows
		}
	}
	route := func(windowRepos []string, envelope contracts.Envelope) func(*testing.T, *store.Pool) func(context.Context) error {
		return func(t *testing.T, pool *store.Pool) func(context.Context) error {
			in := newIntake(tuningFor(t), nil, pool, nil, nil, events.NewBroker(), nil, NewAttributor())
			in.windowRepos = windowRepos
			return func(ctx context.Context) error {
				_, failures := in.route(ctx, nil, &envelope)
				return joined(failures)
			}
		}
	}
	revoked := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: "github_app_authorization", Delivery: "late", EventID: "late", TraceID: "late",
		Body: map[string]any{"action": "revoked", "sender": map[string]any{"id": float64(1), "login": "octocat", "type": "User"}}}, "@legion")
	if len(revoked) != 1 {
		t.Fatalf("a revocation is %d envelopes, want 1", len(revoked))
	}
	granted := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: "installation", Delivery: "late", EventID: "late", TraceID: "late",
		Body: map[string]any{"action": "created", "installation": map[string]any{"id": float64(2), "account": map[string]any{"login": "acme"}},
			"repositories": []any{map[string]any{"id": float64(3130), "name": "widgets", "full_name": "acme/widgets"}}}}, "@legion")
	if len(granted) != 1 {
		t.Fatalf("a grant is %d envelopes, want 1", len(granted))
	}
	mergedRows := text(`select coalesce(string_agg(number::text, ','), 'none') from delivery_pull_requests`)
	keptEvents := text(`select coalesce(string_agg(format('%s tried %s times', delivery_guid, attempts), ', '), 'none') from delivery_owed_envelopes`)
	oweOne := func(t *testing.T, ctx context.Context, pool *store.Pool) {
		oweEnvelope(t, ctx, pool, "owed", "a subject", `{"kind":"push"}`, "refused")
	}
	for _, row := range []struct {
		name   string
		seed   func(t *testing.T, ctx context.Context, pool *store.Pool)
		write  func(t *testing.T, pool *store.Pool) func(ctx context.Context) error
		stored func(t *testing.T, ctx context.Context, pool *store.Pool) string
	}{
		{"a run", nil, func(_ *testing.T, pool *store.Pool) func(context.Context) error {
			return func(ctx context.Context) error { return UpsertRun(ctx, pool, attemptRun(1, true)) }
		}, text(`select count(*)::text from delivery_runs`)},
		{"a run's jobs", func(t *testing.T, ctx context.Context, pool *store.Pool) {
			if err := UpsertRun(ctx, pool, attemptRun(1, true)); err != nil {
				t.Fatal(err)
			}
		}, func(_ *testing.T, pool *store.Pool) func(context.Context) error {
			return func(ctx context.Context) error {
				return UpsertRunJobs(ctx, pool, deliveryRepo, attemptRunID, new(1), attemptJobs(1), listedAfterEndNaming(new(1)))
			}
		}, text(`select count(*)::text from delivery_run_jobs`)},
		{"a merged pull request", nil, func(_ *testing.T, pool *store.Pool) func(context.Context) error {
			return func(ctx context.Context) error { return UpsertPullRequest(ctx, pool, mergedPull) }
		}, mergedRows},
		{"a completed merged pull request", nil, func(_ *testing.T, pool *store.Pool) func(context.Context) error {
			return func(ctx context.Context) error {
				_, err := NewAttributor().storeCompletedPullRequest(ctx, pool, mergedPull, nil)
				return err
			}
		}, mergedRows},
		{"the delete of a merged pull request", func(t *testing.T, ctx context.Context, pool *store.Pool) {
			if err := UpsertPullRequest(ctx, pool, mergedPull); err != nil {
				t.Fatal(err)
			}
		}, func(_ *testing.T, pool *store.Pool) func(context.Context) error {
			return func(ctx context.Context) error {
				_, err := DeletePullRequest(ctx, pool, DeliverySettings{}, deliveryRepo, 42, time.Now().Add(time.Hour))
				return err
			}
		}, mergedRows},
		{"the end of a person's GitHub connection", func(t *testing.T, _ context.Context, pool *store.Pool) {
			githubtest.SeedConnection(t, pool, github.ReaderKey{Issuer: "https://issuer.example", Subject: "octocat", GitHubUserID: 1,
				ConnectionGeneration: 2, TokenGeneration: 1}, "octocat")
		}, route(nil, revoked[0]), func(t *testing.T, _ context.Context, pool *store.Pool) string {
			t.Helper()
			return githubtest.StoredConnection(t, pool, "https://issuer.example", "octocat")
		}},
		{"a grant's claim of its delivery, with its marks of the architecture sources", nil, func(t *testing.T, pool *store.Pool) func(context.Context) error {
			in := newIntake(tuningFor(t), nil, pool, nil, nil, events.NewBroker(), nil, NewAttributor())
			in.pushes = &recordingPushes{}
			return func(ctx context.Context) error {
				_, failures := in.route(ctx, nil, &granted[0])
				return joined(failures)
			}
		}, text(`select count(*)::text from applied_deliveries where effect = 'github_authority'`)},
		{"a settlement over an unread one", func(t *testing.T, ctx context.Context, pool *store.Pool) {
			exec(t, ctx, pool, `insert into pull_request_window_checks (repo, number, head_sha, settlement, failed_checks, unread)
				values ('acme/widgets', 7, 'h1', $1, '{build}', true)`, windowOlderBuildsView)
		}, route([]string{deliveryRepo}, contracts.Envelope{SourceEventID: "late", Topic: "notifications.github.acme.widgets.pr.7.checks",
			Payload: settlementPayload(deliveryRepo, 7, "h1")}), text(`select case when unread then 'unread' else 'read' end from pull_request_window_checks`)},
		{"a parked event of the merge window", nil, func(_ *testing.T, pool *store.Pool) func(context.Context) error {
			return func(ctx context.Context) error {
				_, err := parkWindowEvent(ctx, pool, deliveryRepo, 0, windowRepairMalformed, errWindowMalformed, nil)
				return err
			}
		}, text(`select count(*)::text from merge_window_event_gaps`)},
		{"an issue.deployed event", func(t *testing.T, ctx context.Context, pool *store.Pool) {
			settings := seedDeliverySettings(t, ctx, pool)
			seedDeployedIssues(t, ctx, pool)
			seedMergedPullRequest(t, ctx, pool, deliveryRepo, 42, merged, deployedIssue)
			seedDeployRun(t, ctx, pool, 900, merged.Add(30*time.Minute), merged.Add(time.Hour), DeliveryJobConclusionSuccess)
			attributeLinearHistory(t, ctx, pool, deliveryRepo, settings.Production())
		}, func(_ *testing.T, pool *store.Pool) func(context.Context) error {
			return func(ctx context.Context) error {
				_, err := recordDeployedEvent(ctx, pool, events.NewBroker(), shippedPullRequest{Repo: deliveryRepo, Number: 42, IssueKey: deployedIssue, RunID: 900, CompletedAt: merged})
				return err
			}
		}, text(`select count(*)::text from events where type = 'issue.deployed'`)},
		{"a production deploy", func(t *testing.T, ctx context.Context, pool *store.Pool) {
			seedDeliverySettings(t, ctx, pool)
			seedDeployRun(t, ctx, pool, 900, created, merged, DeliveryJobConclusionSuccess)
		}, func(t *testing.T, pool *store.Pool) func(context.Context) error {
			settings, err := GetSettings(t.Context(), pool)
			if err != nil {
				t.Fatal(err)
			}
			return func(ctx context.Context) error {
				_, err := RecordProductionDeploys(ctx, pool, events.NewBroker(), settings)
				return err
			}
		}, text(`select count(*)::text from deploys`)},
		{"the move of a parent's pull request", func(t *testing.T, ctx context.Context, pool *store.Pool) {
			storeForkKeyedRow(t, ctx, pool, 93, parentURL(93), "open", seedHeadIssue(t, ctx, pool, 61), created)
		}, func(_ *testing.T, pool *store.Pool) func(context.Context) error {
			reconcile := NewReconcile(pool, nil, events.NewBroker(), NewAttributor())
			return func(ctx context.Context) error {
				_, err := reconcile.moveParentRow(ctx, parentRowCandidate{repo: forkRepo, number: 93, urlRepo: parentRepo})
				return err
			}
		}, text(`select string_agg(repo, ',') from pull_request_heads`)},
		{"a kept event", nil, func(_ *testing.T, pool *store.Pool) func(context.Context) error {
			return func(ctx context.Context) error {
				_, err := saveOwedEnvelope(ctx, pool, "late", "a subject", `{"kind":"push"}`, "refused", time.Time{})
				return err
			}
		}, keptEvents},
		{"the next attempt of a kept event", oweOne, func(_ *testing.T, pool *store.Pool) func(context.Context) error {
			reconcile := NewReconcile(pool, nil, events.NewBroker(), NewAttributor())
			return func(ctx context.Context) error {
				return reconcile.oweAgain(ctx, owedAttempt{delivery: owedDelivery{GUID: "owed"}, err: errors.New("refused")})
			}
		}, keptEvents},
		{"the delete of a replayed event", oweOne, func(_ *testing.T, pool *store.Pool) func(context.Context) error {
			reconcile := NewReconcile(pool, nil, events.NewBroker(), NewAttributor())
			return func(ctx context.Context) error {
				_, err := reconcile.replayOwedDeliveries(ctx, nil, []string{"push"}, time.Now().Add(time.Minute), false, nil)
				return err
			}
		}, keptEvents},
		{"the expiry of a kept event", oweOne, func(_ *testing.T, pool *store.Pool) func(context.Context) error {
			reconcile := NewReconcile(pool, nil, events.NewBroker(), NewAttributor())
			return func(ctx context.Context) error {
				return reconcile.expireOwedDeliveries(ctx, time.Now().Add(time.Minute))
			}
		}, keptEvents},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			if row.seed != nil {
				row.seed(t, ctx, pool)
			}
			stored := func() string {
				t.Helper()
				return row.stored(t, ctx, pool)
			}
			hold := func() context.Context {
				t.Helper()
				fence, err := duty.AdvanceGeneration(ctx, pool, PushIntakeHold())
				if err != nil {
					t.Fatal(err)
				}
				handling, end := duty.WithFence(withDeliveryID(ctx, "late"), fence)
				t.Cleanup(end)
				return handling
			}
			write := row.write(t, pool)
			before := stored()
			former, successor := hold(), hold()
			if err := write(former); !errors.Is(err, duty.ErrFenced) {
				t.Errorf("the former holder's write answered %v, want %v", err, duty.ErrFenced)
			}
			if after := stored(); after != before {
				t.Errorf("the former holder's write left %s, want %s", after, before)
			}
			if err := write(successor); err != nil {
				t.Fatalf("control: the successor's write: %v", err)
			}
			if after := stored(); after == before {
				t.Errorf("control: the successor's write left %s, so it wrote nothing", after)
			}
		})
	}
}

func TestAnEventAFenceRefusesIsLeftWithItsDurable(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		effect, stalls string
	}{
		{effectPullRequestHead, "GET /repos/acme/widgets/pulls/42/commits"},
		{effectMergeWindow, "POST /graphql"},
	} {
		t.Run(row.effect, func(t *testing.T) {
			t.Parallel()
			logs := captureIntakeLogs(t)
			pool, ctx := deliveryTestPool(t)
			seedProjectRepository(t, ctx, pool, deliveryProject, "Delivery", deliveryRepo)
			natsClient := intakeTestClient(t)
			entered, release := make(chan struct{}), make(chan struct{})
			releaseRead := sync.OnceFunc(func() { close(release) })
			t.Cleanup(releaseRead)
			var first sync.Once
			fake := newFakeGitHub(t)
			for route, answer := range map[string]any{
				"GET /repos/acme/widgets/pulls/42/commits": []any{},
				"POST /graphql": map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{"timelineItems": map[string]any{
					"nodes": []any{map[string]any{"__typename": "AddedToMergeQueueEvent", "createdAt": "2024-01-01T02:00:00Z"}},
				}}}}},
			} {
				fake.handle(route, func(w http.ResponseWriter, _ *http.Request) {
					if route == row.stalls {
						first.Do(func() { close(entered) })
						<-release
					}
					mustEncode(t, w, answer)
				})
			}
			intake := newIntake(tuningFor(t), natsClient, pool, dayLongHoldRows{deliveryTestLeases(t, pool)}, fake.newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
			intake.holdClock = fakeIntakeClock()
			intake.windowRepos = []string{deliveryRepo}
			startIntake(t, intake)
			awaitBoundDurable(t, natsClient)
			publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 42, map[string]string{
				"kind": "pr", "action": "enqueued", "merged": "false", "repo": deliveryRepo, "number": "42", "title": "feat: a widget",
				"author": "octocat", "state": "open", "head_ref": "topic", "head_repo": deliveryRepo, "head_sha": fmt.Sprintf("%040x", 42), "base_ref": "main",
				"updated_at": "2024-01-01T02:00:00Z",
			})
			testwait.Receive(t, "the event's read of GitHub", entered)
			if _, err := duty.AdvanceGeneration(ctx, pool, PushIntakeHold()); err != nil {
				t.Fatal(err)
			}
			releaseRead()

			const stopped = "dispatch delivery: the intake stopped before the event's handling finished; handing it back"
			const left = "dispatch delivery: the hold no longer covers this delivery, so the message is left with the durable for the next holder's take-over"
			logged := func(message string) (n int) {
				for _, record := range logs() {
					if record["msg"] == message {
						n++
					}
				}
				return n
			}
			var info *natsgo.ConsumerInfo
			waitFor(t, func() bool {
				var err error
				info, err = natsClient.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
				return err == nil && (logged(left) != 0 || logged(stopped) > 1 || info.NumAckPending == 0)
			}, func() string { return "the event's handling never ended: " + consumerState(natsClient) })
			if logged(left) != 1 || logged(stopped) != 1 || info.NumAckPending != 1 || info.NumRedelivered != 0 {
				t.Errorf("the refused event was handed back %d times and left with its durable %d times: %s; want it left once, delivered once and unacknowledged",
					logged(stopped), logged(left), consumerState(natsClient))
			}
			if claims := count(t, ctx, pool, `select count(*) from applied_deliveries where effect = $1`, row.effect); claims != 0 {
				t.Errorf("the refused event claimed its %s effect %d times, want none", row.effect, claims)
			}
			if owed := owedCount(t, ctx, pool); owed != 0 {
				t.Errorf("the refused event was kept as %d owed deliveries, want none", owed)
			}
			for _, record := range logs() {
				if record["level"] != "INFO" && record["error"] != nil {
					t.Errorf("the refusal was logged as the event's failure: %v", record)
				}
			}
		})
	}
}
