package topology

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func blockingCredentialOpen(path string) (string, error) {
	file, err := os.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		return "", err
	}
	defer file.Close()
	contents, err := io.ReadAll(file)
	return string(contents), err
}

func credentialOpenBlocked() bool {
	stack := make([]byte, 1<<20)
	n := runtime.Stack(stack, true)
	for _, goroutine := range bytes.Split(stack[:n], []byte("\n\n")) {
		if bytes.Contains(goroutine, []byte(".blockingCredentialOpen(")) &&
			bytes.Contains(goroutine, []byte("os.OpenFile(")) {
			return true
		}
	}
	return false
}

type blockedOpenClock struct{ *clocktest.Fake }

func (c blockedOpenClock) Sleep(ctx context.Context, pause time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.Advance(pause)
	return nil
}

func TestTopologyRetryAcquisitionStopsWaitingForBlockedOpen(t *testing.T) {
	t.Parallel()
	credential := rand.Text()
	config := fmt.Sprintf(`authorization { users = [{user: "service", password: %q}] }`, credential)
	_, server := testnats.StartConfig(t, config, []string{"-js"}, false)
	pipe := filepath.Join(t.TempDir(), "credential.pipe")
	require.NoError(t, syscall.Mkfifo(pipe, 0o600))
	start := time.Unix(0, 0).UTC()
	clk := blockedOpenClock{Fake: clocktest.New(start)}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	var reads atomic.Int32
	readEnded := make(chan struct{})
	reader := func(context.Context, bool) (string, error) {
		if reads.Add(1) == 1 {
			return "refused", nil
		}
		defer close(readEnded)
		return blockingCredentialOpen(pipe)
	}
	type result struct {
		conn *nats.Conn
		err  error
	}
	returned := make(chan result, 1)
	var stderr bytes.Buffer
	go func() {
		acquired, err := awaitAdmission(ctx, clk, server, "", reader, 11*time.Second, start.Add(11*time.Second), &stderr,
			nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}), false)
		returned <- result{conn: acquired.conn, err: err}
	}()
	testwait.Eventually(t, "the retry credential acquisition to block in the real FIFO open", credentialOpenBlocked)
	require.Equal(t, 2, int(reads.Load()))
	require.Equal(t, start.Add(10*time.Second), clk.Now())
	clk.Advance(time.Second)
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	var answer result
	gotAnswer := false
	select {
	case answer = <-returned:
		gotAnswer = true
	case <-timer.C:
		t.Error("retry acquisition kept the command waiting after the shared bound while FIFO open was blocked")
	}
	require.NoError(t, os.WriteFile(pipe, []byte(credential), 0o600))
	testwait.Receive(t, "the fixture to release and join the kernel-blocked open", readEnded)
	if !gotAnswer {
		answer = testwait.Receive(t, "the released acquisition to return its terminal error", returned)
	}
	if answer.conn != nil {
		t.Cleanup(answer.conn.Close)
	}
	assert.Nil(t, answer.conn, "a late acquisition must provide no admitted connection")
	assert.EqualError(t, answer.err, "admission wait of 11s ended; last refusal: nats: Authorization Violation")
	assert.Equal(t, 2, int(reads.Load()), "the late result must trigger no further acquisition")
	assert.Contains(t, stderr.String(), "refused: nats: Authorization Violation")
	assert.NotContains(t, stderr.String(), credential)
}
