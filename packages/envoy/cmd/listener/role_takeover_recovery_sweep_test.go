package main

import (
	"context"
	"fmt"
	"slices"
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

func TestTakeoverClaimDrainLeavesPostHourRecordForScheduledSweep(t *testing.T) {
	claimedAt := time.Date(2026, time.December, 3, 0, 0, 0, 0, time.UTC)
	postHour := bus.StoredTakeoverRecord{
		Subject: bus.TakeoverSubject("recovery-scheduled", "ses_recovery_previous", "attempt"),
		Written: claimedAt,
		Record:  bus.TakeoverRecord{Role: "recovery-scheduled", Previous: "ses_recovery_previous", Bound: true},
	}
	underHour := postHour
	underHour.Subject = bus.TakeoverSubject("recovery-under-hour", "ses_recovery_previous", "attempt-under-hour")
	underHour.Written = claimedAt.Add(30 * time.Minute)
	underHour.Record.Role = "recovery-under-hour"
	cfg := listenerDeliveryHandlerConfig{takeoverRecovery: true, now: func() time.Time {
		return claimedAt.Add(roleKeepWindow + time.Nanosecond)
	}}
	got := claimDrainTakeoverRecords(cfg, []bus.StoredTakeoverRecord{postHour, underHour})
	if len(got) != 1 || got[0].Subject != underHour.Subject {
		t.Fatalf("the claim drain records after the first hour are %+v, want the under-hour record alone", got)
	}
	cfg.now = func() time.Time { return claimedAt.Add(roleKeepWindow - time.Nanosecond) }
	got = claimDrainTakeoverRecords(cfg, []bus.StoredTakeoverRecord{postHour, underHour})
	if len(got) != 2 {
		t.Fatalf("the claim drain records before the first hour are %+v, want both records", got)
	}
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
