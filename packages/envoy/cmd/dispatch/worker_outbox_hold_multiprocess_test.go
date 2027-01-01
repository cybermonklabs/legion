//go:build multiprocess && testhooks

package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	workerOutboxHoldEnv = "DISPATCH_WORKER_OUTBOX_HOLD"
	workerHoldPoll      = 50 * time.Millisecond
	workerHoldWindow    = 2 * time.Second
	workerReleaseWait   = 5 * time.Second
)

func TestAWorkerOutboxWaitsForItsOwnRelease(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 1)
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	listener := startFakeListener(t, resumeSession)
	server, workerSeed, operator, observer := startWorkerOutboxHoldNATS(t)
	session := resumeSession.SessionID
	newSessionRig(t, server.AdminURL).registerHolder(t, contracts.ControllerRoleToken("acme"), session)
	const epoch = 7
	_, err := database.Pool.Exec(testwait.Context(t), `insert into controller_delivery_epochs (session_id, epoch) values ($1, $2)`, session, epoch)
	require.NoError(t, err)

	original := seedWorkerOutboxIntents(t, database, session, "before release", 2)
	options := dispatchOptions{NATSURL: server.URL(), SigningKey: multiprocessSigningKey, SkipProvision: true, Env: listener.processEnv()}
	options.Env[bus.ControllerDeliveryGateEnvVar] = "on"
	options.Env[workerOutboxHoldEnv] = "on"
	options.Env["NATS_NKEY_SEED"] = workerSeed
	options.Env["DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL"] = testwait.PastTheRun.String()
	start := func(tag string) (*dispatchProcess, string, listenerwire.ControllerDeliveryState) {
		p := startTaggedRole(t, database, tag, "worker", options)
		waitReadyz(t, p)
		require.Equal(t, "worker", roleLogFields(t, p, roleBootLog)["roles"])
		id := roleProcessID(t, p)
		state := readWorkerOutboxState(t, operator, session)
		require.EqualValues(t, epoch, state.Epoch, "State must report the stored non-default membership epoch")
		require.True(t, state.Controller, "State must report the seeded controller claim")
		require.False(t, state.Pending)
		t.Logf("outbox hold probe reached Ready and NATS State for worker %s at epoch %d", id, state.Epoch)
		return p, id, state
	}

	first, firstID, state := start("outbox-hold-first")
	requireWorkerOutboxHeld(t, database, first, listener, original, "before release")
	request := bus.WorkerOutboxReleaseRequest{SessionID: session, Expected: state}

	require.Equal(t, state, readWorkerOutboxState(t, observer, session))
	_, err = requestWorkerOutboxRelease(t, observer, firstID, request)
	require.ErrorIs(t, err, bus.ErrPublishDenied)
	require.ErrorIs(t, err, natsgo.ErrPermissionViolation)
	require.ErrorContains(t, err, bus.ControllerProjectionOperatorPrefix+bus.WorkerOutboxReleaseOperationPrefix+firstID)
	requireWorkerOutboxHeld(t, database, first, listener, original, "after the broker refused release")

	moved, err := bus.ControllerDeliveryRequest[bus.WorkerOutboxReleaseReceipt](testwait.Context(t), operator, bus.WorkerOutboxReleaseOperationPrefix+firstID, request)
	require.ErrorContains(t, err, bus.ErrOutboxReleaseMoved.Error(), "the old release subject answered %+v", moved)
	requireWorkerOutboxHeld(t, database, first, listener, original, "after a release on the old subject")

	stale := request
	stale.Expected.Epoch++
	_, err = requestWorkerOutboxRelease(t, operator, firstID, stale)
	require.ErrorContains(t, err, fmt.Sprintf("controller delivery state changed to epoch %d", state.Epoch))
	requireWorkerOutboxHeld(t, database, first, listener, original, "after the worker refused the wrong epoch")

	receipt, err := requestWorkerOutboxRelease(t, operator, firstID, request)
	require.NoError(t, err)
	require.Equal(t, bus.WorkerOutboxReleaseReceipt{WorkerID: firstID, State: state}, receipt)
	again, err := requestWorkerOutboxRelease(t, operator, firstID, request)
	require.NoError(t, err)
	require.Equal(t, bus.WorkerOutboxReleaseReceipt{WorkerID: firstID, State: state, AlreadyReleased: true}, again)
	requireWorkerOutboxDelivered(t, database, listener, original)
	stopRepairBoot(t, first)

	later := seedWorkerOutboxIntents(t, database, session, "before restart", 1)
	restarted, restartID, restartedState := start("outbox-hold-restart")
	require.NotEqual(t, firstID, restartID)
	require.Equal(t, state, restartedState, "restarting the worker must preserve membership")
	_, err = requestWorkerOutboxRelease(t, operator, firstID, request)
	require.ErrorIs(t, err, natsgo.ErrNoResponders, "the old process address must not release the restarted worker")
	requireWorkerOutboxHeld(t, database, restarted, listener, later, "after restarting with the same settings")
	requireWorkerOutboxDelivered(t, database, listener, original)
	stopRepairBoot(t, restarted)

	options.Env[workerOutboxHoldEnv] = "off"
	unheld, unheldID, unheldState := start("outbox-hold-off")
	require.Equal(t, state, unheldState)
	_, err = requestWorkerOutboxRelease(t, operator, unheldID, request)
	require.ErrorContains(t, err, workerOutboxHoldEnv+" is off")
	requireWorkerOutboxDelivered(t, database, listener, later)
	stopRepairBoot(t, unheld)
	requireWorkerOutboxDelivered(t, database, listener, later)
	requireWorkerOutboxDelivered(t, database, listener, original)
	listener.mu.Lock()
	defer listener.mu.Unlock()
	require.Len(t, listener.answered, len(original)+len(later), "every tagged message must reach the listener under its original key exactly once")
}

func startWorkerOutboxHoldNATS(t *testing.T) (*testnats.Granted, string, *bus.Client, *bus.Client) {
	t.Helper()
	workerSeed, worker := testnats.User(t)
	operatorSeed, operator := testnats.User(t)
	observerSeed, observer := testnats.User(t)
	stateSubject := bus.ControllerDeliveryServicePrefix + bus.ControllerDeliveryStateOperation
	replySubject := bus.ControllerDeliveryReplyPrefix + "*"
	projectionReplies := bus.ControllerProjectionReplyPrefix + "*"
	callerGrant := func(public string, request ...string) testnats.GrantedUser {
		return testnats.GrantedUser{Public: public, Grant: testnats.Grant{
			Publish:   testnats.GrantRules{Allow: append([]string{"$JS.API.INFO", "$JS.API.STREAM.INFO." + bus.Stream}, request...)},
			Subscribe: testnats.GrantRules{Allow: []string{"_INBOX.>", replySubject, projectionReplies}},
		}}
	}
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: worker, Grant: testnats.Grant{
		Publish: testnats.GrantRules{Allow: []string{">"}},
		Subscribe: testnats.GrantRules{Allow: []string{
			"_INBOX.>", "$JS.>", "$KV.>", "notifications.>", "dispatch.>", replySubject,
			"envoy.dispatch.controller-delivery.* dispatch-controller-delivery",
			bus.ControllerProjectionOperatorPrefix + "*",
		}},
	}}, callerGrant(operator, bus.ControllerDeliveryServicePrefix+"*", bus.ControllerProjectionOperatorPrefix+"*"), callerGrant(observer, stateSubject))

	bustest.ProvisionStream(t, []string{server.AdminURL}, testnatsstream.Settings{Environment: testnats.SeedOnly("")})
	_, js := streamCheckBus(t, server.AdminURL)
	require.NoError(t, bustest.ProvisionPrivateProjects(js, 1))
	require.NoError(t, bustest.ProvisionCIEvidence(js, 1))
	durable := bus.ClickHouseDurableConfig()
	_, err := js.AddConsumer(bus.Stream, &durable)
	require.NoError(t, err)

	client := func(seed string) *bus.Client {
		return bustest.Client(t, server.URL(), bus.WithEnvironment(testnats.SeedOnly(seed)))
	}
	return server, workerSeed, client(operatorSeed), client(observerSeed)
}

func readWorkerOutboxState(t *testing.T, client *bus.Client, session string) listenerwire.ControllerDeliveryState {
	t.Helper()
	var state listenerwire.ControllerDeliveryState
	var err error
	answered := testwait.Holds(workerReleaseWait, workerHoldPoll, func() bool {
		ctx, cancel := context.WithTimeout(testwait.Context(t), time.Second)
		defer cancel()
		state, err = client.ControllerDeliveryState(ctx, session)
		if err != nil && !errors.Is(err, natsgo.ErrNoResponders) && !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("read NATS State for %s: %v", session, err)
		}
		return err == nil
	})
	require.True(t, answered, "the worker did not answer the NATS State RPC for %s: %v", session, err)
	return state
}

func requestWorkerOutboxRelease(t *testing.T, client *bus.Client, worker string, request bus.WorkerOutboxReleaseRequest) (bus.WorkerOutboxReleaseReceipt, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(testwait.Context(t), workerReleaseWait)
	defer cancel()
	return bus.ControllerProjectionRequest[bus.WorkerOutboxReleaseReceipt](ctx, client, bus.WorkerOutboxReleaseOperationPrefix+worker, request)
}

type workerOutboxIntent struct {
	ID, PostID, DedupeID, State string
	FirstTried                  bool
	AttemptCount                int64
}

func seedWorkerOutboxIntents(t *testing.T, database *store.Store, session, label string, count int) []workerOutboxIntent {
	t.Helper()
	rows, err := database.Pool.Query(testwait.Context(t), `
		with messages_to_send as (
			insert into messages (issue_key, author, body, target)
			select 'ACME-1', '{"kind":"user","id":"alice"}', $2::text || ' ' || n, 'session:' || $1
			from generate_series(1, $3::integer) as n
			returning id, author
		), attempts as (
			insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, requested_by)
			select id, 1, 'steer', $1, 'pending', now(), author from messages_to_send
			returning message_id
		), intents as (
			insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, claimed_at)
			select 'message', message_id, 'session:' || $1, 1, $1, 'direct', 'steer', message_id::text || ':steer', now()
			from attempts
			returning id, post_id, dedupe_id, state, first_tried_at, attempt_count
		)
		select id::text, post_id::text, dedupe_id, state, first_tried_at is not null, attempt_count
		from intents order by post_id
	`, session, label, count)
	require.NoError(t, err)
	intents, err := pgx.CollectRows(rows, pgx.RowToStructByPos[workerOutboxIntent])
	require.NoError(t, err)
	require.Len(t, intents, count)
	for _, intent := range intents {
		require.Equal(t, "pending", intent.State)
		require.False(t, intent.FirstTried)
		require.Zero(t, intent.AttemptCount)
	}
	return intents
}

func readWorkerOutboxIntents(t *testing.T, database *store.Store, original []workerOutboxIntent) []workerOutboxIntent {
	t.Helper()
	posts := make([]string, 0, len(original))
	for _, intent := range original {
		posts = append(posts, intent.PostID)
	}
	rows, err := database.Pool.Query(testwait.Context(t), `
		select id::text, post_id::text, dedupe_id, state, first_tried_at is not null, attempt_count
		from delivery_intents where post_kind = 'message' and post_id::text = any($1)
		order by post_id, attempt
	`, posts)
	require.NoError(t, err)
	intents, err := pgx.CollectRows(rows, pgx.RowToStructByPos[workerOutboxIntent])
	require.NoError(t, err)
	return intents
}

func requireWorkerOutboxHeld(t *testing.T, database *store.Store, p *dispatchProcess, listener *fakeListener, original []workerOutboxIntent, phase string) {
	t.Helper()
	deadline := time.Now().Add(workerHoldWindow)
	for {
		if hasExited(p) {
			t.Fatalf("worker exited %s\n%s", phase, p.Output.String())
		}
		var liveHolder string
		err := database.Pool.QueryRow(testwait.Context(t), `
			select coalesce((select holder::text from duty_holds where name = 'dispatch-outbox' and expires_at > clock_timestamp()), '')
		`).Scan(&liveHolder)
		require.NoError(t, err)
		require.Empty(t, liveHolder, "worker outbox started %s: a live dispatch-outbox lease exists", phase)
		require.Equal(t, original, readWorkerOutboxIntents(t, database, original), "worker outbox started %s: tagged delivery custody changed", phase)
		for _, intent := range original {
			require.Empty(t, listener.sendsUnder(intent.DedupeID), "worker outbox started %s: the listener saw %s", phase, intent.DedupeID)
		}
		if !time.Now().Before(deadline) {
			return
		}
		time.Sleep(workerHoldPoll)
	}
}

func requireWorkerOutboxDelivered(t *testing.T, database *store.Store, listener *fakeListener, original []workerOutboxIntent) {
	t.Helper()
	var rows []workerOutboxIntent
	testwait.WithinPolling(t, 10*time.Second, workerHoldPoll, "the original delivery intents to settle after the hold opens", func() bool {
		rows = readWorkerOutboxIntents(t, database, original)
		require.Len(t, rows, len(original))
		for i, row := range rows {
			require.Equal(t, original[i].ID, row.ID)
			require.Equal(t, original[i].DedupeID, row.DedupeID)
			if row.State != "sent" {
				require.Equal(t, "pending", row.State, "delivery %s ended without a send", row.DedupeID)
				return false
			}
		}
		return true
	})
	for _, row := range rows {
		require.True(t, row.FirstTried, "the outbox must record the first send for %s", row.DedupeID)
		delivery := messageDelivery(row.PostID, row.DedupeID)
		require.Equal(t, []string{"1:sent"}, delivery.attempts(t, database))
		require.Equal(t, 1, delivery.receipts(t, database))
		sends := listener.sendsUnder(row.DedupeID)
		require.Len(t, sends, 1, "wire sends under %s", row.DedupeID)
		require.Equal(t, resumeSession.SessionID, sends[0].Recipient)
		require.False(t, sends[0].Duplicate)
	}
}
