package outbox_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/outbox"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func noticeEntry(execute func(context.Context, record.OutboxRow, record.Notice, struct{}) error) outbox.Entry {
	return outbox.Describe(outbox.Descriptor[record.Notice, struct{}]{Execute: execute})
}

func TestARegistryRefusesAKindWithNoDescriptorOrTwo(t *testing.T) {
	t.Parallel()
	entry := noticeEntry(func(context.Context, record.OutboxRow, record.Notice, struct{}) error { return nil })
	for _, tc := range []struct {
		name    string
		kinds   []record.OutboxKind
		entries []outbox.Entry
		want    error
		kind    string
	}{
		{"missing", []record.OutboxKind{record.OutboxKindNotice, record.OutboxKindControllerNotice}, []outbox.Entry{entry}, outbox.ErrNoDescriptor, string(record.OutboxKindControllerNotice)},
		{"duplicate", []record.OutboxKind{record.OutboxKindNotice}, []outbox.Entry{entry, entry}, outbox.ErrTwoDescriptors, string(record.OutboxKindNotice)},
		{"executor", []record.OutboxKind{record.OutboxKindNotice}, []outbox.Entry{noticeEntry(nil)}, outbox.ErrNoExecutor, string(record.OutboxKindNotice)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := outbox.NewRegistry(tc.kinds, nil, tc.entries...)
			if err == nil || !errors.Is(err, tc.want) || !strings.Contains(err.Error(), tc.kind) {
				t.Fatalf("got %v, want %v naming %s", err, tc.want, tc.kind)
			}
		})
	}
}

func TestADroppedRowRunsNoExecutor(t *testing.T) {
	t.Parallel()
	called := false
	entry := outbox.Describe(outbox.Descriptor[record.Notice, struct{}]{
		Validate: func(context.Context, record.OutboxRow, record.Notice) (struct{}, outbox.Verdict, error) {
			return struct{}{}, outbox.Verdict{Drop: "no longer owed"}, nil
		},
		Execute: func(context.Context, record.OutboxRow, record.Notice, struct{}) error { called = true; return nil },
	})
	registry, err := outbox.NewRegistry([]record.OutboxKind{record.OutboxKindNotice}, nil, entry)
	if err != nil {
		t.Fatal(err)
	}
	row, err := record.NewOutboxRow("TEST-1", record.Notice{Kind: "pr-blocked", Role: "architect"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	drop, err := registry.Run(context.Background(), row)
	if err != nil || drop != "no longer owed" || called {
		t.Fatalf("drop=%q err=%v executor called=%v", drop, err, called)
	}
}

func TestTheClassRuleReadsTheTransientTestItIsGiven(t *testing.T) {
	t.Parallel()
	transient := errors.New("transient")
	permanent := errors.New("permanent")
	entry := outbox.Describe(outbox.Descriptor[record.Notice, struct{}]{
		Execute: func(context.Context, record.OutboxRow, record.Notice, struct{}) error { return nil },
		Retry:   outbox.Retry{Permanent: func(err error) bool { return errors.Is(err, permanent) }},
	})
	registry, err := outbox.NewRegistry([]record.OutboxKind{record.OutboxKindNotice}, func(err error) bool { return errors.Is(err, transient) }, entry)
	if err != nil {
		t.Fatal(err)
	}
	row := record.OutboxRow{Kind: record.OutboxKindNotice}
	for _, tc := range []struct {
		err  error
		want outbox.Class
	}{
		{transient, outbox.Waiting}, {wait.Errorf("held"), outbox.Waiting}, {wait.Until(time.Now().Add(time.Minute), "held"), outbox.Waiting}, {permanent, outbox.Permanent}, {errors.New("other"), outbox.Retryable},
	} {
		if got := registry.Classify(row, tc.err); got != tc.want {
			t.Errorf("Classify(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

func TestTheGiveUpNeedsBothTheCountAndTheAge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		count             int
		age, contribution time.Duration
		want              bool
	}{
		{20, 58 * time.Minute, time.Minute, false}, {20, 59 * time.Minute, time.Minute, true}, {12, 70 * time.Minute, 5 * time.Minute, false},
	} {
		if got := outbox.GiveUpDue(tc.count, tc.age, tc.contribution); got != tc.want {
			t.Errorf("GiveUpDue(%d, %v, %v) = %v, want %v", tc.count, tc.age, tc.contribution, got, tc.want)
		}
	}
}
