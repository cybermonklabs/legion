package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestTakeoverRecoveryRequestBudgetChargesBeforeEachRequest(t *testing.T) {
	t.Parallel()
	budget := newTakeoverRecoveryRequestBudget()
	for range takeoverRecoveryRequestLimit {
		if !budget.take() {
			t.Fatal("the recovery request budget stopped before its limit")
		}
	}
	if budget.take() {
		t.Fatal("the recovery request budget admitted a request past its limit")
	}
	if got := budget.used(); got != 1024 {
		t.Fatalf("the recovery request budget used %d requests, want 1024", got)
	}
	if takeoverRecoveryRequestLimit != 1024 || takeoverRecoveryFormerHolderLimit != 200 {
		t.Fatalf("the recovery limits are requests=%d reads=%d, want 1024 and 200", takeoverRecoveryRequestLimit, takeoverRecoveryFormerHolderLimit)
	}
}

func TestTakeoverRecoveryScanRotatesAtTwoBatches(t *testing.T) {
	t.Parallel()
	if takeoverRecoveryScanBatchLimit != 1024 || takeoverRecoveryScanBatchesPerPass != 2 {
		t.Fatalf("the recovery scan limits are batch=%d batches=%d, want 1024 and 2", takeoverRecoveryScanBatchLimit, takeoverRecoveryScanBatchesPerPass)
	}
	subjects := make([]string, 2*takeoverRecoveryScanBatchLimit+3)
	for i := range subjects {
		subjects[i] = fmt.Sprintf("agent.%04d", i)
	}
	state := &takeoverRecoverySweepState{}
	first := state.nextBatches(subjects)
	if len(first) != takeoverRecoveryScanBatchesPerPass || len(first[0]) != takeoverRecoveryScanBatchLimit || len(first[1]) != takeoverRecoveryScanBatchLimit {
		t.Fatalf("the first recovery scan batches are %d batches of %d and %d subjects, want %d batches of %d", len(first), len(first[0]), len(first[1]), takeoverRecoveryScanBatchesPerPass, takeoverRecoveryScanBatchLimit)
	}
	second := state.nextBatches(subjects)
	if len(second) != 1 || !slices.Equal(second[0], subjects[2*takeoverRecoveryScanBatchLimit:]) {
		t.Fatalf("the rotated recovery scan is %v, want the unobserved subjects %v", second, subjects[2*takeoverRecoveryScanBatchLimit:])
	}
	third := state.nextBatches(subjects)
	if len(third) != takeoverRecoveryScanBatchesPerPass || !slices.Equal(third[0], subjects[:takeoverRecoveryScanBatchLimit]) {
		t.Fatalf("the recovery scan after every subject had a turn is %v, want the first batch again", third)
	}
	oneMore := &takeoverRecoverySweepState{}
	batches := oneMore.nextBatches(subjects[:takeoverRecoveryScanBatchLimit+1])
	if len(batches) != 2 || len(batches[0]) != 1024 || len(batches[1]) != 1 {
		t.Fatalf("the 1,025-subject scan batches are %d batches of %d and %d subjects, want 2 batches of 1,024 and 1", len(batches), len(batches[0]), len(batches[1]))
	}
}

func TestTakeoverRecoveryScanUsesOnlyReservedNames(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		machine string
		edge    bool
		want    []string
	}{
		{"gke", false, []string{"takeover-recovery-gke-0", "takeover-recovery-gke-1"}},
		{"envoy-hub", false, []string{"takeover-recovery-envoy-hub-0", "takeover-recovery-envoy-hub-1"}},
		{"dispatch", false, nil},
		{"gke", true, nil},
	} {
		t.Run(row.machine, func(t *testing.T) {
			if got := takeoverRecoveryScanNames(row.machine, row.edge); !slices.Equal(got[:], row.want) {
				t.Fatalf("the recovery scan names for machine=%q edge=%t are %v, want %v", row.machine, row.edge, got, row.want)
			}
		})
	}
}

func TestTakeoverRecoverySubjectScanReadsStableHeadersOnThreeServers(t *testing.T) {
	// Not parallel: this proof starts a three-server NATS cluster.
	cluster := testnats.StartCluster(t, 3)
	client, err := bus.ConnectOwningStream(cluster.URLs(), bus.WithReplicas(3))
	if err != nil {
		t.Fatalf("connect the three-server recovery scan stream: %v", err)
	}
	t.Cleanup(client.Close)
	publisher, err := nats.Connect(cluster.URL())
	if err != nil {
		t.Fatalf("connect the recovery scan publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	publisherJS, err := publisher.JetStream()
	if err != nil {
		t.Fatalf("open the acknowledged recovery scan publisher: %v", err)
	}
	const present, absent = "ses_recovery_scan_present", "ses_recovery_scan_absent"
	subject := contracts.LegacyAgentSubject(present)
	for i := range 1100 {
		if _, err := publisherJS.Publish(subject, []byte(fmt.Sprintf(`{"event_id":"evt_recovery_scan_%d"}`, i))); err != nil {
			t.Fatalf("publish recovery scan frame %d: %v", i, err)
		}
	}
	name := takeoverRecoveryScanNames("gke", false)[0]
	watcher := testnats.Connect(t, cluster.URL())
	t.Cleanup(watcher.Close)
	wire := make(chan *nats.Msg, 8)
	for _, api := range []string{
		"$JS.API.STREAM.INFO." + bus.Stream,
		"$JS.API.CONSUMER.CREATE." + bus.Stream + "." + name,
		"$JS.API.CONSUMER.DURABLE.CREATE." + bus.Stream + "." + name,
	} {
		if _, err := watcher.ChanSubscribe(api, wire); err != nil {
			t.Fatalf("watch recovery scan request %s: %v", api, err)
		}
	}
	mark := "takeover-recovery-scan-mark"
	if _, err := watcher.ChanSubscribe(mark, wire); err != nil {
		t.Fatalf("watch recovery scan mark: %v", err)
	}
	if err := watcher.Flush(); err != nil {
		t.Fatalf("flush recovery scan request watch: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	scan, err := scanTakeoverRecoverySubjects(ctx, listenerDeliveryHandlerConfig{client: client, machineID: "gke"},
		newTakeoverRecoveryRequestBudget(), name, "stable-attempt",
		[]string{subject, contracts.LegacyAgentSubject(absent)})
	if err != nil {
		t.Fatalf("scan the former-holder subjects: %v", err)
	}
	if err := client.Connection().Publish(mark, nil); err != nil {
		t.Fatalf("mark recovery scan requests: %v", err)
	}
	if err := client.Connection().Flush(); err != nil {
		t.Fatalf("flush recovery scan request mark: %v", err)
	}
	var createActions, streamFilters []string
collect:
	for {
		select {
		case message := <-wire:
			if message.Subject == mark {
				break collect
			}
			switch message.Subject {
			case "$JS.API.STREAM.INFO." + bus.Stream:
				var request struct {
					SubjectsFilter string `json:"subjects_filter"`
				}
				if len(message.Data) != 0 {
					if err := json.Unmarshal(message.Data, &request); err != nil {
						t.Fatalf("decode recovery scan stream request %q: %v", message.Data, err)
					}
				}
				streamFilters = append(streamFilters, request.SubjectsFilter)
			default:
				var request struct {
					Action string `json:"action"`
				}
				if err := json.Unmarshal(message.Data, &request); err != nil {
					t.Fatalf("decode recovery scan consumer request %q: %v", message.Data, err)
				}
				createActions = append(createActions, request.Action)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the recovery scan request mark did not arrive")
		}
	}
	if !slices.Equal(createActions, []string{"create"}) {
		t.Fatalf("the recovery scan consumer requests have actions %v, want one create-only request", createActions)
	}
	plain, exact := 0, 0
	for _, filter := range streamFilters {
		switch filter {
		case "":
			plain++
		case contracts.LegacyAgentSubject(absent):
			exact++
		default:
			t.Fatalf("the recovery scan read subjects filter %q, want only its exact absent subject", filter)
		}
	}
	if !scan.complete {
		t.Fatal("the stable scan did not certify its complete initial pending set")
	}
	if plain != 2 || exact != 1 {
		t.Fatalf("the recovery scan stream filters are %v, want two plain reads and one exact absent-subject read", streamFilters)
	}
	if !scan.has(subject) || scan.has(contracts.LegacyAgentSubject(absent)) {
		t.Fatalf("the stable scan subjects are %+v, want only %s", scan.present, subject)
	}
}

func TestTakeoverRecoveryCrashRigUsesThreeReplicas(t *testing.T) {
	// Not parallel: this control starts a three-server NATS cluster.
	cluster := testnats.StartCluster(t, 3)
	rig := newCrashRigAs(t, cluster.Servers[0].URL(), cluster.Servers[0].URL(), crashRigOptions{takeoverRecovery: true})
	stream, err := rig.harness.client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the recovery stream: %v", err)
	}
	if stream.Config.Replicas != 3 {
		t.Fatalf("the recovery stream has %d replicas, want the production shape of 3", stream.Config.Replicas)
	}
}

func TestTakeoverClaimDrainUsesClaimTimeInsteadOfRecordRefresh(t *testing.T) {
	t.Parallel()
	claimedAt := time.Date(2026, time.December, 3, 0, 0, 0, 0, time.UTC)
	now := claimedAt.Add(roleKeepWindow + time.Nanosecond)
	postHour := bus.StoredTakeoverRecord{
		Subject: bus.TakeoverSubject("recovery-scheduled", "ses_recovery_previous", "attempt"),
		Written: now,
		Record: bus.TakeoverRecord{
			Role:      "recovery-scheduled",
			Previous:  "ses_recovery_previous",
			ClaimedAt: claimedAt.UnixMilli(),
			Bound:     true,
		},
	}
	underHour := postHour
	underHour.Subject = bus.TakeoverSubject("recovery-under-hour", "ses_recovery_previous", "attempt-under-hour")
	underHour.Record.Role = "recovery-under-hour"
	underHour.Record.ClaimedAt = claimedAt.Add(30 * time.Minute).UnixMilli()
	cfg := listenerDeliveryHandlerConfig{takeoverRecovery: true, now: func() time.Time { return now }}
	got := claimDrainTakeoverRecords(cfg, []bus.StoredTakeoverRecord{postHour, underHour})
	if len(got) != 1 || got[0].Subject != underHour.Subject {
		t.Fatalf("the claim drain records after the first hour are %+v, want the under-hour record alone", got)
	}
}

func TestTakeoverRecoveryClaimDrainLeavesPostHourTraversalToTheSweep(t *testing.T) {
	// Not parallel: this control starts a three-server NATS cluster.
	cluster := testnats.StartCluster(t, 3)
	rig := newCrashRigAs(t, cluster.Servers[0].URL(), cluster.Servers[0].URL(), crashRigOptions{takeoverRecovery: true})
	const previous, role = "ses_recovery_claim_drain_previous", "recovery-claim-drain"
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	rig.storeToSession(previous, 1)
	stored := rig.stored(contracts.LegacyAgentSubject(previous))
	if len(stored) != 1 {
		t.Fatalf("the post-hour former holder has %d frames, want one", len(stored))
	}
	next := stored[0].seq
	record := bus.TakeoverRecord{
		Role:      role,
		Previous:  previous,
		ClaimedAt: rig.clock.Now().Add(-roleKeepWindow - time.Minute).UnixMilli(),
		Next:      next,
		Bound:     true,
	}
	if err := rig.harness.client.WriteTakeoverRecord(ctx, bus.TakeoverSubject(role, previous, "post-hour"), record); err != nil {
		t.Fatalf("write the post-hour takeover record: %v", err)
	}
	wire := watchTakeoverWire(t, cluster.Servers[0].URL())
	runTakenRoleDrain(rig.cfg(), role)
	reads := wire.count(rig.harness.client)
	if reads.previous != 0 {
		t.Fatalf("the claim-triggered drain read %d former-holder messages after the hour, want the scheduled sweep alone to traverse them", reads.previous)
	}
}

func TestTakeoverRecoveryPassUsesTheClaimHourAfterTheRecordRefreshes(t *testing.T) {
	// Not parallel: this proof starts a three-server NATS cluster.
	cluster := testnats.StartCluster(t, 3)
	rig := newCrashRigAs(t, cluster.Servers[0].URL(), cluster.Servers[0].URL(), crashRigOptions{takeoverRecovery: true})
	const previous, holder, role = "ses_recovery_refreshed_previous", "ses_recovery_refreshed_holder", "recovery-refreshed-record"
	rig.gone(previous)
	grantRoleClaim(t, rig.away, previous, role, "previous-process", false)
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{
		skipClaimHandover: func(r string) bool { return r == role },
	})
	rig.relayed(holder, answerDone)
	rig.claim(rig.mux, holder, role)

	const messages = takeoverRecoveryFormerHolderLimit + 2
	var first uint64
	for i := range messages {
		eventID := rig.lateForward(previous, role, fmt.Sprintf("recovery pass %d", i))
		if i == 0 {
			first = rig.seqOn(contracts.LegacyAgentSubject(previous), eventID)
		}
	}
	records, err := rig.harness.client.TakeoverRecords(t.Context(), role)
	if err != nil {
		t.Fatalf("read the takeover record: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("the takeover records are %+v, want one", records)
	}
	record := records[0]
	record.Record.ClaimedAt = time.Now().Add(-roleKeepWindow - time.Minute).UnixMilli()
	record.Record.Next = first
	if _, err := rig.harness.client.WriteTakeoverRecordAt(t.Context(), record, record.Record); err != nil {
		t.Fatalf("refresh the post-hour takeover record: %v", err)
	}
	records, err = rig.harness.client.TakeoverRecords(t.Context(), role)
	if err != nil {
		t.Fatalf("read the refreshed takeover record: %v", err)
	}
	record = records[0]
	work := &takeoverRecoverySweepWork{
		budget:  newTakeoverRecoveryRequestBudget(),
		present: map[string]struct{}{contracts.LegacyAgentSubject(previous): {}},
	}
	cfg := rig.cfg()
	cfg.takeoverRecoverySweep = work
	runTakeoverPasses(t.Context(), cfg, []bus.StoredTakeoverRecord{record})
	if got := work.budget.used(); got == 0 {
		t.Fatal("the refreshed post-hour record ran without the scheduled recovery budget")
	}
	records, err = rig.harness.client.TakeoverRecords(t.Context(), role)
	if err != nil {
		t.Fatalf("read the record after its scheduled pass: %v", err)
	}
	if records[0].Record.Finished {
		t.Fatal("the post-hour recovery ran more than one bounded pass and reached the end")
	}
	firstNext := records[0].Record.Next
	// LastStoredSequence spends two of the 200 former-holder reads before this pass reads frames.
	const expectedFrames = takeoverRecoveryFormerHolderLimit - 2
	if advanced := firstNext - first; advanced != expectedFrames {
		t.Fatalf("the first scheduled pass advanced Next by %d messages, want %d after reserving its two last-sequence reads", advanced, expectedFrames)
	}
	secondWork := &takeoverRecoverySweepWork{
		budget:  newTakeoverRecoveryRequestBudget(),
		present: map[string]struct{}{contracts.LegacyAgentSubject(previous): {}},
	}
	cfg.takeoverRecoverySweep = secondWork
	runTakeoverPasses(t.Context(), cfg, records)
	records, err = rig.harness.client.TakeoverRecords(t.Context(), role)
	if err != nil {
		t.Fatalf("read the record after its later scheduled pass: %v", err)
	}
	if records[0].Record.Next <= firstNext {
		t.Fatalf("the later scheduled pass did not resume from Next %d: %+v", firstNext, records[0].Record)
	}
	if got := secondWork.budget.used(); got > takeoverRecoveryRequestLimit {
		t.Fatalf("the later scheduled pass charged %d requests, want at most %d", got, takeoverRecoveryRequestLimit)
	}
}

func TestTakeoverRecoveryReservesBothLastSequenceRequests(t *testing.T) {
	// Not parallel: this proof starts a three-server NATS cluster.
	cluster := testnats.StartCluster(t, 3)
	rig := newCrashRigAs(t, cluster.Servers[0].URL(), cluster.Servers[0].URL(), crashRigOptions{takeoverRecovery: true})
	const previous, holder, role = "ses_recovery_request_previous", "ses_recovery_request_holder", "recovery-request-reservation"
	rig.gone(previous)
	grantRoleClaim(t, rig.away, previous, role, "previous-process", false)
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{
		skipClaimHandover: func(r string) bool { return r == role },
	})
	rig.relayed(holder, answerDone)
	rig.claim(rig.mux, holder, role)
	rig.lateForward(previous, role, "the last stored sequence needs its message read")
	records, err := rig.harness.client.TakeoverRecords(t.Context(), role)
	if err != nil {
		t.Fatalf("read the takeover record: %v", err)
	}
	record := records[0]
	record.Record.ClaimedAt = time.Now().Add(-roleKeepWindow - time.Minute).UnixMilli()
	record.Written = time.Now().Add(-roleKeepWindow - time.Minute)
	work := &takeoverRecoverySweepWork{
		budget:  &takeoverRecoveryRequestBudget{requests: takeoverRecoveryRequestLimit - 1},
		present: map[string]struct{}{contracts.LegacyAgentSubject(previous): {}},
	}
	cfg := rig.cfg()
	cfg.takeoverRecoverySweep = work
	if !takeoverNeedsScheduledRecovery(cfg, record) {
		t.Fatal("the fixture is not a post-hour recovery record")
	}
	probe := watchJetStreamAPI(t, cluster.Servers[0].URL(), rig.harness.client.Conn, "$JS.API.>")
	if _, err := runTakeoverPass(t.Context(), cfg, record); err != nil {
		t.Fatalf("run a pass without room for both last-sequence requests: %v", err)
	}
	if got := work.budget.used(); got != takeoverRecoveryRequestLimit-1 {
		t.Fatalf("the pass reserved %d requests with room for only one last-sequence request, want %d", got, takeoverRecoveryRequestLimit-1)
	}
	if calls := probe.callsBeforeControl(t, rig.harness.client.JS()); len(calls) != 0 {
		t.Fatalf("the pass sent %d requests after its budget could not reserve both last-sequence requests: %v", len(calls), calls)
	}
}

func TestTakeoverRecoveryScanReportsCapacityAndMetadataFailures(t *testing.T) {
	// Not parallel: its subtests start three-server NATS clusters.
	t.Run("capacity", func(t *testing.T) {
		cluster := testnats.StartCluster(t, 3)
		client, err := bus.ConnectOwningStream(cluster.URLs(), bus.WithReplicas(3))
		if err != nil {
			t.Fatalf("connect the three-server recovery scan stream: %v", err)
		}
		t.Cleanup(client.Close)
		harness := newListenerDeliveryHarnessOn(t, client)
		stream, err := client.JS().StreamInfo(bus.Stream)
		if err != nil {
			t.Fatalf("read the recovery stream: %v", err)
		}
		stream.Config.MaxConsumers = 4
		if _, err := client.JS().UpdateStream(&stream.Config); err != nil {
			t.Fatalf("set the recovery stream consumer limit: %v", err)
		}
		cfg := harness.config
		cfg.machineID = "gke"
		scan, err := scanTakeoverRecoverySubjects(t.Context(), cfg, newTakeoverRecoveryRequestBudget(),
			takeoverRecoveryScanNames("gke", false)[0], "capacity", []string{contracts.LegacyAgentSubject("ses_recovery_capacity")})
		if err != nil {
			t.Fatalf("scan at the consumer limit: %v", err)
		}
		if scan.complete {
			t.Fatal("the capacity refusal certified a subject scan")
		}
	})

	t.Run("metadata mismatch", func(t *testing.T) {
		cluster := testnats.StartCluster(t, 3)
		client, err := bus.ConnectOwningStream(cluster.URLs(), bus.WithReplicas(3))
		if err != nil {
			t.Fatalf("connect the three-server recovery scan stream: %v", err)
		}
		t.Cleanup(client.Close)
		harness := newListenerDeliveryHarnessOn(t, client)
		name := takeoverRecoveryScanNames("gke", false)[0]
		subject := contracts.LegacyAgentSubject("ses_recovery_metadata")
		if _, err := client.PublishStoredAck(t.Context(), subject, contracts.Envelope{EventID: "evt_recovery_metadata", Topic: subject, DedupeKey: "recovery-metadata"}, "recovery-metadata"); err != nil {
			t.Fatalf("store the competing-generation fixture: %v", err)
		}
		if _, err := client.JS().AddConsumer(bus.Stream, &nats.ConsumerConfig{
			Name:               name,
			Durable:            name,
			DeliverPolicy:      nats.DeliverLastPerSubjectPolicy,
			AckPolicy:          nats.AckNonePolicy,
			FilterSubjects:     []string{subject},
			HeadersOnly:        true,
			InactiveThreshold:  takeoverRecoveryScanInactive,
			MaxRequestBatch:    takeoverRecoveryScanReplies,
			MaxRequestMaxBytes: takeoverRecoveryScanBytes,
			MaxRequestExpires:  takeoverRecoveryScanWait,
			Metadata:           map[string]string{"takeover_recovery_attempt": "first-attempt"},
		}); err != nil {
			t.Fatalf("create the scan consumer with its prior attempt: %v", err)
		}
		cfg := harness.config
		cfg.machineID = "gke"
		if _, err := scanTakeoverRecoverySubjects(t.Context(), cfg, newTakeoverRecoveryRequestBudget(),
			name, "second-attempt", []string{subject}); err == nil {
			t.Fatal("the scan accepted a consumer from another recovery attempt")
		}
	})
}

func TestTakeoverRecoveryLostCreateReplyAndOverlappingProcessesKeepTwoServerConsumers(t *testing.T) {
	// Not parallel: this control starts a three-server NATS cluster.
	cluster := testnats.StartCluster(t, 3)
	client, err := bus.ConnectOwningStream(cluster.URLs(), bus.WithReplicas(3))
	if err != nil {
		t.Fatalf("connect the three-server recovery stream: %v", err)
	}
	t.Cleanup(client.Close)
	harness := newListenerDeliveryHarnessOn(t, client)
	cfg := harness.config
	cfg.machineID = "gke"
	names := takeoverRecoveryScanNames(cfg.machineID, false)
	if len(names) != 2 {
		t.Fatalf("the gke recovery scan names are %v, want two reserved names", names)
	}
	lostSubject := contracts.LegacyAgentSubject("ses_recovery_lost_create_reply")
	if _, err := client.PublishStoredAck(t.Context(), lostSubject, contracts.Envelope{EventID: "evt_recovery_lost_create", Topic: lostSubject, DedupeKey: "recovery-lost-create"}, "recovery-lost-create"); err != nil {
		t.Fatalf("store the lost-create fixture: %v", err)
	}
	if _, err := client.JS().AddConsumer(bus.Stream, &nats.ConsumerConfig{
		Name:               names[0],
		Durable:            names[0],
		DeliverPolicy:      nats.DeliverLastPerSubjectPolicy,
		AckPolicy:          nats.AckNonePolicy,
		FilterSubjects:     []string{lostSubject},
		HeadersOnly:        true,
		InactiveThreshold:  takeoverRecoveryScanInactive,
		MaxRequestBatch:    takeoverRecoveryScanReplies,
		MaxRequestMaxBytes: takeoverRecoveryScanBytes,
		MaxRequestExpires:  takeoverRecoveryScanWait,
		Metadata:           map[string]string{"takeover_recovery_attempt": "attempt-whose-create-reply-was-lost"},
	}); err != nil {
		t.Fatalf("create the first reserved consumer before losing its reply: %v", err)
	}
	lost, err := scanTakeoverRecoverySubjects(t.Context(), cfg, newTakeoverRecoveryRequestBudget(), names[0], "later-attempt", []string{lostSubject})
	if err == nil || lost.complete {
		t.Fatalf("the scan after a lost create reply returned complete=%t err=%v, want an unproved pending batch", lost.complete, err)
	}
	otherSubject := contracts.LegacyAgentSubject("ses_recovery_overlapping_process")
	if _, err := client.PublishStoredAck(t.Context(), otherSubject, contracts.Envelope{EventID: "evt_recovery_overlapping", Topic: otherSubject, DedupeKey: "recovery-overlapping"}, "recovery-overlapping"); err != nil {
		t.Fatalf("store the overlapping-process fixture: %v", err)
	}
	second, err := scanTakeoverRecoverySubjects(t.Context(), cfg, newTakeoverRecoveryRequestBudget(), names[1], "other-process", []string{otherSubject})
	if err != nil || !second.complete {
		t.Fatalf("the other process's reserved scan returned complete=%t err=%v, want a complete empty scan", second.complete, err)
	}
	var resident []string
	for name := range client.JS().ConsumerNames(bus.Stream) {
		if slices.Contains(names, name) {
			resident = append(resident, name)
		}
	}
	slices.Sort(resident)
	if !slices.Equal(resident, names) {
		t.Fatalf("the server holds recovery scan consumers %v, want the two reserved names %v", resident, names)
	}
	t.Logf("R17 lost-create and overlapping-process control: server-resident recovery scan consumers=%d names=%v", len(resident), resident)
}

func TestTakeoverRecoveryScanDoesNotCertifyAcrossAChangedStream(t *testing.T) {
	// Not parallel: this control changes a three-server stream during its scan.
	cluster := testnats.StartCluster(t, 3)
	client, err := bus.ConnectOwningStream(cluster.URLs(), bus.WithReplicas(3))
	if err != nil {
		t.Fatalf("connect the three-server recovery stream: %v", err)
	}
	t.Cleanup(client.Close)
	harness := newListenerDeliveryHarnessOn(t, client)
	cfg := harness.config
	cfg.machineID = "gke"
	name := takeoverRecoveryScanNames(cfg.machineID, false)[0]
	subject := contracts.LegacyAgentSubject("ses_recovery_changed_stream")
	if _, err := client.PublishStoredAck(t.Context(), subject, contracts.Envelope{EventID: "evt_recovery_changed_stream", Topic: subject, DedupeKey: "recovery-changed-stream"}, "recovery-changed-stream"); err != nil {
		t.Fatalf("store the changed-stream fixture: %v", err)
	}
	mutator := testnats.Connect(t, cluster.Servers[1].URL())
	t.Cleanup(mutator.Close)
	mutatorJS, err := mutator.JetStream()
	if err != nil {
		t.Fatalf("open the stream-changing JetStream client: %v", err)
	}
	changed := make(chan error, 1)
	subscription, err := mutator.Subscribe("$JS.API.CONSUMER.CREATE."+bus.Stream+"."+name, func(*nats.Msg) {
		stream, err := mutatorJS.StreamInfo(bus.Stream)
		if err == nil {
			stream.Config.Metadata = maps.Clone(stream.Config.Metadata)
			stream.Config.Metadata[bus.StreamIDMetadataKey] = "r17-stream-changed-during-scan"
			_, err = mutatorJS.UpdateStream(&stream.Config)
		}
		changed <- err
	})
	if err != nil {
		t.Fatalf("watch the recovery scan's consumer create: %v", err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	if err := mutator.Flush(); err != nil {
		t.Fatalf("flush the stream-change watcher: %v", err)
	}
	scan, scanErr := scanTakeoverRecoverySubjects(t.Context(), cfg, newTakeoverRecoveryRequestBudget(), name, "changed-stream",
		[]string{subject})
	select {
	case err := <-changed:
		if err != nil {
			t.Fatalf("change the stream while the recovery scan runs: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the recovery scan did not create its consumer, so the changed-stream control did not run")
	}
	if scanErr != nil {
		t.Fatalf("scan a stream that changed during the pull: %v", scanErr)
	}
	if scan.complete {
		t.Fatal("the recovery scan certified a changed stream")
	}
}

func TestTakeoverRecoveryCapacityRefusalWarnsOncePerSweep(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	client, err := bus.ConnectOwningStream(cluster.URLs(), bus.WithReplicas(3))
	if err != nil {
		t.Fatalf("connect the three-server recovery scan stream: %v", err)
	}
	t.Cleanup(client.Close)
	harness := newListenerDeliveryHarnessOn(t, client)
	stream, err := client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the recovery stream: %v", err)
	}
	stream.Config.MaxConsumers = 4
	if _, err := client.JS().UpdateStream(&stream.Config); err != nil {
		t.Fatalf("set the recovery stream consumer limit: %v", err)
	}
	now := time.Now()
	cfg := harness.config
	cfg.machineID = "gke"
	cfg.takeoverRecovery = true
	cfg.now = func() time.Time { return now }
	records := make([]bus.StoredTakeoverRecord, 0, takeoverRecoveryScanBatchLimit+1)
	for i := range takeoverRecoveryScanBatchLimit + 1 {
		records = append(records, bus.StoredTakeoverRecord{
			Subject: fmt.Sprintf("takeover-recovery-capacity-%d", i),
			Record: bus.TakeoverRecord{
				Role:      "recovery-capacity",
				Previous:  fmt.Sprintf("ses_recovery_capacity_%d", i),
				Bound:     true,
				ClaimedAt: now.Add(-roleKeepWindow - time.Nanosecond).UnixMilli(),
			},
		})
	}
	from := harness.logs.Len()
	scheduleTakeoverRecovery(t.Context(), cfg, &takeoverRecoverySweepState{}, records)
	logs := harness.logs.String()[from:]
	const message = "listener takeover recovery subject scan left records pending because the notification stream has too few free consumer slots"
	if got := strings.Count(logs, message); got != 1 {
		t.Fatalf("the capacity refusal logged %d lines, want one warning per sweep:\n%s", got, logs)
	}
	if !strings.Contains(logs, `"level":"WARN"`) || !strings.Contains(logs, `"max_consumers":4`) || !strings.Contains(logs, `"consumers":0`) {
		t.Fatalf("the capacity warning does not name its level and consumer counts:\n%s", logs)
	}
}

// A byte-limited pull can observe some subjects without proving whether later subjects are present.
// Each five-minute sweep must retry only those unobserved subjects so the quiet tail receives a
// scan before the recovery deadline.
func TestTakeoverRecoveryRetriesUnobservedSubjectsAfterAPartialPull(t *testing.T) {
	// Not parallel: this proof starts a three-server NATS cluster.
	cluster := testnats.StartCluster(t, 3)
	client, err := bus.ConnectOwningStream(cluster.URLs(), bus.WithReplicas(3))
	if err != nil {
		t.Fatalf("connect the three-server recovery scan stream: %v", err)
	}
	t.Cleanup(client.Close)
	harness := newListenerDeliveryHarnessOn(t, client)
	const quiet = "ses_recovery_partial_quiet"
	now := time.Now()
	records := make([]bus.StoredTakeoverRecord, 0, takeoverRecoveryScanBatchLimit)
	for i := range takeoverRecoveryScanBatchLimit - 1 {
		previous := fmt.Sprintf("ses_recovery_partial_%04d", i)
		subject := contracts.LegacyAgentSubject(previous)
		records = append(records, bus.StoredTakeoverRecord{
			Subject: bus.TakeoverSubject(fmt.Sprintf("recovery-partial-%04d", i), previous, fmt.Sprintf("%x", i)),
			Written: now.Add(-roleKeepWindow),
			Record: bus.TakeoverRecord{
				Role:      fmt.Sprintf("recovery-partial-%04d", i),
				Previous:  previous,
				ClaimedAt: now.Add(-roleKeepWindow).UnixMilli(),
				Bound:     true,
			},
		})
		if err := client.Conn.PublishMsg(&nats.Msg{
			Subject: subject,
			Header:  nats.Header{"X-Recovery-Padding": {strings.Repeat("x", 8<<10)}},
			Data:    []byte(`{"event_id":"recovery-partial"}`),
		}); err != nil {
			t.Fatalf("publish the header-heavy subject %s: %v", subject, err)
		}
	}
	quietSubject := contracts.LegacyAgentSubject(quiet)
	records = append(records, bus.StoredTakeoverRecord{
		Subject: bus.TakeoverSubject("recovery-partial-quiet", quiet, "quiet"),
		Written: now.Add(-roleKeepWindow),
		Record: bus.TakeoverRecord{
			Role:      "recovery-partial-quiet",
			Previous:  quiet,
			ClaimedAt: now.Add(-roleKeepWindow).UnixMilli(),
			Bound:     true,
		},
	})
	if err := client.Conn.Publish(quietSubject, []byte(`{"event_id":"recovery-partial-quiet"}`)); err != nil {
		t.Fatalf("publish the quiet tail subject: %v", err)
	}
	if err := client.Conn.FlushTimeout(5 * time.Second); err != nil {
		t.Fatalf("flush the partial-scan subjects: %v", err)
	}
	cfg := harness.config
	cfg.machineID = "gke"
	cfg.takeoverRecovery = true
	cfg.now = func() time.Time { return now }
	state := &takeoverRecoverySweepState{}
	for sweep := range 3 {
		_, work := scheduleTakeoverRecovery(t.Context(), cfg, state, records)
		if work != nil && work.permits(quietSubject) {
			return
		}
		for _, name := range takeoverRecoveryScanNames("gke", false) {
			_ = client.JS().DeleteConsumer(bus.Stream, name)
		}
		if sweep == 2 {
			break
		}
	}
	t.Fatal("three repeated partial scans did not reach the quiet tail subject")
}

func TestTakeoverRecoveryScanLeavesFourConsumerSlotsFree(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		maxConsumers int
		consumers    int
		want         bool
	}{
		{"unlimited stream", 0, 24000, true},
		{"five free slots", 24, 19, true},
		{"four free slots", 24, 20, false},
		{"over capacity", 24, 25, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			stream := &nats.StreamInfo{Config: nats.StreamConfig{MaxConsumers: row.maxConsumers}, State: nats.StreamState{Consumers: row.consumers}}
			if got := takeoverRecoveryScanHasCapacity(stream); got != row.want {
				t.Fatalf("scan capacity at max_consumers=%d consumers=%d is %t, want %t", row.maxConsumers, row.consumers, got, row.want)
			}
		})
	}
}

func TestTakeoverRecoverySharesFormerHolderRecordsAcrossSweeps(t *testing.T) {
	t.Parallel()
	records := []bus.StoredTakeoverRecord{
		{Subject: bus.TakeoverSubject("recovery-share-a", "ses_recovery_share", "a")},
		{Subject: bus.TakeoverSubject("recovery-share-b", "ses_recovery_share", "b")},
	}
	state := &takeoverRecoverySweepState{}
	if got := state.nextRecord("agent.ses_recovery_share", records); got.Subject != records[0].Subject {
		t.Fatalf("the first recovery share is %s, want %s", got.Subject, records[0].Subject)
	}
	if got := state.nextRecord("agent.ses_recovery_share", records); got.Subject != records[1].Subject {
		t.Fatalf("the second recovery share is %s, want %s", got.Subject, records[1].Subject)
	}
}

type recoveryCohortPass struct {
	total, budget, finished, subjects, consumers int
	errors                                       []uint64
	leader, version                              string
	leaderCPU                                    float64
}

func TestTakeoverRecoveryCohortsOnThreeReplicas(t *testing.T) {
	// Not parallel: each cohort starts two three-server NATS clusters.
	for _, row := range []struct {
		name string
		age  time.Duration
	}{
		{name: "61 minutes", age: 61 * time.Minute},
		{name: "two hours", age: 2 * time.Hour},
	} {
		t.Run(row.name, func(t *testing.T) {
			const cohortRecords = 600
			cohort := runTakeoverRecoveryCohort(t, row.age, cohortRecords)
			control := runTakeoverRecoveryCohort(t, row.age, 0)
			if len(cohort) != 3 || len(control) != 3 {
				t.Fatalf("the cohort and zero-record control ran %d and %d sweeps, want three each", len(cohort), len(control))
			}
			finished := 0
			for sweep := range cohort {
				got, want := cohort[sweep], control[sweep]
				if got.finished > cohortRecords-finished {
					t.Fatalf("sweep %d finished %d recovery records after %d already finished, want at most %d", sweep+1, got.finished, finished, cohortRecords-finished)
				}
				if sweep == 0 && (got.finished == 0 || got.finished >= cohortRecords) {
					t.Fatalf("the first sweep finished %d recovery records, want a nonzero budget-bounded subset of %d", got.finished, cohortRecords)
				}
				if want.finished != 0 {
					t.Fatalf("zero-record control sweep %d finished %d recovery records, want zero", sweep+1, want.finished)
				}
				finished += got.finished
				if got.budget > takeoverRecoveryRequestLimit {
					t.Fatalf("sweep %d used %d recovery budget requests, want at most %d", sweep+1, got.budget, takeoverRecoveryRequestLimit)
				}
				if got.total < want.total {
					t.Fatalf("sweep %d sent %d requests for the cohort and %d for the zero-record control", sweep+1, got.total, want.total)
				}
				postHour := got.total - want.total
				if postHour > takeoverRecoveryRequestLimit {
					t.Fatalf("sweep %d sent %d post-hour recovery requests, want at most %d", sweep+1, postHour, takeoverRecoveryRequestLimit)
				}
				if !slices.Equal(got.errors, want.errors) || !slices.Equal(got.errors, make([]uint64, len(got.errors))) {
					t.Fatalf("sweep %d /jsz api.errors deltas are cohort=%v zero-record=%v, want matching zero deltas", sweep+1, got.errors, want.errors)
				}
				t.Logf("R17 cohort age=%s sweep=%d finished=%d cumulative_finished=%d budget_requests=%d subjects=%d consumers=%d wire_total=%d post_hour_recovery=%d jsz_error_deltas=%v leader=%s nats=%s leader_cpu_percent=%.6f",
					row.age, sweep+1, got.finished, finished, got.budget, got.subjects, got.consumers, got.total, postHour, got.errors, got.leader, got.version, got.leaderCPU)
			}
			if finished != cohortRecords {
				t.Fatalf("three sweeps finished %d recovery records cumulatively, want all %d after rotating to later subjects", finished, cohortRecords)
			}
		})
	}
}

func TestTakeoverRecoveryPlantedPastNextAddsOneAPIErrors(t *testing.T) {
	// Not parallel: this control reads every server's monitoring endpoint.
	cluster := testnats.StartCluster(t, 3)
	rig := newCrashRigAs(t, cluster.Servers[0].URL(), cluster.Servers[0].URL(), crashRigOptions{takeoverRecovery: true})
	before := recoveryClusterAPIErrors(t, cluster)
	response, err := rig.lane.Request("$JS.API.STREAM.MSG.GET."+bus.Stream,
		[]byte(`{"seq":1,"next_by_subj":"notifications.agent.r17-planted-empty"}`), 5*time.Second)
	if err != nil {
		t.Fatalf("plant a read past Next on the empty subject: %v", err)
	}
	var answer struct {
		Error *nats.APIError `json:"error"`
	}
	if err := json.Unmarshal(response.Data, &answer); err != nil || answer.Error == nil || answer.Error.Code != http.StatusNotFound {
		t.Fatalf("the planted empty-subject read answered %s (decode %v), want one API 404", response.Data, err)
	}
	after := recoveryClusterAPIErrors(t, cluster)
	deltas := recoveryErrorDeltas(t, before, after)
	total := uint64(0)
	for _, delta := range deltas {
		total += delta
	}
	if total != 1 {
		t.Fatalf("the planted read changed the servers' /jsz api.errors by %v, want one error", deltas)
	}
	t.Logf("R17 planted empty-subject read /jsz api.errors deltas=%v", deltas)
}

func runTakeoverRecoveryCohort(t *testing.T, age time.Duration, records int) []recoveryCohortPass {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	rig := newCrashRigAs(t, cluster.Servers[0].URL(), cluster.Servers[0].URL(), crashRigOptions{takeoverRecovery: true})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	claimedAt := rig.clock.Now().Add(-age).UnixMilli()
	for i := range records {
		role := fmt.Sprintf("r17-cohort-%03d", i)
		previous := fmt.Sprintf("ses_r17_cohort_%03d", i)
		record := bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: claimedAt, Next: 1, Bound: true}
		if err := rig.harness.client.WriteTakeoverRecord(ctx, bus.TakeoverSubject(role, previous, fmt.Sprintf("%03d", i)), record); err != nil {
			t.Fatalf("write cohort takeover record %d: %v", i, err)
		}
	}
	wire := watchTakeoverWire(t, cluster.Servers[0].URL())
	cfg, sweep := rig.cfg(), newKeptRoleSweep()
	finished := 0
	setTakeoverFaults(t, cfg, takeoverFaultSet{beforeRecordWrite: func(_ string, _ string, _ uint64, done bool) {
		if done {
			finished++
		}
	}})
	result := make([]recoveryCohortPass, 0, 3)
	for pass := range 3 {
		beforeFinished := finished
		before := recoveryClusterAPIErrors(t, cluster)
		sweepPassEnded(ctx, cfg, sweep)
		reads := wire.countClient(cfg.client)
		if records != 0 && (reads.claims != 0 || reads.previous != 0) {
			t.Fatalf("empty-subject recovery sweep %d read claims=%d former-holders=%d, want the scan finish to require neither", pass+1, reads.claims, reads.previous)
		}
		after := recoveryClusterAPIErrors(t, cluster)
		stream, err := cfg.client.JS().StreamInfo(bus.Stream, &nats.StreamInfoRequest{SubjectsFilter: bus.TakeoverSubjectPrefix + ">"})
		if err != nil {
			t.Fatalf("read the stream after cohort sweep %d: %v", pass+1, err)
		}
		leader, version, cpu := recoveryLeaderCPU(t, cluster, cfg.client)
		result = append(result, recoveryCohortPass{
			total:     reads.all,
			budget:    sweep.recovery.requests,
			finished:  finished - beforeFinished,
			subjects:  len(stream.State.Subjects),
			consumers: stream.State.Consumers,
			errors:    recoveryErrorDeltas(t, before, after),
			leader:    leader,
			version:   version,
			leaderCPU: cpu,
		})
		if pass < 2 {
			// Production sweeps are five minutes apart, so this 30-second inactive consumer has
			// expired before the next one. Delete it here rather than wait in this three-server test.
			if finished > beforeFinished {
				if err := cfg.client.JS().DeleteConsumer(bus.Stream, takeoverRecoveryScanNames("gke", false)[0]); err != nil {
					t.Fatalf("remove the scan consumer before the next scheduled sweep: %v", err)
				}
			}
			_ = wire.countClient(cfg.client)
		}
	}
	return result
}

func recoveryClusterAPIErrors(t *testing.T, cluster *testnats.Cluster) []uint64 {
	t.Helper()
	errors := make([]uint64, len(cluster.Servers))
	for i, server := range cluster.Servers {
		errors[i] = takeoverAPIErrors(t, server)
	}
	return errors
}

func recoveryErrorDeltas(t *testing.T, before, after []uint64) []uint64 {
	t.Helper()
	if len(before) != len(after) {
		t.Fatalf("the /jsz reads covered %d and %d servers", len(before), len(after))
	}
	deltas := make([]uint64, len(before))
	for i := range before {
		if after[i] < before[i] {
			t.Fatalf("server %d /jsz api.errors moved backward from %d to %d", i, before[i], after[i])
		}
		deltas[i] = after[i] - before[i]
	}
	return deltas
}

func recoveryLeaderCPU(t *testing.T, cluster *testnats.Cluster, client *bus.Client) (leader, version string, cpu float64) {
	t.Helper()
	stream, err := client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream leader: %v", err)
	}
	if stream.Cluster == nil || stream.Cluster.Leader == "" {
		t.Fatalf("the recovery stream has cluster state %+v, want a leader", stream.Cluster)
	}
	member := cluster.Member(stream.Cluster.Leader)
	if member < 0 {
		t.Fatalf("the recovery stream leader %q is not one of the three test servers", stream.Cluster.Leader)
	}
	response, err := (&http.Client{Timeout: 5 * time.Second}).Get(cluster.Servers[member].MonitorURL() + "/varz")
	if err != nil {
		t.Fatalf("read the recovery leader's /varz: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("the recovery leader's /varz returned %d", response.StatusCode)
	}
	var status struct {
		CPU     *float64 `json:"cpu"`
		Version string   `json:"version"`
	}
	if err := json.NewDecoder(response.Body).Decode(&status); err != nil {
		t.Fatalf("decode the recovery leader's /varz: %v", err)
	}
	if status.CPU == nil || status.Version == "" {
		t.Fatalf("the recovery leader's /varz has cpu=%v version=%q", status.CPU, status.Version)
	}
	return stream.Cluster.Leader, status.Version, *status.CPU
}
