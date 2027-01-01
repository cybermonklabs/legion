package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	dispatchroles "github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/roles"
	rolestore "github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

// g1RaceOrder picks the landing order TestG1LandingOrderClosesTheRosterReadToPublishRace runs:
//
//   - draft: the worker starts with the controller delivery gate on and no outbox hold, and its
//     outbox runs while a 70.0.0 claim writer is live. Expected to fail.
//   - held: the worker starts held (DISPATCH_WORKER_OUTBOX_HOLD=on); then fence (the old writer
//     writes its claim if it has not yet, and stops), install-projection, verify-projection,
//     release-outbox; only then does the outbox run. Expected to pass.
//   - early-release: held, but released before the fence, with the writer still live. Expected to
//     fail: the fence-before-release edge is what closes the race.
var g1RaceOrder = flag.String("g1race.order", "held", "landing order of TestG1LandingOrderClosesTheRosterReadToPublishRace: draft, held or early-release")

// g1OldClaimWriter writes a controller claim into the role bucket the way a 70.0.0 listener does
// (legion-envoy-v70.0.0 packages/envoy/internal/store/role_claim.go:133-158): a revision update of
// the key, with no BeginClaimChange, so the worker's controller delivery projection does not hear
// of it. It is live until fence.
type g1OldClaimWriter struct {
	ctx    context.Context
	claims bus.KeyValue
	role   string
	holder string

	mu       sync.Mutex
	live     bool
	written  bool
	inWindow bool
	err      error
}

func (w *g1OldClaimWriter) writeLocked(inWindow bool) {
	entry, err := w.claims.Get(w.role)
	if err != nil {
		w.err = fmt.Errorf("read %s's claim revision: %w", w.role, err)
		return
	}
	value := []byte(`{"holder_session_id":"` + w.holder + `"}`)
	if _, err := w.claims.UpdateWithin(w.ctx, w.role, value, entry.Revision()); err != nil {
		w.err = fmt.Errorf("write %s's claim for %s: %w", w.role, w.holder, err)
		return
	}
	w.written, w.inWindow = true, inWindow
}

// claimNow writes the claim if the writer is live and has not written it yet. The outbox's
// publisher calls it between the roster read and the reservation.
func (w *g1OldClaimWriter) claimNow() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.live && !w.written {
		w.writeLocked(true)
	}
}

// fence writes the claim if it is not written yet (the same claim in every order) and stops the
// writer.
func (w *g1OldClaimWriter) fence() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.written {
		w.writeLocked(false)
	}
	w.live = false
}

func (w *g1OldClaimWriter) state() (written, inWindow bool, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.written, w.inWindow, w.err
}

// g1RaceWindowPublisher is the outbox's real publisher, with the old writer's claim placed inside
// the window the race needs: batch.go reads the controller roster (readControllerRecipients,
// batch.go:610) and publishAutomaticCopy then calls one of these two methods, which reserve the
// copy against the controller delivery projection and store it. Only a copy bound for target
// moves the writer.
type g1RaceWindowPublisher struct {
	*bus.Client
	target   string
	inWindow func()

	mu       sync.Mutex
	attempts map[string]int
}

func (p *g1RaceWindowPublisher) before(session string) {
	p.mu.Lock()
	p.attempts[session]++
	p.mu.Unlock()
	if session == p.target {
		p.inWindow()
	}
}

func (p *g1RaceWindowPublisher) attemptsFor(session string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.attempts[session]
}

func (p *g1RaceWindowPublisher) PublishAutomaticEnvelope(ctx context.Context, session, subject string, item contracts.Envelope, messageID string, keep bus.Keep) (bus.StoredAck, error) {
	p.before(session)
	return p.Client.PublishAutomaticEnvelope(ctx, session, subject, item, messageID, keep)
}

func (p *g1RaceWindowPublisher) PublishAutomaticEnvelopeUntil(ctx context.Context, session, subject string, item contracts.Envelope, messageID string, keep bus.Keep, deadline func() time.Time) (bus.StoredAck, error) {
	p.before(session)
	return p.Client.PublishAutomaticEnvelopeUntil(ctx, session, subject, item, messageID, keep, deadline)
}

type g1StoredCopy struct {
	seq         uint64
	subject     string
	session     string
	class       string
	sourceEvent string
}

// g1StoredCopies reads every message the stream holds, lists each one's sequence and subject, and
// decodes the ones on a per-session subject.
func g1StoredCopies(t *testing.T, ctx context.Context, stream jetstream.Stream) ([]g1StoredCopy, []string) {
	t.Helper()
	info, err := stream.Info(ctx)
	require.NoError(t, err)
	var copies []g1StoredCopy
	var listed []string
	for seq := info.State.FirstSeq; info.State.Msgs > 0 && seq <= info.State.LastSeq; seq++ {
		msg, err := stream.GetMsg(ctx, seq)
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			continue
		}
		require.NoError(t, err, "read stored message %d", seq)
		listed = append(listed, fmt.Sprintf("%d:%s", seq, msg.Subject))
		session, ok := subjectnames.AgentSession(msg.Subject)
		if !ok {
			continue
		}
		var item contracts.Envelope
		require.NoError(t, json.Unmarshal(msg.Data, &item), "decode stored message %d on %s", seq, msg.Subject)
		copies = append(copies, g1StoredCopy{seq: seq, subject: msg.Subject, session: session, class: item.DispatchDeliveryClass(), sourceEvent: item.SourceEventID})
	}
	return copies, listed
}

func g1ClaimHolder(t *testing.T, claims bus.KeyValue, role string) string {
	t.Helper()
	entry, err := claims.Get(role)
	require.NoError(t, err)
	claim, err := rolestore.DecodeRoleClaim(entry.Value())
	require.NoError(t, err)
	return claim.HolderSessionID
}

// TestG1LandingOrderClosesTheRosterReadToPublishRace runs Task A's worker and its real outbox
// against a 70.0.0 claim writer, in the landing order -g1race.order names. One event gives a
// routine per-session copy to target (the issue's route) and to bystander (the issue's claimant)
// through batch.go's ordinaryOutboxDelivery branch. The old writer claims a controller role for
// target between that branch's roster read and the copy's reservation, while it is live. The test
// fails if a routine copy of the event is stored on target's subject while target holds the role,
// and fails first if bystander got no routine copy (the outbox did not run, so no result).
func TestG1LandingOrderClosesTheRosterReadToPublishRace(t *testing.T) {
	t.Parallel()
	order := *g1RaceOrder
	require.Contains(t, []string{"draft", "held", "early-release"}, order, "-g1race.order")
	held := order != "draft"
	const (
		target        = "ses_g1_race_target"
		bystander     = "ses_g1_race_bystander"
		oldController = "ses_g1_race_old_controller"
		worker        = "g1-race-worker"
		issueKey      = "TT-1"
	)
	role := contracts.ControllerRoleToken("acme")
	t.Logf("g1race: order %s (outbox hold %t); role %s held by %s; the old writer claims it for %s", order, held, role, oldController, target)

	ctx := testnats.Context(t)
	database := storetest.Open(t)
	_, url := testnats.Start(t)
	server := connectDispatchPublisher(t, url, url)
	options, err := serverClient("g1-race-operator", bootEnvironment(nil).lookup, natscred.Credential{})
	require.NoError(t, err)
	client, err := bus.Connect([]string{url}, options...)
	require.NoError(t, err)
	t.Cleanup(client.Close)
	conn := envoybustest.ConnectFixture(t, url)
	t.Cleanup(conn.Close)
	streams, err := jetstream.New(conn)
	require.NoError(t, err)
	stream, err := streams.Stream(ctx, bus.Stream)
	require.NoError(t, err)
	streamInfo, err := stream.Info(ctx)
	require.NoError(t, err)
	streamInfo.Config.AllowAtomicPublish = true
	_, err = streams.UpdateStream(ctx, streamInfo.Config)
	require.NoError(t, err)
	js, err := conn.JetStream()
	require.NoError(t, err)
	claims, err := bus.EnsureKeyValue(ctx, conn, js, &nats.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	_, err = claims.Put(role, []byte(`{"holder_session_id":"`+oldController+`"}`))
	require.NoError(t, err)

	seedIssues(t, database,
		`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, route, created_by, rank, claimed_by, claimed_at)
		 values ('`+issueKey+`', 'TT', 1, 'Routed to the target, claimed by the bystander', 'session:`+target+`',
		 '{"kind":"user","id":"alice"}', 'U', '{"kind":"session","id":"`+bystander+`"}', now())`,
	)

	// The worker's first start: the gate on, the projection installed from the census (target
	// ordinary), and the outbox held in the held orders alone.
	serving := make(chan struct{})
	close(serving)
	startup := &startupState{
		env: bootEnvironment(nil), ctx: ctx, natsClient: server, database: database, serving: serving,
		boot: bootConfig{Roles: dispatchroles.All, ControllerDeliveryGate: true, WorkerOutboxHold: held},
	}
	stop, err := startup.startControllerDeliveryService(worker, []string{url})
	require.NoError(t, err)
	t.Cleanup(stop)
	require.NoError(t, server.Connection().FlushWithContext(ctx))
	rig := projectionRig{ctx: ctx, database: database, url: url, server: server, client: client, claims: claims}
	require.True(t, rig.state(t, oldController).Controller, "the projection installed at the first start names the census's holder")
	require.False(t, rig.state(t, target).Controller, "the projection installed at the first start calls the target ordinary")
	if held {
		requireOutboxHeld(t, startup)
	} else {
		require.Nil(t, startup.outboxRelease, "the draft order starts the worker with no outbox hold")
	}

	writer := &g1OldClaimWriter{ctx: ctx, claims: claims, role: role, holder: target, live: true}
	publisher := &g1RaceWindowPublisher{Client: server, target: target, inWindow: writer.claimNow, attempts: map[string]int{}}

	broker := events.NewBroker()
	written := []model.Event{{
		IssueKey: new(issueKey), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: "8f14e45f-ceea-467a-9c1e-0000000091a7", IssueKey: new(issueKey), Body: "a routine copy for the route and the claimant"}},
	}}
	appendEvents(t, database, broker, written)
	eventID := written[0].ID
	require.NotZero(t, eventID)
	source := fmt.Sprint(eventID)

	// The real outbox, with the deps startOutbox gives it (startup_outbox.go:60-86), its
	// publisher wrapped, and its run gated on the release channel as startup_outbox.go:93-110 does.
	outboxPool, err := database.Pool.Outbox()
	require.NoError(t, err)
	holders := roles.NewBuckets(server, roles.Windows{})
	deps := outbox.Deps{
		Store: &store.Store{Pool: outboxPool}, UnsentReads: database.Pool, Instance: database.Pool.Identity(),
		Publisher: publisher, Broker: broker, Listen: database.Pool.Listener, IntentStore: database,
		RoleClaims: holders, Sessions: holders, ControllerDeliveryGate: true,
	}
	deps.WatchControllerClaims = func(ctx context.Context, wake func(project string)) error {
		return roles.WatchControllerClaims(ctx, server, wake)
	}
	box := outbox.New(deps)
	runCtx, cancelRun := context.WithCancel(ctx)
	stopped := make(chan struct{})
	release := startup.outboxRelease
	go func() {
		defer close(stopped)
		select {
		case <-runCtx.Done():
			return
		case <-serving:
		}
		if release != nil {
			select {
			case <-runCtx.Done():
				return
			case <-release:
			}
			if runCtx.Err() != nil {
				return
			}
		}
		box.Run(runCtx)
	}()
	t.Cleanup(func() {
		cancelRun()
		testwait.Receive[struct{}](t, "the outbox stopped", stopped)
	})

	verify := func() bus.ControllerProjectionVerification {
		t.Helper()
		answer := rig.operate(t, bus.ControllerProjectionVerifyOperationPrefix+worker, struct{}{})
		require.Empty(t, answer.Error)
		var verification bus.ControllerProjectionVerification
		require.NoError(t, json.Unmarshal(answer.Value, &verification))
		require.Equal(t, worker, verification.WorkerID)
		require.NotNil(t, verification.Witness, "a census with a holder names a release witness")
		return verification
	}
	releaseWith := func(witness bus.WorkerOutboxReleaseRequest) {
		t.Helper()
		answer := rig.operate(t, bus.WorkerOutboxReleaseOperationPrefix+worker, witness)
		require.Empty(t, answer.Error)
		var receipt bus.WorkerOutboxReleaseReceipt
		require.NoError(t, json.Unmarshal(answer.Value, &receipt))
		require.Equal(t, worker, receipt.WorkerID)
		require.Equal(t, witness.Expected, receipt.State)
		requireOutboxReleased(t, startup)
		t.Logf("g1race: order %s: outbox released with witness %s %+v", order, witness.SessionID, witness.Expected)
	}
	unpublished := func() bool {
		t.Helper()
		var published bool
		require.NoError(t, database.Pool.QueryRow(ctx, `select published_at is not null from events where id = $1`, eventID).Scan(&published))
		return !published
	}

	switch order {
	case "held":
		requireOutboxHeld(t, startup)
		require.True(t, unpublished(), "the held outbox published the event before its release")
		writer.fence()
		_, _, err := writer.state()
		require.NoError(t, err)
		install := rig.operate(t, installProjection(worker), struct{}{})
		require.Empty(t, install.Error)
		var receipt bus.ControllerProjectionInstallReceipt
		require.NoError(t, json.Unmarshal(install.Value, &receipt))
		require.Contains(t, receipt.ChangedSessions, target, "install-projection after the fence names the target among the changed sessions")
		verification := verify()
		require.Equal(t, verification.CensusDigest, verification.MembershipDigest, "verify-projection: census and membership digests")
		require.Zero(t, verification.PendingClaimChanges, "verify-projection: pending claim changes")
		require.Equal(t, target, verification.Witness.SessionID)
		require.True(t, verification.Witness.Expected.Controller)
		t.Logf("g1race: order held: fenced; installed (changed %v, digest %s); verified (census %s = membership %s, pending %d)",
			receipt.ChangedSessions, receipt.MembershipDigest, verification.CensusDigest, verification.MembershipDigest, verification.PendingClaimChanges)
		releaseWith(*verification.Witness)
	case "early-release":
		requireOutboxHeld(t, startup)
		require.True(t, unpublished(), "the held outbox published the event before its release")
		verification := verify()
		releaseWith(*verification.Witness)
	}

	testwait.Until(t, "the outbox to publish the event", func() (string, bool) {
		var published bool
		var row string
		require.NoError(t, database.Pool.QueryRow(ctx, `select published_at is not null, to_jsonb(e)::text from events e where id = $1`, eventID).Scan(&published, &row))
		return row, published
	})
	writer.fence()
	claimed, inWindow, writeErr := writer.state()
	require.NoError(t, writeErr)
	require.True(t, claimed)
	t.Logf("g1race: order %s: the old writer's claim landed inside the roster-read-to-reserve window: %t; automatic publishes tried for %s: %d, for %s: %d",
		order, inWindow, target, publisher.attemptsFor(target), bystander, publisher.attemptsFor(bystander))

	copies, listed := g1StoredCopies(t, ctx, stream)
	t.Logf("g1race: order %s: the stream holds %v", order, listed)
	require.Equal(t, target, g1ClaimHolder(t, claims, role), "the target holds %s at the check", role)
	var bystanderCopies []g1StoredCopy
	var reached []g1StoredCopy
	for _, stored := range copies {
		if stored.sourceEvent != source || stored.class != contracts.ControllerDeliveryRoutine {
			continue
		}
		switch stored.session {
		case bystander:
			bystanderCopies = append(bystanderCopies, stored)
		case target:
			reached = append(reached, stored)
		}
	}
	require.Len(t, bystanderCopies, 1, "control: the bystander %s must get one routine copy of event %d, or the outbox did not run and publish routine copies and the check below proves nothing (stream %v)", bystander, eventID, listed)
	for _, stored := range reached {
		t.Errorf("order %s: a routine copy of event %d reached controller %s on %s (stream sequence %d) while %s holds %s: the old writer's claim landed between the roster read (batch.go:610) and the reservation, and the projection still called %s ordinary",
			order, eventID, target, stored.subject, stored.seq, target, role, target)
	}
	if len(reached) == 0 {
		t.Logf("g1race: order %s: no routine copy of event %d on %s's subject; the bystander's copy is at stream sequence %d", order, eventID, target, bystanderCopies[0].seq)
	}
}
