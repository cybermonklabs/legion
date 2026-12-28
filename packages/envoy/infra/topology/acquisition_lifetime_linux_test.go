package topology

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testopen"
)

func acquisitionReaderCount() int {
	stack := make([]byte, 1<<20)
	n := runtime.Stack(stack, true)
	count := 0
	for _, goroutine := range bytes.Split(stack[:n], []byte("\n\n")) {
		if bytes.Contains(goroutine, []byte(".readAcquisitionFile(")) && bytes.Contains(goroutine, []byte("[IO wait")) {
			count++
		}
	}
	return count
}

func acquisitionDescriptors(t *testing.T, path string) []int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	require.NoError(t, err)
	var descriptors []int
	for _, entry := range entries {
		target, err := os.Readlink(filepath.Join("/proc/self/fd", entry.Name()))
		if err == nil && target == path {
			fd, err := strconv.Atoi(entry.Name())
			require.NoError(t, err)
			descriptors = append(descriptors, fd)
		}
	}
	return descriptors
}

func TestTopologyAcceptedSeedReaderEndsBeforeReplacement(t *testing.T) {
	for _, retry := range []bool{false, true} {
		name := "first-accepted"
		if retry {
			name = "underprivileged-retry"
		}
		t.Run(name, func(t *testing.T) {
			seed, public := testnats.User(t)
			_, server := testnats.StartNkeyUsers(t, testnats.NkeyUser{Public: public, Permissions: `{publish: {deny: ["$JS.API.STREAM.INFO.KV_envoy_listener"]}}`})
			first := testnats.StartProxy(t, server)
			second := testnats.StartProxy(t, server)
			dir := t.TempDir()
			path := filepath.Join(dir, "seed")
			valid := filepath.Join(dir, "valid")
			pipe := filepath.Join(dir, "seed.pipe")
			link := filepath.Join(dir, "next")
			require.NoError(t, os.WriteFile(path, []byte(seed), 0o600))
			require.NoError(t, os.WriteFile(valid, []byte(seed), 0o600))
			require.NoError(t, syscall.Mkfifo(pipe, 0o600))
			start := time.Unix(0, 0).UTC()
			clk := blockedOpenClock{Fake: clocktest.New(start)}
			end := start.Add(21 * time.Second)
			var stderr bytes.Buffer
			if retry {
				initial, err := admitted(testwait.Context(t), clk, first.URL()+","+second.URL(), path, nil,
					21*time.Second, end, &stderr, false)
				require.NoError(t, err)
				defer initial.close()
				_, err = initial.RequestWithContext(initial.work, "$JS.API.STREAM.INFO.KV_envoy_listener", nil)
				require.ErrorIs(t, err, context.Canceled)
				subject, refused := initial.refused()
				require.True(t, refused)
				require.Equal(t, "$JS.API.STREAM.INFO.KV_envoy_listener", subject)
				initial.close()
				_, err = pauseBeforeRetry(testwait.Context(t), clk, end)
				require.NoError(t, err)
			}
			held, err := admitted(testwait.Context(t), clk, first.URL()+","+second.URL(), path, nil,
				21*time.Second, end, &stderr, retry)
			require.NoError(t, err)
			defer held.close()
			require.Empty(t, stderr.String())
			connected := held.conn.ConnectedUrlRedacted()
			testnats.OwnConnectTimeout(t, held.conn)
			_, err = held.RequestWithContext(held.work, "$JS.API.STREAM.INFO.KV_envoy_listener", nil)
			require.ErrorIs(t, err, context.Canceled)
			subject, refused := held.refused()
			require.True(t, refused)
			require.Equal(t, "$JS.API.STREAM.INFO.KV_envoy_listener", subject)
			require.NoError(t, os.Symlink(pipe, link))
			require.NoError(t, os.Rename(link, path))
			if connected == first.URL() {
				first.Cut()
			} else {
				second.Cut()
			}
			testwait.Eventually(t, "the accepted attempt's reconnect seed read to wait on the rotated FIFO", func() bool {
				return acquisitionReaderCount() == 1 && len(acquisitionDescriptors(t, pipe)) == 1
			})
			oldDescriptor := acquisitionDescriptors(t, pipe)[0]
			held.close()
			oldEnded := acquisitionReaderCount() == 0 && len(acquisitionDescriptors(t, pipe)) == 0
			assert.True(t, oldEnded, "explicit disposal must join the accepted reconnect reader and close descriptor %d before replacement acquisition", oldDescriptor)
			if !oldEnded {
				writer, err := os.OpenFile(pipe, os.O_WRONLY|syscall.O_NONBLOCK, 0)
				require.NoError(t, err)
				_, err = writer.WriteString("invalid-released-reader\n")
				require.NoError(t, err)
				require.NoError(t, writer.Close())
				testwait.Eventually(t, "the fixture-released old reader to end", func() bool { return acquisitionReaderCount() == 0 })
				return
			}
			replacementServer := first.URL()
			if connected == first.URL() {
				replacementServer = second.URL()
			}
			type result struct {
				attempt *attempt
				err     error
			}
			returned := make(chan result, 1)
			go func() {
				attempt, err := admitted(testwait.Context(t), clk, replacementServer, path, nil,
					21*time.Second, end, io.Discard, true)
				returned <- result{attempt: attempt, err: err}
			}()
			testwait.Eventually(t, "the seeded replacement acquisition alone to own the FIFO read", func() bool {
				return acquisitionReaderCount() == 1 && len(acquisitionDescriptors(t, pipe)) == 1
			})
			writer, err := os.OpenFile(pipe, os.O_WRONLY|syscall.O_NONBLOCK, 0)
			require.NoError(t, err)
			require.NoError(t, os.Symlink(valid, link))
			require.NoError(t, os.Rename(link, path))
			_, err = writer.WriteString(seed + "\n")
			require.NoError(t, err)
			require.NoError(t, writer.Close())
			answer := testwait.Receive(t, "the one later writer to admit only the seeded replacement", returned)
			require.NoError(t, answer.err)
			require.NotNil(t, answer.attempt)
			defer answer.attempt.close()
			require.NoError(t, answer.attempt.conn.FlushWithContext(testwait.Context(t)))
			assert.Empty(t, acquisitionDescriptors(t, pipe))
			assert.Zero(t, acquisitionReaderCount())
		})
	}
}

func TestTopologyCanceledCallerStartsNoCredentialOrDial(t *testing.T) {
	for _, word := range []string{"apply", "check"} {
		for _, flag := range []string{"--token-file", "--seed-file"} {
			t.Run(word+"/"+flag, func(t *testing.T) {
				listener, err := testport.ListenLoopback()
				require.NoError(t, err)
				defer listener.Close()
				dials := make(chan int, 1)
				go func() {
					count := 0
					for {
						conn, err := listener.Accept()
						if err != nil {
							dials <- count
							return
						}
						count++
						_ = conn.Close()
					}
				}()
				seed, _ := testnats.User(t)
				path := filepath.Join(t.TempDir(), "credential")
				require.NoError(t, os.WriteFile(path, []byte(seed), 0o600))
				watch := testopen.Watch(t, path)
				ctx, cancel := context.WithCancel(testwait.Context(t))
				cancel()
				var stdout, stderr bytes.Buffer
				code := Command(ctx, []string{word, "--servers", "nats://" + listener.Addr().String(), flag, path}, &stdout, &stderr)
				assert.Equal(t, 1, code)
				assert.Contains(t, stderr.String(), context.Canceled.Error())
				assert.Empty(t, stdout.String())
				opened, err := watch.Opened()
				require.NoError(t, err)
				assert.False(t, opened, "an already-canceled Command caller must never open its credential")
				require.NoError(t, listener.Close())
				assert.Zero(t, testwait.Receive(t, "the canceled caller's dial observer to join", dials))
				control, err := os.Open(path)
				require.NoError(t, err)
				require.NoError(t, control.Close())
				opened, err = watch.Opened()
				require.NoError(t, err)
				assert.True(t, opened, "the credential watch must observe an independent control open")
			})
		}
	}
}

func TestTopologyPollableNonFIFOReaderEndsOnCancel(t *testing.T) {
	controller, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	require.NoError(t, err)
	defer controller.Close()
	raw, err := controller.SyscallConn()
	require.NoError(t, err)
	var number uint32
	var ioctlErr error
	require.NoError(t, raw.Control(func(fd uintptr) {
		unlocked := int32(0)
		_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TIOCSPTLCK, uintptr(unsafe.Pointer(&unlocked)))
		if errno != 0 {
			ioctlErr = errno
			return
		}
		_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TIOCGPTN, uintptr(unsafe.Pointer(&number)))
		if errno != 0 {
			ioctlErr = errno
		}
	}))
	require.NoError(t, ioctlErr)
	path := "/dev/pts/" + strconv.FormatUint(uint64(number), 10)
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Zero(t, info.Mode()&os.ModeNamedPipe)
	state := newAcquisition(testwait.Context(t))
	defer state.dispose()
	returned := make(chan error, 1)
	go func() {
		_, err := readAcquisitionFile(state.ctx, path)
		returned <- err
	}()
	testwait.Eventually(t, "the pollable non-FIFO credential read to block without EOF", func() bool {
		return acquisitionReaderCount() == 1 && len(acquisitionDescriptors(t, path)) == 1
	})
	state.dispose()
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case err = <-returned:
		assert.ErrorIs(t, err, context.Canceled)
		assert.Empty(t, acquisitionDescriptors(t, path), "the owned PTY descriptor must close before fixture release")
		assert.Zero(t, acquisitionReaderCount(), "the supported reader must end in-process before fixture release")
	case <-timer.C:
		t.Error("the pollable non-FIFO reader survived resource cancellation until the fixture supplied EOF")
		_, err = controller.WriteString("\x04")
		require.NoError(t, err)
		released := time.NewTimer(time.Second)
		defer released.Stop()
		select {
		case err = <-returned:
			assert.ErrorIs(t, err, context.Canceled)
		case <-released.C:
			t.Fatal("the PTY fixture's canonical EOF did not release its reader")
		}
	}
}
