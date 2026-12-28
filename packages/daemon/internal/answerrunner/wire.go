// Package answerrunner runs each answer's Oh My Pi in a sidecar. A relay carries the command and
// its streams over a Unix socket so the daemon can still manage it as an ordinary child process.
package answerrunner

import (
	"encoding/binary"
	"fmt"
	"io"
	"sync"
)

// frameKind is the first byte of a frame. The next four bytes give the big-endian payload size.
type frameKind byte

const (
	// frameRun carries the gob-encoded invocation. It is the first frame of a command connection.
	frameRun frameKind = iota + 1
	// frameStdin carries bytes for the child. An empty frame closes only its stdin, not the socket.
	frameStdin
	// frameStdout carries bytes from the child's stdout.
	frameStdout
	// frameStderr carries bytes from the child's stderr or a runner error.
	frameStderr
	// frameExit carries the exact child's identity and status after Wait.
	frameExit
	// framePing and framePong carry no payload. They prove readiness without starting a child.
	framePing
	framePong
	// frameStdinAck lets the relay send the next stdin frame. The runner can keep reading for a
	// disconnect even while the previous frame is blocked on the child's stdin pipe.
	frameStdinAck
	// frameStarted binds this invocation to its actual child before any output can arrive.
	frameStarted
	// frameStop asks this connection's invocation to stop, without closing the socket.
	frameStop
)

const (
	// streamChunk bounds one stream frame, so concurrent stdout and stderr can each make progress.
	streamChunk = 32 * 1024
	// maxInvocation bounds the initial command frame before the runner allocates its payload.
	maxInvocation = 4 * 1024 * 1024
)

// invocation carries the command exactly as the relay received it. Gob preserves non-UTF-8 bytes.
type invocation struct {
	ID invocationID
	// Argv is the executable path followed by the arguments, excluding the relay's own flags.
	Argv []string
	// Env replaces the runner's environment, including when it is empty.
	Env []string
	// Dir is the working directory that already exists in both containers.
	Dir string
}

type invocationID [16]byte

type childIdentity struct {
	ID         invocationID
	PID        uint32
	StartTicks uint64
}

const childIdentitySize = 16 + 4 + 8

func (child childIdentity) appendTo(dst []byte) []byte {
	dst = append(dst, child.ID[:]...)
	dst = binary.BigEndian.AppendUint32(dst, child.PID)
	return binary.BigEndian.AppendUint64(dst, child.StartTicks)
}

func decodeChild(body []byte) (childIdentity, bool) {
	if len(body) != childIdentitySize {
		return childIdentity{}, false
	}
	child := childIdentity{ID: invocationID(body[:16]), PID: binary.BigEndian.Uint32(body[16:20]), StartTicks: binary.BigEndian.Uint64(body[20:28])}
	return child, child.ID != (invocationID{}) && child.PID > 1 && child.StartTicks != 0
}

func encodeExit(child childIdentity, status byte) []byte {
	return append(child.appendTo(make([]byte, 0, childIdentitySize+1)), status)
}

func decodeExit(body []byte) (childIdentity, int, bool) {
	if len(body) != childIdentitySize+1 {
		return childIdentity{}, 0, false
	}
	child, ok := decodeChild(body[:childIdentitySize])
	return child, int(body[childIdentitySize]), ok
}

// readFrame reads one complete frame. It refuses an oversized payload and reuses body where
// possible, unless the caller passes nil to keep the returned bytes beyond its next read.
func readFrame(r io.Reader, limit uint32, body []byte) (frameKind, []byte, error) {
	var header [5]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return 0, nil, err
	}
	size := binary.BigEndian.Uint32(header[1:])
	if size > limit {
		return 0, nil, fmt.Errorf("frame payload is %d bytes, exceeding %d", size, limit)
	}
	if uint32(cap(body)) < size {
		body = make([]byte, size)
	}
	body = body[:size]
	_, err := io.ReadFull(r, body)
	return frameKind(header[0]), body, err
}

// frameWriter serializes whole frames from the runner's output streams and stdin acknowledgements.
type frameWriter struct {
	// out is the connection that receives every frame under mu.
	out io.Writer
	// mu prevents another stream from writing between a frame's header and payload.
	mu sync.Mutex
	// header is reused under mu so sending a frame need not allocate a header.
	header [5]byte
}

// send writes one header and payload without interleaving another frame.
func (w *frameWriter) send(kind frameKind, payload []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.sendLocked(kind, payload)
}

func (w *frameWriter) sendLocked(kind frameKind, payload []byte) error {
	w.header[0] = byte(kind)
	binary.BigEndian.PutUint32(w.header[1:], uint32(len(payload)))
	if _, err := w.out.Write(w.header[:]); err != nil || len(payload) == 0 {
		return err
	}
	_, err := w.out.Write(payload)
	return err
}

// stream writes bytes as consecutive frames of kind, keeping each frame at most streamChunk bytes.
func (w *frameWriter) stream(kind frameKind, p []byte) (int, error) {
	sent := 0
	for len(p) != 0 {
		n := min(len(p), streamChunk)
		if err := w.send(kind, p[:n]); err != nil {
			return sent, err
		}
		sent += n
		p = p[n:]
	}
	return sent, nil
}

// output joins one child output stream to a shared frameWriter without mixing its bytes with
// another stream's bytes.
type output struct {
	// frames sends complete frames to the relay.
	frames *frameWriter
	// kind says which destination stream the relay must write.
	kind frameKind
}

// Write sends p on the output's stream.
func (o output) Write(p []byte) (int, error) { return o.frames.stream(o.kind, p) }
