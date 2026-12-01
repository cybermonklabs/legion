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

	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

// binaryHead is how much of a file git's diff reads to tell whether it is binary
// (xdiff-interface.c's FIRST_FEW_BYTES), and so how much of a blob blobBatch.head reads first.
const binaryHead = 8000

// binary is whether a file is binary as git's diff tells one with no attribute to say, from head,
// the file's first binaryHead bytes (blobBatch.head): a zero byte among them.
func binary(head []byte) bool {
	return bytes.IndexByte(head, 0) >= 0
}

// blobBatch is one git cat-file --batch over the blobs its reader names, read a blob at a time as
// git writes them, so that what is held is the blob being read and never the batch: one git
// answers a commit's hundreds of files, where a git apiece would be hundreds of processes. The
// reader names each blob as it reads it, its first binaryHead bytes first (head): its id is written
// to git's standard input just before its answer is read, so a blob the reader does not name is
// never asked for, and git neither writes it nor, in a partial clone, fetches it. cat-file --batch
// flushes its answer to each id before it reads the next unless --buffer is given, which is git's
// documented interactive use. A blob cat-file does not answer whole is an error, never a file read
// as empty, and the batch ends with close, which stops git where the reader stopped early.
type blobBatch struct {
	// in is git's standard input, which head writes each id to, and asks the reading end of it,
	// which this process holds until git has ended (close): a write to in then never fails for a
	// git that ended first, and the read of git's answer that follows meets git's own failure.
	in, asks *os.File
	// out is git's standard output, through pipe, whose reading end close shuts.
	out  *bufio.Reader
	pipe *io.PipeReader
	// stop ends the context git runs under, and ran answers how git ended.
	stop context.CancelFunc
	ran  chan error
	// id is the blob being read, the one head asked for, which a blob cut short is named by (cut).
	id string
	// first holds the first bytes of the blob being read (head), one buffer for every blob: each
	// reader is done with one blob's head before it reads the next.
	first [binaryHead]byte
}

// readBlobs starts the batch, read in dir. git runs in a goroutine of its own, its standard output
// written into the batch's pipe as git writes it (child.stdout).
func (g *Guard) readBlobs(ctx context.Context, dir string) (*blobBatch, error) {
	asks, in, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("git cat-file's standard input could not be made: %w", err)
	}
	ctx, stop := context.WithCancel(ctx)
	pipe, into := io.Pipe()
	batch := &blobBatch{in: in, asks: asks, out: bufio.NewReader(pipe), pipe: pipe, stop: stop, ran: make(chan error, 1)}
	go func() {
		var stderr strings.Builder
		status, _, err := g.run(ctx, child{
			argv:   gitArgv("cat-file", "--batch"),
			dir:    dir,
			stdin:  asks,
			stdout: into,
			stderr: &stderr,
		})
		switch {
		case err != nil:
			err = procgroup.Said(err, gitSaid(stderr.String()))
		case status != 0:
			err = fmt.Errorf("git cat-file exited %d: %s", status, gitSaid(stderr.String()))
		}
		// A read past the last thing git wrote meets git's own failure, where it failed.
		_ = into.CloseWithError(err)
		batch.ran <- err
	}()
	return batch, nil
}

// head asks for blob id and reads its header and its first binaryHead bytes, or all of it where it
// is shorter, which say whether it is binary (binary), and answers how many bytes of it are left.
// The bytes are the batch's own, good until the next head.
func (b *blobBatch) head(id string) (rest int64, head []byte, err error) {
	b.id = id
	if _, err := io.WriteString(b.in, id+"\n"); err != nil {
		return 0, nil, err
	}
	// "<id> blob <size>", and "<id> missing" for no such object.
	header, err := b.out.ReadSlice('\n')
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, bufio.ErrBufferFull) {
		return 0, nil, err
	}
	fields := strings.Fields(string(header))
	if len(fields) != 3 || fields[0] != id || fields[1] != "blob" {
		return 0, nil, fmt.Errorf("git cat-file read no blob %s", id)
	}
	size, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil || size < 0 {
		return 0, nil, fmt.Errorf("git cat-file read no blob %s", id)
	}
	head = b.first[:min(size, binaryHead)]
	if _, err := io.ReadFull(b.out, head); err != nil {
		return 0, nil, b.cut(err)
	}
	return size - int64(len(head)), head, nil
}

// text reads blob id as a text file of at most bound bytes and answers its content. A binary blob
// (binary) it passes over, answering no content, as of a file that holds no line. A text blob above
// bound it leaves unread and answers its size, over, which the caller refuses the read with, naming
// the file in its own words; over is 0 for every other blob. The batch reads nothing after a blob
// left unread, and the caller ends it there (close).
func (b *blobBatch) text(id string, bound int64) (file string, over int64, err error) {
	rest, head, err := b.head(id)
	if err != nil {
		return "", 0, err
	}
	if binary(head) {
		return "", 0, b.skip(rest)
	}
	if size := int64(len(head)) + rest; size > bound {
		return "", size, nil
	}
	var content strings.Builder
	content.Grow(len(head) + int(rest))
	content.Write(head)
	if _, err := io.CopyN(&content, b.out, rest); err != nil {
		return "", 0, b.cut(err)
	}
	return content.String(), 0, b.end()
}

// errEnough stops a read of a blob's lines whose reader wants no more of them (blobBatch.eachLine).
var errEnough = errors.New("no more of the blob's lines are wanted")

// eachLine reads blob id as text does, a text file of at most bound bytes, without holding it
// whole: it hands fn each line of it as git writes it, one line held at a time (eachField), with
// its line ending off (lineText), until fn answers false, and passes over the rest of the blob
// unread. The line is the batch's own, good until fn returns. A binary blob it passes over, handing
// fn no line, and a text blob above bound it leaves unread and answers its size, over, as text
// does.
func (b *blobBatch) eachLine(id string, bound int64, fn func(line []byte) bool) (over int64, err error) {
	rest, head, err := b.head(id)
	if err != nil {
		return 0, err
	}
	if binary(head) {
		return 0, b.skip(rest)
	}
	if size := int64(len(head)) + rest; size > bound {
		return size, nil
	}
	left := &io.LimitedReader{R: b.out, N: rest}
	err = eachField(io.MultiReader(bytes.NewReader(head), left), '\n', func(line []byte) error {
		if !fn(lineText(line)) {
			return errEnough
		}
		return nil
	})
	if err != nil && !errors.Is(err, errEnough) {
		return 0, b.cut(err)
	}
	// What eachField read ahead of the line it stopped at is gone with it, so left holds just what
	// git has still to write of the blob; where git's output ended early, skip finds it cut short.
	return 0, b.skip(left.N)
}

// skip passes over the rest of the blob head read, rest bytes of it, unread.
func (b *blobBatch) skip(rest int64) error {
	if _, err := io.CopyN(io.Discard, b.out, rest); err != nil {
		return b.cut(err)
	}
	return b.end()
}

// end reads the newline git writes after each blob's content, which is where its size says the
// content ends.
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

// cut is the error of a blob whose content git did not write whole: git's own failure where git
// failed, and else the blob cut short.
func (b *blobBatch) cut(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("git cat-file answered blob %s cut short", b.id)
	}
	return err
}

// close ends the batch and answers how it ended: with failed, the error the reader stopped at,
// where it stopped at one, after it stops git; and else with git's own failure, where git failed,
// once git, its standard input closed, has ended and what it wrote after the last blob read is
// passed over.
func (b *blobBatch) close(failed error) error {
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
	return failed
}
