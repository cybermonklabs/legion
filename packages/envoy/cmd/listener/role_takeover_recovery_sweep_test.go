package main

import (
	"context"
	"fmt"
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
	const present, absent = "ses_recovery_scan_present", "ses_recovery_scan_absent"
	subject := contracts.LegacyAgentSubject(present)
	for i := range 1100 {
		if err := publisher.Publish(subject, []byte(fmt.Sprintf(`{"event_id":"evt_recovery_scan_%d"}`, i))); err != nil {
			t.Fatalf("publish recovery scan frame %d: %v", i, err)
		}
	}
	if err := publisher.FlushTimeout(5 * time.Second); err != nil {
		t.Fatalf("flush the recovery scan frame: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	scan, err := scanTakeoverRecoverySubjects(ctx, listenerDeliveryHandlerConfig{client: client, machineID: "gke"},
		newTakeoverRecoveryRequestBudget(), takeoverRecoveryScanNames("gke", false)[0], "stable-attempt",
		[]string{subject, contracts.LegacyAgentSubject(absent)})
	if err != nil {
		t.Fatalf("scan the former-holder subjects: %v", err)
	}
	if !scan.complete {
		t.Fatal("the stable scan did not certify its complete initial pending set")
	}
	if !scan.has(subject) || scan.has(contracts.LegacyAgentSubject(absent)) {
		t.Fatalf("the stable scan subjects are %+v, want only %s", scan.present, subject)
	}
}

func TestTakeoverClaimDrainUsesClaimTimeInsteadOfRecordRefresh(t *testing.T) {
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
func TestTakeoverRecoveryPassUsesTheClaimHourAfterTheRecordRefreshes(t *testing.T) {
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
}

func TestTakeoverRecoveryReservesBothLastSequenceRequests(t *testing.T) {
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
		if _, err := client.JS().AddConsumer(bus.Stream, &nats.ConsumerConfig{
			Name:               name,
			Durable:            name,
			DeliverPolicy:      nats.DeliverLastPerSubjectPolicy,
			AckPolicy:          nats.AckNonePolicy,
			FilterSubjects:     []string{contracts.LegacyAgentSubject("ses_recovery_metadata")},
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
			name, "second-attempt", []string{contracts.LegacyAgentSubject("ses_recovery_metadata")}); err == nil {
			t.Fatal("the scan accepted a consumer from another recovery attempt")
		}
	})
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
