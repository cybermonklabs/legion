//go:build unix

package topology

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
)

type callbackCompletionClock struct{ *clocktest.Fake }

func (c callbackCompletionClock) Sleep(ctx context.Context, pause time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.Advance(pause)
	return nil
}

func TestTopologyTerminalCloseClassifiesQueuedPermissionsBeforeGrantDecision(t *testing.T) {
	for _, mode := range []string{"refused", "plain-close", "caller-canceled"} {
		t.Run(mode, func(t *testing.T) {
			const gateSubject = "topology.callback-gate"
			const refusedSubject = "$JS.API.STREAM.INFO.ENVOY_MEASURE"
			token := rand.Text()
			config := fmt.Sprintf(`authorization {
  users = [
    {user: "admin", password: %q},
    {user: "service", password: %q, permissions: {publish: {deny: [%q, %q]}}}
  ]
}
no_auth_user: "admin"
`, rand.Text(), token, gateSubject, refusedSubject)
			cluster := startClusterInMemory(t, config)
			first := testnats.StartProxy(t, cluster.Servers[0].URL())
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			start := time.Unix(0, 0).UTC()
			clk := callbackCompletionClock{clocktest.New(start)}
			end := start.Add(11 * time.Second)
			var credentials atomic.Int32
			readToken := func(context.Context, bool) (string, error) {
				credentials.Add(1)
				return token, nil
			}
			held, err := admitted(ctx, clk, first.URL(), "", readToken, 11*time.Second, end, io.Discard, false)
			require.NoError(t, err)
			defer held.close()
			require.NoError(t, held.conn.SetServerPool([]string{first.URL()}))
			require.Len(t, held.conn.ServerPool(), 1)
			gate := make(chan struct{})
			resume := make(chan struct{})
			release := sync.OnceFunc(func() { close(resume) })
			defer release()
			original := held.conn.ErrorHandler()
			held.conn.SetErrorHandler(func(conn *nats.Conn, sub *nats.Subscription, err error) {
				if strings.Contains(err.Error(), gateSubject) {
					close(gate)
					<-resume
					return
				}
				original(conn, sub, err)
			})
			require.NoError(t, held.conn.Publish(gateSubject, nil))
			require.NoError(t, held.conn.FlushWithContext(testwait.Context(t)))
			testwait.Receive(t, "the earlier native callback to hold callback dispatch", gate)
			var withheld *testnats.Withheld
			if mode == "plain-close" {
				withheld = first.Withhold(refusedSubject, "")
				defer withheld.Release()
			}
			var stderr bytes.Buffer
			var admissions int
			wait := &grantWait{start: noRecord, stores: declaredRows(t, "KV_envoy_listener", "ENVOY_MEASURE"), options: reconcile.Options{MakeMissing: true},
				clock: clk, bound: 11 * time.Second, end: end, stderr: &stderr,
				admit: func(ctx context.Context, bounded bool) (*attempt, error) {
					admissions++
					if admissions == 1 {
						return held, nil
					}
					return admitted(ctx, clk, cluster.Servers[0].URL(), "", readToken, 11*time.Second, end, &stderr, bounded)
				}}
			defer wait.close()
			type result struct {
				changes []reconcile.Change
				err     error
			}
			returned := make(chan result, 1)
			go func() {
				changes, err := wait.apply(ctx)
				returned <- result{changes: changes, err: err}
			}()
			if withheld != nil {
				testwait.Receive(t, "apply to reach its read after completing the first stream", withheld.Held())
			} else {
				testwait.Eventually(t, "the actual permissions refusal to queue behind the held callback", func() bool {
					err := held.conn.LastError()
					return errors.Is(err, nats.ErrPermissionViolation) && strings.Contains(err.Error(), refusedSubject)
				})
			}
			first.Cut()
			testwait.Eventually(t, "an independent disconnect to exhaust the one-server pool", held.conn.IsClosed)
			if mode == "caller-canceled" {
				cancel()
			} else {
				testwait.Quiet(t, "the grant decision before queued callbacks finish", returned, 50*time.Millisecond,
					"the native connection is closed but its ordered callback-completion event cannot run until the held earlier callback is released")
			}
			if mode == "caller-canceled" {
				answer := testwait.Receive(t, "caller cancellation to end classification without waiting for callbacks", returned)
				assert.ErrorIs(t, answer.err, context.Canceled)
				assert.NotErrorIs(t, answer.err, nats.ErrPermissionViolation)
				assert.Equal(t, []reconcile.Change{{Stream: "KV_envoy_listener"}}, answer.changes)
				assert.Equal(t, 1, admissions)
				assert.Empty(t, wait.lastSubject)
				assert.Empty(t, stderr.String())
				release()
				return
			}
			release()
			answer := testwait.Receive(t, "the closed request to classify after callback completion", returned)
			assert.Equal(t, []reconcile.Change{{Stream: "KV_envoy_listener"}}, answer.changes)
			if mode == "refused" {
				assert.ErrorIs(t, answer.err, nats.ErrPermissionViolation)
				assert.Equal(t, 2, admissions)
				assert.EqualValues(t, 2, credentials.Load())
				assert.Equal(t, refusedSubject, wait.lastSubject)
				assert.Contains(t, answer.err.Error(), "last refused subject: "+refusedSubject)
				assert.Equal(t, 2, strings.Count(stderr.String(), "refused: "+refusedSubject))
				assert.Equal(t, end, clk.Now())
			} else {
				assert.ErrorIs(t, answer.err, nats.ErrConnectionClosed)
				assert.Equal(t, 1, admissions)
				assert.EqualValues(t, 1, credentials.Load())
				assert.Empty(t, wait.lastSubject)
				assert.Empty(t, stderr.String())
			}
			assert.NotContains(t, stderr.String(), token)
		})
	}
}
