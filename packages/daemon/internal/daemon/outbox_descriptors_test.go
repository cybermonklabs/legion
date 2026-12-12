package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"

	outboxkit "github.com/sjawhar/legion/daemon/internal/outbox"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestEveryEffectKindHasOneDescriptor(t *testing.T) {
	t.Parallel()
	var kinds []record.OutboxKind
	for _, lane := range record.OutboxLanes() {
		kinds = append(kinds, record.LaneKinds(lane)...)
	}
	runner := &outbox{}
	entries := runner.descriptors()
	if _, err := outboxkit.NewRegistry(kinds, outboxTransient, entries...); err != nil {
		t.Fatalf("production descriptors: %v", err)
	}
	var withoutNotice []outboxkit.Entry
	var notice outboxkit.Entry
	for _, entry := range entries {
		if entry.Kind() == record.OutboxKindNotice {
			notice = entry
		} else {
			withoutNotice = append(withoutNotice, entry)
		}
	}
	if _, err := outboxkit.NewRegistry(kinds, outboxTransient, withoutNotice...); err == nil || !errors.Is(err, outboxkit.ErrNoDescriptor) || !strings.Contains(err.Error(), string(record.OutboxKindNotice)) {
		t.Fatalf("missing notice: %v", err)
	}
	if _, err := outboxkit.NewRegistry(kinds, outboxTransient, append(entries, notice)...); err == nil || !errors.Is(err, outboxkit.ErrTwoDescriptors) || !strings.Contains(err.Error(), string(record.OutboxKindNotice)) {
		t.Fatalf("duplicate notice: %v", err)
	}
}

func permanentRefusal(row record.OutboxRow, err error) bool {
	return (&outbox{}).effectRegistry().Classify(row, err) == outboxkit.Permanent
}

func (r *outbox) notice(ctx context.Context, row record.OutboxRow, payload record.Notice) error {
	read, verdict, err := r.validateNotice(ctx, row, payload)
	if err != nil || verdict.Drop != "" {
		return err
	}
	return r.noticeEffect(ctx, row, payload, read)
}
