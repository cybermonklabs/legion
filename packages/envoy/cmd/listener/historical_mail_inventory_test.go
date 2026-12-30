package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestHistoricalControllerMailInventory(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	const machine = "history-fixture"
	seed, public := testnats.User(t)
	deniedSeed, deniedPublic := testnats.User(t)
	dispatchSeed, dispatchPublic := testnats.User(t)
	asUser := func(key string, grant natsgrant.Permissions, deny ...string) testnats.GrantedUser {
		return testnats.GrantedUser{Public: key, Grant: testnats.Grant{
			Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: append(grant.PublishDeny, deny...)},
			Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
		}}
	}
	server := testnats.StartGranted(t,
		asUser(public, natsgrant.Listener(machine)),
		asUser(deniedPublic, natsgrant.Listener(machine), "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS"),
		asUser(dispatchPublic, natsgrant.Dispatch(machine)),
	)
	bustest.ProvisionURL(t, server.AdminURL, 1)
	admin := testnats.Connect(t, server.AdminURL)
	js, err := jetstream.New(admin)
	require.NoError(t, err)
	_, err = js.CreateStream(ctx, jetstream.StreamConfig{
		Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Storage: jetstream.FileStorage,
		Retention: jetstream.LimitsPolicy, AllowAtomicPublish: true,
		Metadata: map[string]string{bus.StreamIDMetadataKey: "historical-mail-inventory-fixture"},
	})
	require.NoError(t, err)
	client := bustest.Client(t, server.AdminURL, answeredClient(t, bus.WithEnvironment(testnats.SeedOnly("")))...)
	registry := openEpochListenerStore(t, client)
	const prior, current, registeredOnly = "ses_history_prior", "ses_history_current", "ses_history_registered_only"
	role := contracts.ControllerRoleToken("acme")
	claim, err := json.Marshal(store.RoleClaim{HolderSessionID: current, PreviousSessionID: prior})
	require.NoError(t, err)
	_, err = registryRoleKV(t, registry).Put(role, claim)
	require.NoError(t, err)
	sessionKV, err := client.JS().KeyValue(bus.SessionBucket)
	require.NoError(t, err)
	for _, name := range []string{prior, current, registeredOnly} {
		entry, err := json.Marshal(session.SessionEntry{SessionID: name, MachineID: machine, UpdatedAt: time.Now().UnixMilli(),
			Delivery: session.DeliveryConsumer, Projects: []string{"ACME"}})
		require.NoError(t, err)
		_, err = sessionKV.Put(name, entry)
		require.NoError(t, err)
	}
	require.NoError(t, client.WriteHandoverRecord(ctx, bus.HandoverSubject(role, prior, current),
		bus.TakeoverRecord{ClaimedAt: time.Now().UnixMilli()}))

	floors := func() map[string]nats.SequenceInfo {
		result := make(map[string]nats.SequenceInfo)
		for _, session := range []string{prior, current, registeredOnly} {
			name, ok := bus.SessionConsumerName(session)
			require.True(t, ok)
			info, err := client.JS().ConsumerInfo(bus.Stream, name, nats.Context(ctx))
			require.NoError(t, err)
			result[name] = info.AckFloor
		}
		return result
	}
	for _, session := range []string{prior, current, registeredOnly} {
		name, ok := bus.SessionConsumerName(session)
		require.True(t, ok)
		_, err := client.JS().AddConsumer(bus.Stream, &nats.ConsumerConfig{
			Durable: name, AckPolicy: nats.AckExplicitPolicy, FilterSubject: contracts.LegacyAgentSubject(session),
		}, nats.Context(ctx))
		require.NoError(t, err)
	}
	before := floors()
	binary := cmdtest.Build(t, "envoy-listener")
	run := func(t *testing.T, credential string, wantCode int, settings ...string) inventoryFixtureReport {
		t.Helper()
		cmd := exec.CommandContext(testwait.Context(t), binary, "inventory-historical-controller-mail")
		cmd.Env = []string{"NATS_URLS=" + server.URL(), "NATS_NKEY_SEED=" + credential, "ENVOY_MACHINE_ID=" + machine}
		cmd.Env = append(cmd.Env, settings...)
		output, err := cmd.Output()
		if wantCode == 0 {
			require.NoError(t, err, "%s", output)
		} else {
			var exited *exec.ExitError
			require.ErrorAs(t, err, &exited, "%s", output)
			require.Equal(t, wantCode, exited.ExitCode(), "%s\n%s", output, exited.Stderr)
		}
		var report inventoryFixtureReport
		require.NoError(t, json.Unmarshal(output, &report), "%s", output)
		return report
	}

	t.Run("empty enumeration", func(t *testing.T) {
		report := run(t, seed, 1)
		require.Equal(t, "UNKNOWN", report.Status)
		require.Contains(t, report.Reason, "enumeration was empty")
		require.Nil(t, report.Ambiguous)
	})
	plant := func(session, issue string) uint64 {
		payload, key := servingDispatchAside(t, session, issue)
		item := contracts.AgentSendEnvelope(session, key, contracts.Message{
			Source: "dispatch", Text: "Please take this manuscript.", Payload: payload,
		})
		ack, err := storeServingDispatchSend(t, client, item)
		require.NoError(t, err)
		require.False(t, ack.Duplicate)
		return ack.Sequence
	}
	first := plant(prior, "ACME-41")
	second := plant(current, "ACME-42")
	third := plant(registeredOnly, "ACME-44")
	deliberate := plant(current, "")
	feed := contracts.Envelope{
		Source: "dispatch", SourceEventID: "91", EventID: "dispatch-91", DedupeKey: "dispatch-91", IssuedAt: 1,
		Topic:   contracts.RoleTopicPrefix + role,
		Payload: `{"id":91,"type":"controller.feed","project":"` + contracts.RoleProject(role) + `","actor":{"kind":"system","id":"controller-feed"},"payload":{"project":"` + contracts.RoleProject(role) + `"}}`,
	}
	_, canonical := bus.ControllerFeedOf(feed)
	require.True(t, canonical)
	feedAck, err := client.JS().Publish(contracts.LegacyAgentSubject(current), marshalListenerEnvelope(t, feed), nats.Context(ctx))
	require.NoError(t, err)

	db := migratedDispatchDatabase(t)
	positionReader := bustest.Client(t, server.URL(), answeredClient(t, bus.WithEnvironment(testnats.SeedOnly(seed)), bus.WithConsumerNames(consumernames.ModeFresh))...)
	positionHTTP, positionToken := historicalPositionHTTPFixture(t, positionReader)
	gate := dispatchstore.NewControllerDeliveryGate(db.Pool).WithHistoricalMailPosition(dispatchenvoy.New(positionHTTP.URL, dispatchenvoy.WithAccountTokenFile(positionToken)))
	dispatchClient := bustest.Client(t, server.URL(), answeredClient(t, bus.WithEnvironment(testnats.SeedOnly(dispatchSeed)))...)
	serveKeptControllerDelivery(t, dispatchClient, gate)
	unclaimedRole := contracts.ControllerRoleToken("unclaimed")
	keptSubjects := []string{
		bus.KeptRoleSubject(unclaimedRole),
		bus.KeptRoleForSubject(5*time.Minute, unclaimedRole),
		bus.KeptRoleOrdinarySubject(unclaimedRole),
	}
	for _, subject := range keptSubjects {
		_, err := client.JS().Publish(subject, marshalListenerEnvelope(t, contracts.Envelope{
			Source: "agent", Topic: contracts.RoleTopicPrefix + unclaimedRole, EventID: "ordinary-kept-fixture",
		}), nats.Context(ctx))
		require.NoError(t, err)
	}
	t.Run("stored bodies denied", func(t *testing.T) {
		report := run(t, deniedSeed, 1)
		require.Equal(t, "UNKNOWN", report.Status)
		require.Contains(t, report.Reason, "cannot verify the retained takeover")
		require.Nil(t, report.Ambiguous)
	})
	t.Run("Dispatch grant cannot read session consumer floors", func(t *testing.T) {
		report := run(t, dispatchSeed, 1)
		require.Equal(t, "UNKNOWN", report.Status)
		require.Contains(t, report.Reason, "session consumer list is unreadable")
		require.Nil(t, report.Ambiguous)
	})
	t.Run("includes a registered mailbox without a role or takeover record", func(t *testing.T) {
		report := run(t, seed, 0)
		require.Equal(t, "complete", report.Status)
		require.Equal(t, "controller-mailboxes", report.Scope)
		require.Equal(t, report.Before, report.After)
		require.Len(t, report.Takeovers, 1)
		require.NotNil(t, report.Ambiguous)
		require.EqualValues(t, 3, *report.Ambiguous)
		require.EqualValues(t, 5, report.Examined)
		require.Len(t, report.Mailboxes, 3)
		require.NotEmpty(t, report.StreamID)
		require.EqualValues(t, 1, report.ProvenDeliberate)
		require.NotNil(t, report.CustodyRows)
		require.EqualValues(t, 3, *report.CustodyRows)
		seenKept := make(map[string]uint64)
		for _, lane := range report.KeptLanes {
			seenKept[lane.Subject] = lane.Examined
		}
		require.Equal(t, map[string]uint64{keptSubjects[0]: 1, keptSubjects[1]: 1, keptSubjects[2]: 1}, seenKept)
		require.EqualValues(t, 1, report.CanonicalFeeds)
		seen := make(map[string]historicalMailMailbox)
		for _, mailbox := range report.Mailboxes {
			require.True(t, mailbox.Registered)
			require.Equal(t, mailbox.Before, mailbox.After)
			seen[mailbox.Session] = mailbox
		}
		require.Equal(t, []uint64{first}, seen[prior].Subjects[0].Ambiguous)
		require.Equal(t, []uint64{second}, seen[current].Subjects[0].Ambiguous)
		require.Equal(t, []uint64{third}, seen[registeredOnly].Subjects[0].Ambiguous)
		require.Equal(t, []uint64{deliberate}, seen[current].Subjects[0].Deliberate)
		require.Equal(t, []uint64{feedAck.Sequence}, seen[current].Subjects[0].Feeds)
		rows, err := db.Pool.Query(ctx, `select stream_sequence from historical_dispatch_mail where stream_id = $1 order by stream_sequence`, report.StreamID)
		require.NoError(t, err)
		defer rows.Close()
		var sequences []uint64
		for rows.Next() {
			var seq uint64
			require.NoError(t, rows.Scan(&seq))
			sequences = append(sequences, seq)
		}
		require.NoError(t, rows.Err())
		require.Equal(t, []uint64{first, second, third}, sequences)
	})
	if after := floors(); !reflect.DeepEqual(after, before) {
		t.Fatalf("inventory moved the session consumer floors from %+v to %+v", before, after)
	}
	ackOriginal := func(t *testing.T, name string, sequence uint64) {
		t.Helper()
		durable, _ := bus.SessionConsumerName(name)
		reader, err := client.JS().PullSubscribe(contracts.LegacyAgentSubject(name), durable, nats.Bind(bus.Stream, durable))
		require.NoError(t, err)
		defer reader.Unsubscribe()
		messages, err := reader.Fetch(1, nats.Context(testwait.Context(t)))
		require.NoError(t, err)
		require.Len(t, messages, 1)
		meta, err := messages[0].Metadata()
		require.NoError(t, err)
		require.Equal(t, sequence, meta.Sequence.Stream)
		require.NoError(t, messages[0].AckSync(nats.Context(testwait.Context(t))))
	}
	t.Run("records and resolves an unclaimed kept role separately from its mailbox copies", func(t *testing.T) {
		lane := keptLane{role: unclaimedRole, keepFor: 5 * time.Minute}
		body := marshalListenerEnvelope(t, historicalRoleFixture(unclaimedRole))
		original, err := client.JS().Publish(lane.subject(), body, nats.Context(ctx))
		require.NoError(t, err)
		badCursor, err := client.JS().Publish(lane.cursorSubject(), []byte("unreadable"), nats.Context(ctx))
		require.NoError(t, err)
		unreadable := run(t, seed, 1)
		require.Equal(t, "UNKNOWN", unreadable.Status)
		require.Contains(t, unreadable.Reason, "cannot verify the kept-role cursor")
		require.Nil(t, unreadable.Ambiguous)
		require.NoError(t, client.JS().DeleteMsg(bus.Stream, badCursor.Sequence, nats.Context(ctx)))

		report := run(t, seed, 0)
		kept := func(report inventoryFixtureReport) historicalMailKeptLane {
			t.Helper()
			for _, row := range report.KeptLanes {
				if row.Subject == lane.subject() {
					return row
				}
			}
			t.Fatalf("inventory omitted the kept-role subject %s", lane.subject())
			return historicalMailKeptLane{}
		}
		require.Equal(t, []uint64{original.Sequence}, kept(report).Ambiguous)
		require.EqualValues(t, 4, *report.Ambiguous, "three direct copies and the unclaimed kept-role copy")
		var savedSubject string
		var savedBody []byte
		require.NoError(t, db.Pool.QueryRow(ctx, `
			select subject, data from historical_dispatch_mail where stream_id = $1 and stream_sequence = $2`,
			report.StreamID, original.Sequence).Scan(&savedSubject, &savedBody))
		require.Equal(t, lane.subject(), savedSubject)
		require.Equal(t, body, savedBody)
		effect, err := gate.DeliverHistoricalDispatchMail(ctx, dispatchClient, dispatchstore.HistoricalDispatchMailDelivery{
			StreamID: report.StreamID, Sequence: original.Sequence, Operator: "mail-fixture-operator",
			AuthorizationKind: "owner-disposition", AuthorizationRef: "dispatch://ACME-46/comment/3da2bcda-b421-4c4e-915b-c7818aa57d17",
		})
		require.NoError(t, err)
		report = run(t, seed, 0)
		require.EqualValues(t, 3, *report.Ambiguous, "the role disposition must not clear a mailbox copy")
		require.Equal(t, []historicalMailResolution{{Original: original.Sequence, Replacement: effect.Sequence}}, kept(report).Resolved)
		require.NoError(t, client.JS().DeleteMsg(bus.Stream, original.Sequence, nats.Context(ctx)))
		require.NoError(t, client.JS().DeleteMsg(bus.Stream, effect.Sequence, nats.Context(ctx)))
	})
	t.Run("ordinary acknowledgement leaves custody but no broker debt", func(t *testing.T) {
		ackOriginal(t, prior, first)
		ackOriginal(t, current, second)
		ackOriginal(t, registeredOnly, third)
		afterAck := floors()
		require.NotEqual(t, before, afterAck)
		report := run(t, seed, 0)
		require.EqualValues(t, 0, *report.Ambiguous)
		require.EqualValues(t, 1, report.ProvenDeliberate)
		require.Equal(t, afterAck, floors())
		var rows int
		require.NoError(t, db.Pool.QueryRow(ctx, `select count(*) from historical_dispatch_mail where stream_id = $1 and delivered_sequence is null`, report.StreamID).Scan(&rows))
		require.Equal(t, 3, rows)
	})
	t.Run("owner disposition resolves only the exact retained original", func(t *testing.T) {
		original := plant(current, "ACME-43")
		pending := run(t, seed, 0)
		require.EqualValues(t, 1, *pending.Ambiguous)
		held := floors()
		effect, err := gate.DeliverHistoricalDispatchMail(ctx, dispatchClient, dispatchstore.HistoricalDispatchMailDelivery{
			StreamID: pending.StreamID, Sequence: original, Operator: "mail-fixture-operator",
			AuthorizationKind: "owner-disposition", AuthorizationRef: "dispatch://ACME-43/comment/140a6745-de8f-4311-b148-c8311a61ae0b",
		})
		require.NoError(t, err)
		require.Greater(t, effect.Sequence, original)
		report := run(t, seed, 0)
		require.EqualValues(t, 0, *report.Ambiguous)
		require.EqualValues(t, 1, report.Resolved)
		for _, mailbox := range report.Mailboxes {
			if mailbox.Session == current {
				require.Equal(t, []historicalMailResolution{{Original: original, Replacement: effect.Sequence}}, mailbox.Subjects[0].Resolved)
			}
		}
		require.Equal(t, held, floors())
	})
	t.Run("fresh selection and stopped predecessor use read only positions", func(t *testing.T) {
		stream, err := client.HistoricalMailStreamFromLeader(ctx)
		require.NoError(t, err)
		resume, err := json.Marshal(bus.SessionResumeRecord{Floor: first, StreamID: stream.ID})
		require.NoError(t, err)
		resumeAck, err := client.JS().Publish(bus.SessionResumeSubject(prior), resume, nats.Context(ctx))
		require.NoError(t, err)
		resume, err = json.Marshal(bus.SessionResumeRecord{Floor: third, StreamID: stream.ID})
		require.NoError(t, err)
		registeredResume, err := client.JS().Publish(bus.SessionResumeSubject(registeredOnly), resume, nats.Context(ctx))
		require.NoError(t, err)
		selection, err := consumernames.CreateSessionBucket(ctx, client.Connection(), bus.ConnRequester{Conn: client.Connection()}, 1,
			consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1, StreamID: stream.ID})
		require.NoError(t, err)
		freshName := consumernames.FreshName(consumernames.SessionPrefix)
		fresh := consumernames.Record{Current: freshName, Start: 1}
		_, err = client.JS().AddConsumer(bus.Stream, &nats.ConsumerConfig{
			Durable: freshName, AckPolicy: nats.AckExplicitPolicy, FilterSubject: contracts.LegacyAgentSubject(current),
			Metadata: consumernames.SessionNaming().Metadata(current),
		}, nats.Context(ctx))
		require.NoError(t, err)
		revision, err := selection.Write(ctx, current, fresh, 0)
		require.NoError(t, err)
		invalid := run(t, seed, 1)
		require.Contains(t, invalid.Reason, "marker does not authorize")
		mode := "ENVOY_CONSUMER_NAMES=fresh"
		report := run(t, seed, 0, mode)
		require.EqualValues(t, 1, *report.Ambiguous, "the fresh current, unlike the fixed durable, still owes its copy")
		for _, mailbox := range report.Mailboxes {
			require.Equal(t, mailbox.Before, mailbox.After)
			if mailbox.Session == current {
				require.Equal(t, freshName, mailbox.Before.Name)
				require.Equal(t, revision, mailbox.Before.SelectionRevision)
			} else if mailbox.Session == registeredOnly {
				require.Equal(t, registeredResume.Sequence, mailbox.Before.ResumeSequence)
			} else {
				require.Equal(t, resumeAck.Sequence, mailbox.Before.ResumeSequence)
			}
		}
		probe := listenerwire.HistoricalMailPositionRequest{
			Nonce: "AAAAAAAAAAAAAAAAAAAAAAAAAA", StreamID: stream.ID, StreamEpoch: stream.Epoch,
			Sequence: second, Subject: contracts.LegacyAgentSubject(current), Operator: true,
		}
		status, proof := historicalPositionHTTPProbe(t, positionHTTP, positionToken, current, probe)
		require.Equal(t, http.StatusOK, status)
		require.Equal(t, probe, proof.Request)
		require.Equal(t, freshName, proof.Consumer)
		require.Equal(t, &revision, proof.SelectionRevision)
		require.False(t, proof.ConsumerCreatedAt.IsZero())
		beforeDelete, err := client.JS().ConsumerInfo(bus.Stream, freshName, nats.Context(ctx))
		require.NoError(t, err)
		_, err = client.LastStoredMessage(ctx, bus.SessionResumeSubject(current))
		require.ErrorIs(t, err, nats.ErrMsgNotFound)
		fresh.Op = &consumernames.Op{Kind: consumernames.OpDelete, Old: freshName, Owner: "stopped-fixture", ReservedAt: time.Now().Add(-time.Minute)}
		revision, err = selection.Write(ctx, current, fresh, revision)
		require.NoError(t, err)
		beforeSelection, beforeRevision, err := selection.Read(ctx, current)
		require.NoError(t, err)
		require.Equal(t, revision, beforeRevision)
		t.Run("HTTP treats pending delete as unknown without recovering it", func(t *testing.T) {
			status, proof := historicalPositionHTTPProbe(t, positionHTTP, positionToken, current, probe)
			require.Equal(t, http.StatusServiceUnavailable, status)
			require.Empty(t, proof.Verdict)
			reader, err := client.JS().ConsumerInfo(bus.Stream, freshName, nats.Context(ctx))
			require.NoError(t, err, "the pending delete must not remove the reader")
			require.Equal(t, beforeDelete.AckFloor, reader.AckFloor)
			require.Equal(t, beforeDelete.Delivered, reader.Delivered)
			require.Equal(t, beforeDelete.Created, reader.Created)
			selected, afterRevision, err := selection.Read(ctx, current)
			require.NoError(t, err)
			require.Equal(t, revision, afterRevision)
			require.Equal(t, beforeSelection, selected)
			_, err = client.LastStoredMessage(ctx, bus.SessionResumeSubject(current))
			require.ErrorIs(t, err, nats.ErrMsgNotFound)
		})
		unknown := run(t, seed, 1, mode)
		require.Contains(t, unknown.Reason, "pending operation or restore")
		require.Nil(t, unknown.Ambiguous)
		_, afterRevision, err := selection.Read(ctx, current)
		require.NoError(t, err)
		require.Equal(t, revision, afterRevision)
		_, err = client.JS().ConsumerInfo(bus.Stream, freshName, nats.Context(ctx))
		require.NoError(t, err)
		fresh.Op = nil
		_, err = selection.Write(ctx, current, fresh, revision)
		require.NoError(t, err)
		for _, absent := range []struct {
			session  string
			sequence uint64
		}{{prior, first}, {registeredOnly, third}} {
			probe.Subject, probe.Sequence = contracts.LegacyAgentSubject(absent.session), absent.sequence
			status, proof := historicalPositionHTTPProbe(t, positionHTTP, positionToken, absent.session, probe)
			require.Equal(t, http.StatusServiceUnavailable, status, "a resume record cannot prove the original reader")
			require.Empty(t, proof.Verdict)
		}
	})
	t.Run("a readable copy with a missing mailbox position keeps inventory unknown", func(t *testing.T) {
		const name = "ses_history_without_position"
		entry, err := json.Marshal(session.SessionEntry{SessionID: name, MachineID: machine,
			UpdatedAt: time.Now().UnixMilli(), Delivery: session.DeliveryConsumer, Projects: []string{"ACME"}})
		require.NoError(t, err)
		_, err = sessionKV.Put(name, entry)
		require.NoError(t, err)
		original := plant(name, "ACME-47")
		t.Cleanup(func() {
			require.NoError(t, client.JS().DeleteMsg(bus.Stream, original, nats.Context(ctx)))
		})
		report := run(t, seed, 1, "ENVOY_CONSUMER_NAMES=fresh")
		require.Equal(t, "UNKNOWN", report.Status)
		require.Contains(t, report.Reason, "the original mailbox position could not be verified")
		require.Nil(t, report.Ambiguous)
		var stored bool
		require.NoError(t, db.Pool.QueryRow(ctx, `select exists (select 1 from historical_dispatch_mail where stream_sequence = $1)`, original).Scan(&stored))
		require.False(t, stored)
	})

	t.Run("an absent unread copy still holds the deciding inventory", func(t *testing.T) {
		original := plant(current, "ACME-45")
		mode := "ENVOY_CONSUMER_NAMES=fresh"
		beforeRemoval := run(t, seed, 0, mode)
		require.GreaterOrEqual(t, *beforeRemoval.Ambiguous, uint64(1))
		require.NoError(t, client.JS().DeleteMsg(bus.Stream, original, nats.Context(ctx)))
		report := run(t, seed, 1, mode)
		require.Equal(t, "UNKNOWN", report.Status)
		require.Contains(t, report.Reason, "custody has no matching retained copy")
		require.Nil(t, report.Ambiguous)
	})
}

func TestHistoricalKeptMailQuarantinePrecedesCursorAndReleasesToNextHolder(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig := newGateRig(t)
	client := rig.harness.client
	enableRoleFixtureAtomicPublishing(t, client)
	db := migratedDispatchDatabase(t)
	gate := dispatchstore.NewControllerDeliveryGate(db.Pool)
	serveKeptControllerDelivery(t, client, gate)
	role := contracts.ControllerRoleToken("acme")
	lane := keptLane{role: role, keepFor: 5 * time.Minute}
	item := historicalRoleFixture(role)
	body := marshalListenerEnvelope(t, item)
	original, err := client.JS().Publish(lane.subject(), body, nats.Context(ctx))
	require.NoError(t, err)
	stream, err := client.HistoricalMailStreamFromLeader(ctx)
	require.NoError(t, err)
	walkUnclaimed := func() error {
		t.Helper()
		head, err := readKeptLaneHead(ctx, client, lane)
		require.NoError(t, err)
		_, err = walkKeptRole(ctx, *rig.deps.delivery, lane, "", session.SessionEntry{}, head, time.Now, reportsInline)
		return err
	}
	_, err = db.Pool.Exec(ctx, `alter table public.historical_dispatch_mail add constraint kept_custody_fixture_refusal check (false)`)
	require.NoError(t, err)
	failure := walkUnclaimed()
	cursor, err := client.ReadKeptRoleCursorAt(ctx, role, lane.cursorSubject())
	require.NoError(t, err)
	require.False(t, cursor.Cursor.Finished(original.Sequence))
	require.ErrorContains(t, failure, "kept_custody_fixture_refusal")
	_, err = db.Pool.Exec(ctx, `alter table public.historical_dispatch_mail drop constraint kept_custody_fixture_refusal`)
	require.NoError(t, err)
	require.NoError(t, walkUnclaimed())
	cursor, err = client.ReadKeptRoleCursorAt(ctx, role, lane.cursorSubject())
	require.NoError(t, err)
	require.True(t, cursor.Cursor.Finished(original.Sequence))

	var quarantined bool
	var savedBody []byte
	require.NoError(t, db.Pool.QueryRow(ctx, `
		select quarantined_at is not null, data from historical_dispatch_mail where stream_id = $1 and stream_sequence = $2`,
		stream.ID, original.Sequence).Scan(&quarantined, &savedBody))
	require.True(t, quarantined)
	require.Equal(t, body, savedBody)

	disposition := dispatchstore.HistoricalDispatchMailDelivery{
		StreamID: stream.ID, Sequence: original.Sequence, Operator: "mail-fixture-operator",
		AuthorizationKind: "owner-disposition", AuthorizationRef: "dispatch://ACME-46/comment/878cbbf2-ef01-44b6-9f22-8507e84a964c",
	}
	first, err := gate.DeliverHistoricalDispatchMail(ctx, client, disposition)
	require.NoError(t, err)
	retry, err := gate.DeliverHistoricalDispatchMail(ctx, client, disposition)
	require.NoError(t, err)
	require.False(t, first.AlreadyDelivered)
	require.True(t, retry.AlreadyDelivered)
	require.Equal(t, first.Sequence, retry.Sequence)
	replacement, err := client.StoredCopyAt(ctx, first.Sequence)
	require.NoError(t, err)
	require.Equal(t, bus.KeptRoleSubject(role), replacement.Subject)
	expiredAt := func() time.Time { return replacement.Time.Add(keptCopyWindow(replacement) + time.Second) }
	expired := func(copy bus.StoredMessage) keptCopyStep {
		return judgeKeptRoleCopy(*rig.deps.delivery, role, "", session.SessionEntry{}, copy,
			keptCopyClaim{}, expiredAt, nil).step
	}
	baseline := replacement
	baseline.HeaderBlock = nil
	require.Equal(t, keptCopyExpiryNotice, expired(baseline))
	require.Equal(t, keptCopyEnd, expired(replacement))

	standIn := startCopiesStandIn(t, rig.url, gateClaimant, func(frame relayedFrame) []string {
		if frame.item.EventID == item.EventID {
			var wire map[string]json.RawMessage
			if err := json.Unmarshal(frame.msg.Data, &wire); err != nil || string(wire["dispatch_deliberate"]) != "true" ||
				wire["controller_delivery"] != nil || frame.msg.Header.Get(bus.ControllerDeliveryEpochHeader) != "" {
				t.Errorf("the next role holder received the historical copy without its deliberate wire marker or with an admission epoch")
				return nil
			}
		}
		return answerDone(frame)
	})
	token := rig.personToken(gateClaimant, gatePerson)
	registration := `{"session_id":"` + gateClaimant + `","self_subscribed":true,"capabilities":["aside"],"delivery":{"consumer":true,"epoch":"role-fixture"}}`
	require.Equal(t, 200, rig.postOn(t, token, "/v1/interests/subscribe", registration).Code)
	rig.claimNaming(t, token, gateClaimant, role, "")
	rig.sweepPass()
	seen := rig.watch(t, standIn, gateClaimant, role, item.EventID)
	require.Equal(t, 1, seen[item.EventID])
	rig.sweepPass()
	require.Zero(t, rig.watch(t, standIn, gateClaimant, role)[item.EventID])
	require.Equal(t, 1, rig.handedOverCopies(t, gateClaimant, item.EventID))
}

func enableRoleFixtureAtomicPublishing(t *testing.T, client *bus.Client) {
	t.Helper()
	ctx := testwait.Context(t)
	js, err := jetstream.New(client.Connection())
	require.NoError(t, err)
	notifications, err := js.Stream(ctx, bus.Stream)
	require.NoError(t, err)
	current, err := notifications.Info(ctx)
	require.NoError(t, err)
	current.Config.AllowAtomicPublish = true
	notifications, err = js.UpdateStream(ctx, current.Config)
	require.NoError(t, err)
	current, err = notifications.Info(ctx)
	require.NoError(t, err)
	require.True(t, current.Config.AllowAtomicPublish)
}

func TestAnUnconfirmedHistoricalKeptClaimDoesNotHoldLaterCustody(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig := newCopiesRig(t)
	client := rig.harness.client
	db := migratedDispatchDatabase(t)
	serveKeptControllerDelivery(t, client, dispatchstore.NewControllerDeliveryGate(db.Pool))
	stream, err := client.HistoricalMailStreamFromLeader(ctx)
	require.NoError(t, err)
	role := contracts.ControllerRoleToken("kept-claim")
	lane := keptLane{role: role, keepFor: 5 * time.Minute}
	first := historicalRoleFixture(role)
	firstAck, err := client.JS().Publish(lane.subject(), marshalListenerEnvelope(t, first), nats.Context(ctx))
	require.NoError(t, err)
	claim, err := json.Marshal(bus.KeptRoleCursor{Claiming: firstAck.Sequence})
	require.NoError(t, err)
	_, err = client.JS().Publish(lane.cursorSubject(), claim, nats.Context(ctx))
	require.NoError(t, err)
	second := first
	second.EventID, second.DedupeKey, second.SourceEventID = "dispatch-50", "dispatch-50", "50"
	secondAck, err := client.JS().Publish(lane.subject(), marshalListenerEnvelope(t, second), nats.Context(ctx))
	require.NoError(t, err)

	head, err := readKeptLaneHead(ctx, client, lane)
	require.NoError(t, err)
	require.Equal(t, firstAck.Sequence, head.cursor.Claiming)
	afterClaimWindow := func() time.Time { return head.written.Add(bus.KeptRoleClaimWindow + time.Second) }
	_, err = walkKeptRole(ctx, *rig.deps.delivery, lane, "", session.SessionEntry{}, head, afterClaimWindow, reportsInline)
	require.NoError(t, err, "an unconfirmed historical claim must not stop custody of later kept copies")

	cursor, err := client.ReadKeptRoleCursorAt(ctx, role, lane.cursorSubject())
	require.NoError(t, err)
	require.False(t, cursor.Cursor.Finished(firstAck.Sequence))
	require.True(t, cursor.Cursor.Finished(secondAck.Sequence))
	require.NotNil(t, cursor.Cursor.Progress)
	require.Equal(t, []bus.KeptRoleOwedCopy{{Sequence: firstAck.Sequence, ForwardUnconfirmed: true}}, cursor.Cursor.Progress.Owed)
	for sequence, expected := range map[uint64]bool{firstAck.Sequence: false, secondAck.Sequence: true} {
		var quarantined bool
		require.NoError(t, db.Pool.QueryRow(ctx, `
			select quarantined_at is not null from historical_dispatch_mail
			where stream_id = $1 and stream_sequence = $2`, stream.ID, sequence).Scan(&quarantined))
		require.Equal(t, expected, quarantined)
	}
}

func historicalRoleFixture(role string) contracts.Envelope {
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "historical-kept-role")
	item.EventID, item.DedupeKey, item.SourceEventID = "dispatch-49", "dispatch-49", "49"
	item.Source = "dispatch"
	item.Payload = `{"event":{"type":"message.created","issue_key":"ACME-46","actor":{"kind":"user","id":"fixture-author"}},"delivery":{"attempt":1,"mode":"aside"}}`
	return item
}

type inventoryFixtureReport struct {
	Status           string                     `json:"status"`
	Scope            string                     `json:"scope"`
	Reason           string                     `json:"reason"`
	StreamID         string                     `json:"stream_id"`
	Ambiguous        *uint64                    `json:"ambiguous_copies"`
	CustodyRows      *uint64                    `json:"custody_rows_examined"`
	Examined         uint64                     `json:"messages_examined"`
	ProvenDeliberate uint64                     `json:"proven_deliberate_copies"`
	CanonicalFeeds   uint64                     `json:"canonical_feed_copies"`
	Resolved         uint64                     `json:"resolved_custody_copies"`
	Before           bus.HistoricalMailBoundary `json:"stream_before"`
	After            bus.HistoricalMailBoundary `json:"stream_after"`
	Mailboxes        []historicalMailMailbox    `json:"mailboxes"`
	KeptLanes        []historicalMailKeptLane   `json:"kept_role_lanes"`
	Takeovers        []json.RawMessage          `json:"takeovers"`
}

func historicalPositionHTTPFixture(t *testing.T, listener *bus.Client) (*httptest.Server, string) {
	t.Helper()
	issuer := newClusterIssuer(t)
	token := issuer.token(t, testDispatchPrincipal)
	logger := logging.New("custody-fixture")
	mux := http.NewServeMux()
	registerV1Routes(mux, &listenerDeps{client: listener, dispatchPrincipal: testDispatchPrincipal, historicalMailPosition: true}, "custody-fixture", logger)
	server := httptest.NewServer(apiAuth(listenerAPIAuth{
		verifier: issuer.verifier, accounts: []string{testDispatchPrincipal}, historicalMailPositionOnly: true, logger: logger,
	}, mux))
	t.Cleanup(server.Close)
	tokenFile := filepath.Join(t.TempDir(), "position-token")
	require.NoError(t, os.WriteFile(tokenFile, []byte(token), 0o600))
	for _, view := range []string{listenerwire.LiveMoveRegistrationView, listenerwire.StoppedMoveOwnerView} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/v1/registry/ses_history_current?view="+view, nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := server.Client().Do(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		require.Equal(t, http.StatusForbidden, resp.StatusCode)
	}
	return server, tokenFile
}

func historicalPositionHTTPProbe(t *testing.T, server *httptest.Server, tokenFile, session string, position listenerwire.HistoricalMailPositionRequest) (int, listenerwire.HistoricalMailPosition) {
	t.Helper()
	data, err := json.Marshal(position)
	require.NoError(t, err)
	route := strings.Replace(listenerwire.HistoricalMailPositionRoute, "{session}", session, 1)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+route, strings.NewReader(string(data)))
	require.NoError(t, err)
	token, err := os.ReadFile(tokenFile)
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer "+string(token))
	request.Header.Set("Content-Type", "application/json")
	response, err := server.Client().Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	var proof listenerwire.HistoricalMailPosition
	if response.StatusCode == http.StatusOK {
		require.NoError(t, json.NewDecoder(response.Body).Decode(&proof))
	}
	return response.StatusCode, proof
}

func TestHistoricalMailPositionOnlyListener(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	const machine, session = "history-window", "ses_custody_window"
	seed, key := testnats.User(t)
	grant := natsgrant.Listener(machine)
	broker := testnats.StartGranted(t, testnats.GrantedUser{Public: key, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}})
	bustest.ProvisionURL(t, broker.AdminURL, 1)
	client := bustest.Client(t, broker.AdminURL, answeredClient(t)...)
	js, err := jetstream.New(client.Connection())
	require.NoError(t, err)
	stream, err := js.CreateStream(ctx, jetstream.StreamConfig{
		Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Storage: jetstream.FileStorage,
		Retention: jetstream.LimitsPolicy, AllowAtomicPublish: true,
		Metadata: map[string]string{bus.StreamIDMetadataKey: "historical-mail-position-fixture"},
	})
	require.NoError(t, err)
	name, ok := bus.SessionConsumerName(session)
	require.True(t, ok)
	subject := contracts.LegacyAgentSubject(session)
	reader, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{
		Durable: name, FilterSubject: subject, AckPolicy: jetstream.AckExplicitPolicy,
	})
	require.NoError(t, err)
	position := func() map[string][2]jetstream.SequenceInfo {
		t.Helper()
		readers := stream.ListConsumers(ctx)
		result := make(map[string][2]jetstream.SequenceInfo)
		for info := range readers.Info() {
			result[info.Name] = [2]jetstream.SequenceInfo{info.Delivered, info.AckFloor}
		}
		require.NoError(t, readers.Err())
		require.Contains(t, result, name)
		return result
	}
	before := position()
	issuer := newClusterIssuer(t)
	dispatch := issuer.token(t, testDispatchPrincipal)
	notDispatch := issuer.token(t, "system:serviceaccount:dispatch:other")
	tokenFile := filepath.Join(t.TempDir(), "dispatch-token")
	require.NoError(t, os.WriteFile(tokenFile, []byte(dispatch), 0o600))
	held := cmdtest.HoldPort(t)
	child := exec.Command(cmdtest.Build(t, "envoy-listener"), historicalMailPositionCommand)
	child.Env = []string{
		"PORT=" + strconv.Itoa(held.Port), "ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=" + machine, "NATS_URLS=" + broker.URL(), "NATS_NKEY_SEED=" + seed,
		"ENVOY_OIDC_ISSUER=" + issuer.issuer.URL(), "ENVOY_OIDC_AUDIENCE=" + listenerTestAudience,
		"ENVOY_OIDC_ACCOUNTS=" + testDispatchPrincipal, "ENVOY_DISPATCH_PRINCIPAL=" + testDispatchPrincipal,
		"ENVOY_API_TOKEN=must-not-enable-shared-token-access",
	}
	held.Pass(child, "ENVOY_LISTEN_FD")
	process := cmdtest.Start(t, "historical position only", child)
	base := "http://127.0.0.1:" + strconv.Itoa(held.Port)
	health := &http.Client{Timeout: 200 * time.Millisecond}
	testwait.Until(t, "the custody-only listener to answer health", func() (string, bool) {
		reply, err := health.Get(base + "/healthz")
		if err != nil {
			return process.Output.String(), false
		}
		_ = reply.Body.Close()
		return process.Output.String(), reply.StatusCode == http.StatusOK
	})
	require.Equal(t, before, position(), "startup must leave the notification consumers and positions unchanged")
	payload, dedupe := servingDispatchAside(t, session, "ACME-48")
	item := contracts.AgentSendEnvelope(session, dedupe, contracts.Message{Source: "dispatch", Text: "A held note.", Payload: payload})
	ack, err := storeServingDispatchSend(t, client, item)
	require.NoError(t, err)
	generation, err := client.HistoricalMailStreamFromLeader(ctx)
	require.NoError(t, err)
	input := listenerwire.HistoricalMailPositionRequest{
		StreamID: generation.ID, StreamEpoch: generation.Epoch, Sequence: ack.Sequence, Subject: subject, Operator: true,
	}
	positionClient := dispatchenvoy.New(base, dispatchenvoy.WithAccountTokenFile(tokenFile))
	result, err := positionClient.HistoricalMailPosition(ctx, session, input)
	require.NoError(t, err)
	require.Equal(t, listenerwire.HistoricalMailPending, result.Verdict)
	require.Equal(t, name, result.Consumer)
	require.Equal(t, before, position(), "the proof must leave every consumer and its delivery position unchanged")
	pending, err := reader.Info(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 1, pending.NumPending)
	require.Zero(t, pending.NumAckPending)

	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/v1/sessions"},
		{http.MethodPost, "/v1/messages/send"},
		{http.MethodPost, "/v1/roles/set"},
		{http.MethodGet, "/v1/registry/" + session + "?view=" + listenerwire.LiveMoveRegistrationView},
		{http.MethodGet, "/v1/registry/" + session + "?view=" + listenerwire.StoppedMoveOwnerView},
		{http.MethodGet, "/metrics"},
	} {
		request, err := http.NewRequestWithContext(ctx, route.method, base+route.path, nil)
		require.NoError(t, err)
		request.Header.Set("Authorization", "Bearer "+dispatch)
		status, _ := do(t, request)
		require.Equal(t, http.StatusNotFound, status, route.path)
	}
	input.Nonce = "BBBBBBBBBBBBBBBBBBBBBBBBBB"
	bytes, err := json.Marshal(input)
	require.NoError(t, err)
	for token, want := range map[string]int{notDispatch: http.StatusForbidden, "must-not-enable-shared-token-access": http.StatusUnauthorized} {
		request, err := http.NewRequestWithContext(ctx, http.MethodPost,
			base+strings.Replace(listenerwire.HistoricalMailPositionRoute, "{session}", session, 1), strings.NewReader(string(bytes)))
		require.NoError(t, err)
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Content-Type", "application/json")
		status, _ := do(t, request)
		require.Equal(t, want, status)
	}
	require.Equal(t, before, position())
	clients, err := broker.Connz()
	require.NoError(t, err)
	var custodyClients int
	for _, connection := range clients.Conns {
		if connection.Name == "envoy-"+historicalMailPositionCommand {
			custodyClients++
			require.LessOrEqual(t, connection.NumSubs, uint32(1), "the position reader may keep only its request reply inbox")
		}
	}
	require.Equal(t, 1, custodyClients)
	require.NoError(t, process.Cmd.Process.Signal(syscall.SIGTERM))
	process.WaitExit(t, "custody-only listener to stop on its own signal")
	require.Zero(t, process.Cmd.ProcessState.ExitCode())
}
