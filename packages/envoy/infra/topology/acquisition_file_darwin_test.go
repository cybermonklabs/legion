//go:build darwin || ios

package topology

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestTopologyNonpollableFIFOAcquisition(t *testing.T) {
	t.Parallel()
	for _, expire := range []bool{false, true} {
		name := "late-writer"
		if expire {
			name = "no-writer-before-bound"
		}
		t.Run(name, func(t *testing.T) {
			_, server := testnats.Start(t)
			credential := rand.Text()
			path := filepath.Join(t.TempDir(), "credential.pipe")
			require.NoError(t, syscall.Mkfifo(path, 0o600))
			start := time.Unix(0, 0).UTC()
			clk := clocktest.New(start)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			readEnded := make(chan struct{})
			type result struct {
				conn *nats.Conn
				err  error
			}
			returned := make(chan result, 1)
			go func() {
				acquired, err := awaitAdmission(ctx, clk, server, "", func(ctx context.Context, _ bool) (string, error) {
					defer close(readEnded)
					return readAcquisitionToken(ctx, path)
				}, 11*time.Second, start.Add(11*time.Second), io.Discard,
					nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}), true)
				returned <- result{conn: acquired.conn, err: err}
			}()
			var answer result
			early := false
			readerOpening := func() bool {
				stack := make([]byte, 1<<20)
				n := runtime.Stack(stack, true)
				for _, goroutine := range bytes.Split(stack[:n], []byte("\n\n")) {
					if bytes.Contains(goroutine, []byte(".readAcquisitionFile(")) &&
						bytes.Contains(goroutine, []byte("os.OpenFile(")) {
						return true
					}
				}
				return false
			}
			testwait.Eventually(t, "the nonpollable FIFO acquisition to block until a writer arrives", func() bool {
				select {
				case answer = <-returned:
					early = true
					return true
				default:
					return readerOpening()
				}
			})
			if early {
				if answer.conn != nil {
					answer.conn.Close()
				}
				t.Fatalf("the FIFO acquisition returned before its late writer: %v", answer.err)
			}
			if expire {
				clk.Advance(11 * time.Second)
				answer = testwait.Receive(t, "the no-writer acquisition to return at its shared bound", returned)
				assert.Nil(t, answer.conn)
				assert.ErrorIs(t, answer.err, errAcquisitionBoundEnded)
			} else {
				clk.Advance(5 * time.Second)
			}
			writer, err := os.OpenFile(path, os.O_RDWR, 0)
			require.NoError(t, err)
			_, err = writer.WriteString(credential + "\n")
			require.NoError(t, err)
			testwait.Eventually(t, "the blocked FIFO open to observe its writer", func() bool { return !readerOpening() })
			require.NoError(t, writer.Close())
			testwait.Receive(t, "the released nonpollable FIFO read to join", readEnded)
			if !expire {
				answer = testwait.Receive(t, "the late writer's credential to be accepted", returned)
				require.NoError(t, answer.err)
				require.NotNil(t, answer.conn)
				t.Cleanup(answer.conn.Close)
				require.NoError(t, answer.conn.FlushWithContext(testwait.Context(t)))
			}
		})
	}
}
