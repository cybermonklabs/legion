package daemon

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	outboxkit "github.com/sjawhar/legion/daemon/internal/outbox"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The outbox's descriptors build a registry with one entry for every kind the outbox runs, the
// kinds of every lane (record.OutboxLanes), and nothing else. The test plants the two mistakes the
// registry refuses in the production list itself: the list less the notice's descriptor is refused
// naming notice, and the list with the notice's descriptor twice is refused naming it.
func TestEveryEffectKindHasOneDescriptor(t *testing.T) {
	t.Parallel()
	kinds := outboxKinds()
	entries := (&outbox{}).descriptors()
	if _, err := outboxkit.NewRegistry(kinds, entries...); err != nil {
		t.Fatalf("the registry of the outbox's descriptors: %v", err)
	}
	if len(entries) != len(kinds) {
		t.Fatalf("the outbox has %d descriptors for %d kinds, want one for each", len(entries), len(kinds))
	}
	var withoutNotice []outboxkit.Entry
	var notice outboxkit.Entry
	for _, entry := range entries {
		if entry.Kind() == record.OutboxKindNotice {
			notice = entry
			continue
		}
		withoutNotice = append(withoutNotice, entry)
	}
	for _, tc := range []struct {
		name    string
		entries []outboxkit.Entry
		want    error
	}{
		{"the descriptors less the notice's", withoutNotice, outboxkit.ErrNoDescriptor},
		{"the descriptors with the notice's twice", append(append([]outboxkit.Entry(nil), entries...), notice), outboxkit.ErrTwoDescriptors},
	} {
		if registry, err := outboxkit.NewRegistry(kinds, tc.entries...); registry != nil || !errors.Is(err, tc.want) || !strings.Contains(err.Error(), string(record.OutboxKindNotice)) {
			t.Errorf("%s: NewRegistry = %v, %v; want no registry and %v naming %s", tc.name, registry, err, tc.want, record.OutboxKindNotice)
		}
	}
}

// testEffects is the registry of the outbox's descriptors, whose retry rules do not depend on the
// outbox the descriptors are built on.
var testEffects = sync.OnceValue(func() *outboxkit.Registry { return (&outbox{}).effects() })

// permanentRefusal is whether the outbox finishes row refused on err rather than retrying it: the
// class its kind's descriptor gives err (outboxkit.Registry.Classify).
func permanentRefusal(row record.OutboxRow, err error) bool {
	return testEffects().Classify(row, err) == outboxkit.Permanent
}

// notice runs the notice descriptor's validator and executor on payload, as execute runs a notice
// row whose payload it is, for a test that hands the run the row and its payload apart.
func (r *outbox) notice(ctx context.Context, row record.OutboxRow, payload record.Notice) error {
	read, verdict, err := r.validateNotice(ctx, row, payload)
	if err != nil || verdict.Drop != "" {
		return err
	}
	return r.noticeEffect(ctx, row, payload, read)
}
