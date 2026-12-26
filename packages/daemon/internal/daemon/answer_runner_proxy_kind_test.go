//go:build e2e

package daemon

import (
	"bytes"
	"context"
	wirebinary "encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

// runAnswerKindProxy forwards the Unix frames to the image's real runner. For the two marked
// crash questions only, it holds the upstream socket and drops a stop frame even after the
// daemon container dies. It cannot generate an exit frame; only the real runner writes those.
func runAnswerKindProxy(ctx context.Context, path, upstream string) error {
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return err
	}
	defer listener.Close()
	if err := os.Chmod(path, 0o600); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stop()
	release := filepath.Join(filepath.Dir(path), "release-crash-connections")
	var firstConnection [2]atomic.Bool
	for {
		client, err := listener.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go proxyAnswerKindConnection(ctx, client, upstream, release, &firstConnection)
	}
}

func proxyAnswerKindConnection(ctx context.Context, client *net.UnixConn, upstream, release string, firstConnection *[2]atomic.Bool) {
	defer client.Close()
	runner, err := (&net.Dialer{}).DialContext(ctx, "unix", upstream)
	if err != nil {
		return
	}
	defer runner.Close()
	stop := context.AfterFunc(ctx, func() { _ = client.Close(); _ = runner.Close() })
	defer stop()
	var held atomic.Int32
	go func() {
		defer client.Close()
		for {
			frame, err := nextAnswerKindProxyFrame(runner)
			if err != nil {
				return
			}
			if id := held.Load(); id != 0 && frame[0] == 5 { // frameExit
				fmt.Printf("G1 exit seen %d\n", id)
			}
			if _, err := client.Write(frame); err != nil && held.Load() == 0 {
				return
			}
		}
	}()
	var suffix []byte
	for {
		frame, err := nextAnswerKindProxyFrame(client)
		if err != nil {
			if id := held.Load(); id != 0 {
				fmt.Printf("G1 relay gone upstream retained %d\n", id)
				waitAnswerKindProxyRelease(ctx, release)
			}
			return
		}
		if frame[0] == 2 && held.Load() == 0 { // frameStdin, which carries the RPC prompt
			text := append(suffix, frame[5:]...)
			const first, second = "A27-crash-1", "A27-crash-2"
			switch {
			case bytes.Contains(text, []byte(first)) && firstConnection[0].CompareAndSwap(false, true):
				held.Store(1)
			case bytes.Contains(text, []byte(second)) && firstConnection[1].CompareAndSwap(false, true):
				held.Store(2)
			}
			suffix = append(suffix[:0], text[max(0, len(text)-len(first)+1):]...)
		}
		if id := held.Load(); id != 0 && frame[0] == 10 { // frameStop
			fmt.Printf("G1 stop withheld %d\n", id)
			continue
		}
		if _, err := runner.Write(frame); err != nil {
			return
		}
	}
}

func nextAnswerKindProxyFrame(src io.Reader) ([]byte, error) {
	var header [5]byte
	if _, err := io.ReadFull(src, header[:]); err != nil {
		return nil, err
	}
	size := wirebinary.BigEndian.Uint32(header[1:])
	if size > 4<<20 {
		return nil, fmt.Errorf("oversized answer runner frame: %d", size)
	}
	frame := make([]byte, len(header)+int(size))
	copy(frame, header[:])
	_, err := io.ReadFull(src, frame[len(header):])
	return frame, err
}

func waitAnswerKindProxyRelease(ctx context.Context, release string) {
	ticks := time.NewTicker(50 * time.Millisecond)
	defer ticks.Stop()
	for {
		if _, err := os.Stat(release); err == nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticks.C:
		}
	}
}
