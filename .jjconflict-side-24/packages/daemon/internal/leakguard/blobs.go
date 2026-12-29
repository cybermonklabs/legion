package leakguard

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
)

const binaryHead = 8000

type gitBatch struct {
	program  string
	in, asks *os.File
	out      *bufio.Reader
	pipe     *io.PipeReader
	stop     context.CancelFunc
	ran      chan error
	stderr   batchStderr
}

type batchStderr struct {
	mu    sync.Mutex
	said  bytes.Buffer
	asked string
	pipe  *io.PipeReader
}

func (s *batchStderr) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.said.Write(p)
	if s.lackedAsked() {
		_ = s.pipe.CloseWithError(errors.New("git died for want of the object asked"))
	}
	return len(p), nil
}

func (s *batchStderr) ask(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = id
}

func (s *batchStderr) lacked() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lackedAsked()
}

func (s *batchStderr) lackedAsked() bool {
	lacked, ok := diedLacking(s.said.String())
	return ok && lacked == s.asked
}

func (s *batchStderr) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.said.String()
}

func (g *Guard) startGit(ctx context.Context, dir string, args ...string) (*gitBatch, error) {
	asks, in, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("git %s's standard input could not be made: %w", args[0], err)
	}
	ctx, stop := context.WithCancel(ctx)
	pipe, into := io.Pipe()
	batch := &gitBatch{program: args[0], in: in, asks: asks, out: bufio.NewReader(pipe), pipe: pipe, stop: stop, ran: make(chan error, 1)}
	batch.stderr.pipe = pipe
	go func() {
		_, err := g.gitFed(ctx, child{dir: dir, env: untranslated, stdin: asks, stdout: into, stderr: &batch.stderr}, nil, args...)
		_ = into.CloseWithError(err)
		batch.ran <- err
	}()
	return batch, nil
}

func (b *gitBatch) close(failed error) error {
	if b == nil {
		return failed
	}
	defer b.stop()
	_ = b.in.Close()
	if failed == nil {
		_, failed = io.Copy(io.Discard, b.out)
	} else {
		b.stop()
		_ = b.pipe.CloseWithError(failed)
	}
	ran := <-b.ran
	_ = b.asks.Close()
	if failed == nil {
		return ran
	}
	var own *answerError
	if said := gitSaid(b.stderr.String()); said != "" && errors.As(failed, &own) && own.batch == b {
		return fmt.Errorf("%w\ngit %s wrote on its standard error: %s", failed, b.program, said)
	}
	return failed
}

type answerError struct {
	batch *gitBatch
	err   error
}

func (e *answerError) Error() string { return e.err.Error() }

type blobBatch struct {
	*gitBatch
	id, kind string
	first    [binaryHead]byte
}

func (b *blobBatch) ask(id, kind string) (size int64, err error) {
	b.id, b.kind = id, kind
	b.stderr.ask(id)
	if _, err := io.WriteString(b.in, id+"\n"); err != nil {
		return 0, err
	}
	header, err := b.out.ReadSlice('\n')
	if err != nil && b.stderr.lacked() {
		header, err = []byte(id+" missing\n"), nil
	}
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, bufio.ErrBufferFull) {
		return 0, err
	}
	fields := strings.Fields(string(header))
	size = -1
	if len(fields) == 3 && fields[0] == id && fields[1] == kind {
		size, err = strconv.ParseInt(fields[2], 10, 64)
	}
	if err != nil || size < 0 {
		return 0, &answerError{b.gitBatch, fmt.Errorf("git cat-file answered %q for %s %s", strings.TrimSpace(string(header)), kind, id)}
	}
	return size, nil
}

func (b *blobBatch) head(id string) (rest int64, head []byte, zero bool, err error) {
	size, err := b.ask(id, "blob")
	if err != nil {
		return 0, nil, false, err
	}
	head = b.first[:min(size, binaryHead)]
	if _, err := io.ReadFull(b.out, head); err != nil {
		return 0, nil, false, b.cut(err)
	}
	rest = size - int64(len(head))
	return rest, head, bytes.IndexByte(head, 0) >= 0, nil
}

func (b *blobBatch) object(id, kind string) ([]byte, error) {
	size, err := b.ask(id, kind)
	if err != nil {
		return nil, err
	}
	object := make([]byte, size)
	if _, err := io.ReadFull(b.out, object); err != nil {
		return nil, b.cut(err)
	}
	return object, b.end()
}

func (b *blobBatch) text(id string, bound int64, textual bool) (file string, zero bool, over int64, err error) {
	rest, head, zero, err := b.head(id)
	if err != nil {
		return "", false, 0, err
	}
	if zero && !textual {
		return "", true, 0, b.skip(rest)
	}
	if size := int64(len(head)) + rest; size > bound {
		return "", false, size, nil
	}
	var content strings.Builder
	content.Grow(len(head) + int(rest))
	content.Write(head)
	if _, err := io.CopyN(&content, b.out, rest); err != nil {
		return "", false, 0, b.cut(err)
	}
	return content.String(), false, 0, b.end()
}

var errEnough = errors.New("no more of the blob's lines are wanted")

func (b *blobBatch) eachLine(id string, bound int64, textual bool, fn func(line []byte) bool) (zero bool, over int64, err error) {
	rest, head, zero, err := b.head(id)
	if err != nil {
		return false, 0, err
	}
	if zero && !textual {
		return true, 0, b.skip(rest)
	}
	if size := int64(len(head)) + rest; size > bound {
		return false, size, nil
	}
	left := &io.LimitedReader{R: b.out, N: rest}
	err = eachField(io.MultiReader(bytes.NewReader(head), left), '\n', func(line []byte) error {
		if !fn(lineText(line)) {
			return errEnough
		}
		return nil
	})
	if err != nil && !errors.Is(err, errEnough) {
		return false, 0, b.cut(err)
	}
	return false, 0, b.skip(left.N)
}

func (b *blobBatch) skip(rest int64) error {
	if _, err := io.CopyN(io.Discard, b.out, rest); err != nil {
		return b.cut(err)
	}
	return b.end()
}

func (b *blobBatch) end() error {
	end, err := b.out.ReadByte()
	if err == nil && end != '\n' {
		err = io.ErrUnexpectedEOF
	}
	if err != nil {
		return b.cut(err)
	}
	return nil
}

func (b *blobBatch) cut(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return &answerError{b.gitBatch, fmt.Errorf("git cat-file answered %s %s cut short", b.kind, b.id)}
	}
	return err
}
