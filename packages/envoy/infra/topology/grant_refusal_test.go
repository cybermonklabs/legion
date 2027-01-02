package topology

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"

	reconcile "github.com/sjawhar/envoy/internal/topology"
)

type grantRefusalClock struct {
	now   time.Time
	waits []time.Duration
}

func (c *grantRefusalClock) Now() time.Time { return c.now }

func (c *grantRefusalClock) Sleep(ctx context.Context, pause time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.waits = append(c.waits, pause)
	c.now = c.now.Add(pause)
	return nil
}

func TestTopologyZeroWaitReadRefusalStopsMomentaryRetry(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		err  error
	}{
		{"unanswered-read", &reconcile.UnansweredRead{Err: context.DeadlineExceeded}},
		{"wrapped-unanswered-read", fmt.Errorf("read stream ENVOY_MEASURE: %w", &reconcile.UnansweredRead{Err: context.DeadlineExceeded})},
		{"joined-unanswered-read", errors.Join(fmt.Errorf("read stream ENVOY_MEASURE: %w", &reconcile.UnansweredRead{Err: context.DeadlineExceeded}))},
		{"canceled-read", fmt.Errorf("read stream ENVOY_MEASURE: %w", context.Canceled)},
	} {
		t.Run(row.name, func(t *testing.T) {
			const subject = "$JS.API.STREAM.INFO.ENVOY_MEASURE"
			work, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			permission := fmt.Errorf("%w: Permissions Violation for Publish to %q", nats.ErrPermissionViolation, subject)
			cancel(permission)
			held := &attempt{work: work}
			refusedSubject, refused := held.refused()
			assert.True(t, refused)
			assert.Equal(t, subject, refusedSubject)
			partial := []reconcile.Change{{Stream: "KV_envoy_private_projects"}}
			unexpectedRetry := errors.New("apply retried after a recognized zero-wait refusal")
			var runs int
			apply := func(context.Context) ([]reconcile.Change, error) {
				runs++
				if runs > 1 {
					return nil, unexpectedRetry
				}
				return partial, requestError(work, row.err)
			}
			clk := &grantRefusalClock{now: time.Unix(0, 0).UTC()}
			var stderr bytes.Buffer
			changes, err := applyWhileMomentary(t.Context(), clk, &stderr, 0, apply)
			assert.ErrorIs(t, err, permission)
			assert.ErrorIs(t, err, nats.ErrPermissionViolation)
			assert.ErrorIs(t, err, row.err)
			assert.NotErrorIs(t, err, unexpectedRetry)
			assert.False(t, reconcile.IsMomentary(err))
			assert.Equal(t, partial, changes)
			assert.Equal(t, 1, runs)
			assert.Empty(t, clk.waits)
			assert.Empty(t, stderr.String())
		})
	}
}

func TestTopologyPlainUnansweredReadStillRetriesWithoutRefusal(t *testing.T) {
	t.Parallel()
	work, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	read := fmt.Errorf("read stream ENVOY_MEASURE: %w", &reconcile.UnansweredRead{Err: context.DeadlineExceeded})
	assert.Same(t, read, requestError(work, read))
	first := reconcile.Change{Stream: "KV_envoy_private_projects"}
	second := reconcile.Change{Stream: "ENVOY_MEASURE"}
	var runs int
	apply := func(context.Context) ([]reconcile.Change, error) {
		runs++
		if runs == 1 {
			return []reconcile.Change{first}, requestError(work, read)
		}
		return []reconcile.Change{first, second}, nil
	}
	clk := &grantRefusalClock{now: time.Unix(0, 0).UTC()}
	var stderr bytes.Buffer
	changes, err := applyWhileMomentary(t.Context(), clk, &stderr, 0, apply)
	assert.NoError(t, err)
	assert.Equal(t, []reconcile.Change{first, second}, changes)
	assert.Equal(t, 2, runs)
	assert.Equal(t, []time.Duration{time.Second}, clk.waits)
}

func TestTopologyRequestErrorPreservesCallerCancellationAndDisconnect(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		cause  error
		failed error
	}{
		{"plain-disconnect", nil, fmt.Errorf("read stream ENVOY_MEASURE: %w", nats.ErrConnectionClosed)},
		{"caller-canceled", context.Canceled, fmt.Errorf("read stream ENVOY_MEASURE: %w", context.Canceled)},
	} {
		t.Run(row.name, func(t *testing.T) {
			work, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			if row.cause != nil {
				cancel(row.cause)
			}
			held := &attempt{work: work}
			_, refused := held.refused()
			assert.False(t, refused)
			assert.Same(t, row.failed, requestError(work, row.failed))
			partial := []reconcile.Change{{Stream: "KV_envoy_private_projects"}}
			var runs int
			apply := func(context.Context) ([]reconcile.Change, error) {
				runs++
				return partial, requestError(work, row.failed)
			}
			clk := &grantRefusalClock{now: time.Unix(0, 0).UTC()}
			var stderr bytes.Buffer
			changes, err := applyWhileMomentary(t.Context(), clk, &stderr, 0, apply)
			assert.Same(t, row.failed, err)
			assert.NotErrorIs(t, err, nats.ErrPermissionViolation)
			assert.Equal(t, partial, changes)
			assert.Equal(t, 1, runs)
			assert.Empty(t, clk.waits)
			assert.Empty(t, stderr.String())
		})
	}
}

func TestTopologyRequestErrorKeepsSuccessAndExistingCauses(t *testing.T) {
	t.Parallel()
	permission := fmt.Errorf("%w: refused stream read", nats.ErrPermissionViolation)
	other := errors.New("request stopped by another cause")
	read := &reconcile.UnansweredRead{Err: context.DeadlineExceeded}
	for _, row := range []struct {
		name   string
		cause  error
		failed error
	}{
		{"success-after-refusal", permission, nil},
		{"permission-already-present", permission, errors.Join(read, permission)},
		{"unrelated-cause", other, read},
		{"live-context", nil, read},
	} {
		t.Run(row.name, func(t *testing.T) {
			work, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			if row.cause != nil {
				cancel(row.cause)
			}
			err := requestError(work, row.failed)
			if row.failed == nil {
				assert.NoError(t, err)
			} else {
				assert.Same(t, row.failed, err)
			}
		})
	}
	t.Run("non-permission-cancellation-cause", func(t *testing.T) {
		work, cancel := context.WithCancelCause(t.Context())
		defer cancel(nil)
		cancel(other)
		failed := fmt.Errorf("read stream ENVOY_MEASURE: %w", context.Canceled)
		err := requestError(work, failed)
		assert.ErrorIs(t, err, failed)
		assert.ErrorIs(t, err, other)
		assert.NotErrorIs(t, err, nats.ErrPermissionViolation)
	})
}
