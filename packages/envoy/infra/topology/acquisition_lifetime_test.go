//go:build unix

package topology

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"runtime"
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

type heldRefusalLog struct {
	bytes.Buffer
	ready  chan struct{}
	resume chan struct{}
}

func (l *heldRefusalLog) Write(p []byte) (int, error) {
	close(l.ready)
	<-l.resume
	return l.Buffer.Write(p)
}

func startClusterInMemory(t *testing.T, config string) *testnats.Cluster {
	t.Helper()
	if runtime.GOOS == "linux" {
		t.Setenv("TEST_TMPDIR", "/dev/shm")
	}
	return testnats.StartClusterConfig(t, 3, config)
}

func TestTopologyRefusedRequestReturnsDuringOtherServerReconnect(t *testing.T) {
	const refusedSubject = "$JS.API.STREAM.INFO.ENVOY_MEASURE"
	token := rand.Text()
	config := fmt.Sprintf(`authorization {
  users = [
    {user: "admin", password: %q},
    {user: "service", password: %q, permissions: {publish: {deny: [%q]}}}
  ]
}
no_auth_user: "admin"
`, rand.Text(), token, refusedSubject)
	cluster := startClusterInMemory(t, config)
	first := testnats.StartProxy(t, cluster.Servers[0].URL())
	second := testnats.StartHandshakeHold(t, cluster.Servers[0].URL())
	second.Hold()
	defer second.Release()
	work, cancel := context.WithCancelCause(testwait.Context(t))
	defer cancel(nil)
	refused := make(chan error, 1)
	resume := make(chan struct{})
	defer func() {
		select {
		case <-resume:
		default:
			close(resume)
		}
	}()
	start := time.Unix(0, 0).UTC()
	clk := clocktest.New(start)
	acquired, err := awaitAdmission(work, clk, first.URL()+","+second.URL(), "",
		func(context.Context, bool) (string, error) { return token, nil }, 0, start, io.Discard,
		func(options *nats.Options) error {
			options.NoRandomize = true
			options.IgnoreDiscoveredServers = true
			options.AsyncErrorCB = func(_ *nats.Conn, _ *nats.Subscription, err error) {
				refused <- err
				<-resume
				cancel(err)
			}
			return nil
		}, false)
	require.NoError(t, err)
	conn := acquired.conn
	t.Cleanup(conn.Close)
	testnats.OwnConnectTimeout(t, conn)
	stderr := &heldRefusalLog{ready: make(chan struct{}), resume: make(chan struct{})}
	defer func() {
		select {
		case <-stderr.resume:
		default:
			close(stderr.resume)
		}
	}()
	wait := &grantWait{held: &attempt{conn: conn, owner: acquired.owner, work: work, cancel: cancel}, clock: clk, stderr: stderr}
	defer wait.close()
	type result struct {
		changes []reconcile.Change
		err     error
	}
	returned := make(chan result, 1)
	go func() {
		changes, err := wait.apply(work)
		returned <- result{changes: changes, err: err}
	}()
	violation := testwait.Receive(t, "the real topology request to receive its permissions refusal", refused)
	require.ErrorIs(t, violation, nats.ErrPermissionViolation)
	require.Contains(t, violation.Error(), refusedSubject)
	first.Cut()
	second.AwaitAttempt(t, conn, 0)
	close(resume)
	testwait.Receive(t, "the refusal callback to cancel the native request", work.Done())
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case <-stderr.ready:
		testnats.RequireLockHeld(t, conn)
	case <-timer.C:
		t.Error("the refused topology request waited for native response cleanup under the alternate-server reconnect lock")
		second.Release()
		testwait.Receive(t, "the released native request to reach terminal refusal handling", stderr.ready)
	}
	close(stderr.resume)
	answer := testwait.Receive(t, "the refused topology apply to retain its completed changes", returned)
	assert.ErrorIs(t, answer.err, nats.ErrPermissionViolation)
	assert.Equal(t, []reconcile.Change{{Stream: "KV_envoy_listener"}}, answer.changes)
	assert.Contains(t, stderr.String(), "refused: "+refusedSubject)
	assert.NotContains(t, stderr.String(), token)
	assert.Nil(t, wait.held)
	second.Release()
	testwait.Eventually(t, "the refused connection to finish asynchronous disposal", conn.IsClosed)
}
