package stores

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

func TestAWriteOutcomeKeepsAttemptAndOperationApart(t *testing.T) {
	refused := jetstream.ErrKeyRevisionMismatch
	for _, tc := range []struct {
		name               string
		failure            error
		own, prior         bool
		attempt, operation Outcome
	}{
		{"own after refusal", refused, true, false, Unknown, Stored},
		{"own after no answer", context.DeadlineExceeded, true, false, Unknown, Stored},
		{"old or newer after no answer", context.DeadlineExceeded, false, false, Unknown, Unknown},
		{"refused without prior try", refused, false, false, NotStored, NotStored},
		{"refused after unanswered try", refused, false, true, NotStored, Unknown},
		{"unread after no answer", errors.New("no readable answer"), false, false, Unknown, Unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := writeOutcome(tc.failure, tc.own, tc.prior)
			require.Equal(t, tc.attempt, got.Attempt)
			require.Equal(t, tc.operation, got.Operation)
		})
	}
}

func TestAPublishLeavesTimeForTheLeaderReread(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, _, err := publishContext(ctx, time.Second)
	require.ErrorIs(t, err, ErrPublishTimeout)
	_, _, err = publishContext(ctx, 0)
	require.ErrorIs(t, err, ErrPublishTimeout)
	child, end, err := publishContext(ctx, time.Millisecond)
	require.NoError(t, err)
	defer end()
	outerDeadline, _ := ctx.Deadline()
	innerDeadline, _ := child.Deadline()
	require.True(t, innerDeadline.Before(outerDeadline))
}

func TestAWriteWithNoPlaceHasNotBeenSent(t *testing.T) {
	got := writeOutcome(ErrNoPlace, false, false)
	require.Equal(t, NotStored, got.Attempt)
	require.Equal(t, NotStored, got.Operation)
	got = writeOutcome(ErrNoPlace, false, true)
	require.Equal(t, NotStored, got.Attempt)
	require.Equal(t, Unknown, got.Operation)
}

func TestOnlyAFullLogProvesThatTheListWasNotStored(t *testing.T) {
	answer := func(code jetstream.ErrorCode, text string) error {
		return fmt.Errorf("publish: %w", &jetstream.APIError{Code: 503, ErrorCode: code, Description: text})
	}
	for name, row := range map[string]struct {
		failure error
		full    bool
	}{
		"no room for its bytes":          {answer(10077, "maximum bytes exceeded"), true},
		"no room for one more":           {answer(10077, "maximum messages exceeded"), true},
		"no failure":                     {nil, false},
		"no answer":                      {fmt.Errorf("publish: %w", context.DeadlineExceeded), false},
		"the disk failed":                {answer(10077, "write error"), false},
		"no text":                        {answer(10077, ""), false},
		"another refusal":                {fmt.Errorf("publish: %w: %w", answer(10071, "wrong last sequence: 9"), jetstream.ErrKeyRevisionMismatch), false},
		"the text under another code":    {answer(10023, "maximum bytes exceeded"), false},
		"the text from no server at all": {errors.New("maximum bytes exceeded"), false},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, row.full, LogFull(row.failure))
		})
	}
}

func TestOnlyTheLogsOwnRefusalOrSilenceSpeaksForTheNextEntry(t *testing.T) {
	t.Parallel()
	answer := func(code jetstream.ErrorCode) error {
		return fmt.Errorf("publish: %w", &jetstream.APIError{Code: 400, ErrorCode: code, Description: "said by the server"})
	}
	for name, row := range map[string]struct {
		failure error
		nothing bool
	}{
		"a full log":                         {answer(10077), true},
		"a log that is not there":            {answer(10059), true},
		"no answer in time":                  {fmt.Errorf("read: %w", context.DeadlineExceeded), true},
		"nobody listens":                     {fmt.Errorf("read: %w", nats.ErrNoResponders), true},
		"no leader":                          {fmt.Errorf("read: %w", bus.ErrNoLeaderAnswered), true},
		"no failure":                         {nil, false},
		"a caller that has left":             {fmt.Errorf("read: %w", context.Canceled), false},
		"fan-out does not answer":            {fmt.Errorf("%w for log: %w", ErrLossUnread, context.DeadlineExceeded), false},
		"no place here":                      {fmt.Errorf("%w: %w", ErrNoPlace, context.DeadlineExceeded), false},
		"a subject that cannot be read":      {fmt.Errorf("%w: %w", bus.ErrUnreadableSubject, context.DeadlineExceeded), false},
		"a conflict at the number":           {fmt.Errorf("publish: %w: %w", answer(10071), jetstream.ErrKeyRevisionMismatch), false},
		"an entry that is too large":         {answer(10054), false},
		"an entry that no server would take": {nats.ErrMaxPayload, false},
		"a store that is not settled":        {ErrRecoveryNotSettled, false},
		"another store":                      {bus.ErrStreamIdentityChanged, false},
		"no time left to write":              {ErrPublishTimeout, false},
		"anything else":                      {errors.New("not said by the log"), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, row.nothing, LogTakesNothing(row.failure))
		})
	}
}
