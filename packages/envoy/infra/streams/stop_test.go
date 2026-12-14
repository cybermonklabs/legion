package streams

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	reconcile "github.com/sjawhar/envoy/internal/topology"
)

// stop reads an error that stopped update as a failure only when the write made nothing: an
// answered error whose stream reads again as update read it before, a placement refusal (10005)
// among them, so RetryPlacement still sees it. An answered error whose stream reads otherwise
// again held the answer to a read after the write landed: the change is recorded and the stop is
// UNKNOWN. A stream that cannot be read again, and an error that is not answered, are UNKNOWN.
// Apply's errors, with nothing read again, keep their own reading.
func TestStopFailsOnlyAWriteThatMadeNothing(t *testing.T) {
	placement := fmt.Errorf("create ENVOY_NOTIFICATIONS: %w", &nats.APIError{Code: 400, ErrorCode: 10005, Description: "no suitable peers for placement"})
	afterCreate := fmt.Errorf("await the leader of ENVOY_NOTIFICATIONS after its create: %w", &nats.APIError{Code: 503, ErrorCode: 10008, Description: "JetStream system temporarily unavailable"})
	unanswered := fmt.Errorf("create ENVOY_NOTIFICATIONS: %w", context.DeadlineExceeded)
	raise := "num_replicas is 1, want 3"
	missing := reading{missing: true}
	for _, row := range []struct {
		name    string
		err     error
		again   *reread
		fails   bool
		unknown bool
		change  string
	}{
		{"a create refused, still missing", placement, &reread{before: missing, now: missing}, true, false, ""},
		{"a raise refused, still as it was", placement, &reread{before: reading{drift: raise}, now: reading{drift: raise}}, true, false, ""},
		{"a create that landed before an answered read", afterCreate, &reread{before: missing, now: reading{}}, false, true, "made"},
		{"a raise that landed before an answered read", afterCreate, &reread{before: reading{drift: raise}, now: reading{}}, false, true, "raised: " + raise},
		{"a stream gone after a raise", afterCreate, &reread{before: reading{drift: raise}, now: missing}, false, true, ""},
		{"a stream that cannot be read again", afterCreate, &reread{before: missing, unread: "STREAM.NAMES: nats: timeout"}, false, true, ""},
		{"a write that drew no answer", unanswered, nil, false, true, ""},
		{"Apply's refusal", &reconcile.Refusal{Reason: "a lower value would cut stored messages"}, nil, true, false, ""},
		{"the hub's answer to Apply", fmt.Errorf("make stream ENVOY_CI_REVISIONS: %w", &reconcile.APIError{Code: 400, ErrCode: 10005}), nil, true, false, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			var report Report
			report.stop("ENVOY_NOTIFICATIONS", row.err, row.again)
			if row.fails {
				require.Len(t, report.Failures, 1, "%v", report.Lines())
				require.True(t, errors.Is(report.Failures[0].Err, row.err), "the failure lost its error")
			} else {
				require.Empty(t, report.Failures, "a stop whose write may have landed is a failure: %v", report.Lines())
			}
			require.Equal(t, row.unknown, len(report.Unknown) == 1, "%v", report.Lines())
			if row.change == "" {
				require.Empty(t, report.Changes)
				return
			}
			require.Equal(t, []Finding{{Stream: "ENVOY_NOTIFICATIONS", What: row.change}}, report.Changes)
		})
	}
}
