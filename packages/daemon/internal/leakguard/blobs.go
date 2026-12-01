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

// gitBatch is one git that answers its reader one question at a time on its standard input, each
// answer read as git writes it: cat-file --batch (blobBatch) and check-attr --stdin (diffAttrs). A
// question is written just before its answer is read, so git answers nothing the reader does not
// ask, and the batch ends with close, which stops git where the reader stopped early.
type gitBatch struct {
	// program is the git command the batch runs, args[0] of startGit: cat-file or check-attr.
	program string
	// in is git's standard input, which each question is written to, and asks the reading end of
	// it, which this process holds until git has ended (close): a write to in then never fails for
	// a git that ended first, and the read of git's answer that follows meets git's own failure.
	in, asks *os.File
	// out is git's standard output, through pipe, whose reading end close shuts.
	out  *bufio.Reader
	pipe *io.PipeReader
	// stop ends the context git runs under, and ran answers how git ended.
	stop context.CancelFunc
	ran  chan error
	// stderr is git's standard error (Guard.gitFed), which exec's copy writes while git runs and
	// close reads only once ran has answered, when git and that copy have ended.
	stderr bytes.Buffer
}

// startGit starts git args in dir as a batch, with env beyond the guard's environment, in a
// goroutine of its own, its standard output written into the batch's pipe (child.stdout).
func (g *Guard) startGit(ctx context.Context, dir string, env []string, args ...string) (*gitBatch, error) {
	asks, in, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("git %s's standard input could not be made: %w", args[0], err)
	}
	ctx, stop := context.WithCancel(ctx)
	pipe, into := io.Pipe()
	batch := &gitBatch{program: args[0], in: in, asks: asks, out: bufio.NewReader(pipe), pipe: pipe, stop: stop, ran: make(chan error, 1)}
	go func() {
		_, err := g.gitFed(ctx, child{dir: dir, env: env, stdin: asks, stdout: into, stderr: &batch.stderr}, nil, args...)
		// A read past the last thing git wrote meets git's own failure, where it failed.
		_ = into.CloseWithError(err)
		batch.ran <- err
	}()
	return batch, nil
}

// close ends the batch and answers how it ended. Where the reader stopped at an error, failed, it
// stops git and answers failed, followed on a line by what git wrote on its standard error
// (gitSaid) where failed is this batch's own wrong answer (answerError) and git wrote any. Else,
// once git, its standard input closed, has ended and what it wrote after the last answer read is
// passed over, it answers git's own failure where git failed, as its run answered it: an exit
// quotes git's standard error (Guard.gitFed), and a stop by the context's end (stoppedError) names
// the time and the bound alone. A batch never started, nil, answers failed.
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

// answerError is an answer of batch's that is not what was asked of it, which close follows with
// what git wrote on its standard error: a header of no blob (blobBatch.head), a blob cut short
// (blobBatch.cut), and check-attr's answer of another path or attribute, or one cut short.
type answerError struct {
	batch *gitBatch
	err   error
}

func (e *answerError) Error() string { return e.err.Error() }

// blobBatch is one git cat-file --batch (gitBatch), read a blob at a time as git writes it, so that
// what is held is the blob being read: one git answers a commit's hundreds of files, where a git
// apiece would be hundreds of processes. A blob the reader does not name (head) is never asked
// for, so git neither writes it nor, in a partial clone, fetches it; cat-file --batch flushes each
// answer before it reads the next id unless --buffer is given. A blob cat-file does not answer
// whole is an error, never a file read as empty.
type blobBatch struct {
	*gitBatch
	// id is the blob being read, the one head asked for, which a blob cut short is named by (cut).
	id string
	// first holds the first bytes of the blob being read (head), one buffer for every blob: each
	// reader is done with one blob's head before it reads the next.
	first [binaryHead]byte
}

// head asks for blob id and reads its header and its first binaryHead bytes, or all of it where it
// is shorter, and answers how many bytes of it are left and whether it is binary as git's diff
// tells one: a zero byte among those bytes, unless textual, asked only then, answers that the
// diff attribute of the file's path makes it text (diffAttrs.textual). The bytes are the batch's
// own, good until the next head. A header of no blob fails quoting what cat-file answered
// (answerError).
func (b *blobBatch) head(id string, textual func() (bool, error)) (rest int64, head []byte, binary bool, err error) {
	b.id = id
	if _, err := io.WriteString(b.in, id+"\n"); err != nil {
		return 0, nil, false, err
	}
	// "<id> blob <size>", and "<id> missing" for no such object.
	header, err := b.out.ReadSlice('\n')
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, bufio.ErrBufferFull) {
		return 0, nil, false, err
	}
	fields := strings.Fields(string(header))
	size := int64(-1)
	if len(fields) == 3 && fields[0] == id && fields[1] == "blob" {
		size, err = strconv.ParseInt(fields[2], 10, 64)
	}
	if err != nil || size < 0 {
		return 0, nil, false, &answerError{b.gitBatch, fmt.Errorf("git cat-file answered %q for blob %s", strings.TrimSpace(string(header)), id)}
	}
	head = b.first[:min(size, binaryHead)]
	if _, err := io.ReadFull(b.out, head); err != nil {
		return 0, nil, false, b.cut(err)
	}
	rest = size - int64(len(head))
	if bytes.IndexByte(head, 0) < 0 {
		return rest, head, false, nil
	}
	text, err := textual()
	return rest, head, !text, err
}

// text reads blob id as a text file of at most bound bytes and answers its content. A binary blob
// (head, which asks textual) it passes over, answering no content, as of a file that holds no
// line. A text blob above bound it leaves unread and answers its size, over, which the caller
// refuses the read with, naming the file in its own words; over is 0 for every other blob. The
// batch reads nothing after a blob left unread, and the caller ends it there (close).
func (b *blobBatch) text(id string, bound int64, textual func() (bool, error)) (file string, over int64, err error) {
	rest, head, binary, err := b.head(id, textual)
	if err != nil {
		return "", 0, err
	}
	if binary {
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
// unread. The line is the batch's own, good until fn returns. A binary blob (head, which asks
// textual) it passes over, handing fn no line, and a text blob above bound it leaves unread and
// answers its size, over, as text does.
func (b *blobBatch) eachLine(id string, bound int64, textual func() (bool, error), fn func(line []byte) bool) (over int64, err error) {
	rest, head, binary, err := b.head(id, textual)
	if err != nil {
		return 0, err
	}
	if binary {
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
// failed, and else the blob cut short (answerError).
func (b *blobBatch) cut(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return &answerError{b.gitBatch, fmt.Errorf("git cat-file answered blob %s cut short", b.id)}
	}
	return err
}

// diffAttrs answers for one push whether gitattributes(5)'s diff makes a path text (textual),
// through one git check-attr --stdin -z diff (gitBatch) in the push's repository, dir, started at
// the first path asked and ended with the push's read (gitBatch.close). With no --source it reads
// the work tree's .gitattributes, the index's and git's other attribute files, as git's own diff
// does. GIT_FLUSH=1 has git answer each path as it reads it, as "<path>\0diff\0<value>\0".
type diffAttrs struct {
	// gitBatch is the check-attr, nil until the first path is asked.
	*gitBatch
	g   *Guard
	ctx context.Context
	dir string
	// drivers is textual's answer for each value it has looked up, made with the check-attr.
	drivers map[string]bool
}

// textual is whether diff makes a file with a zero byte at path text, as git's diff reads it: set
// does, and any other value does where git config --type=bool --get diff.<value>.binary, run in
// dir as every git of the push is and once a value (drivers), prints false; a key the config does
// not hold leaves the file binary, and any other failure of git config, a bad bool among them,
// fails naming the key and quoting git's standard error. check-attr answers a driver named set,
// unset or unspecified as it answers diff, -diff and no attribute, so the first is read as text
// with no lookup, and a file under -diff or no attribute as text where diff.unset.binary or
// diff.unspecified.binary is false: more than git's diff reads, never less. An answer of another
// path or attribute, or one cut short, fails naming path (answerError).
func (a *diffAttrs) textual(path string) (bool, error) {
	if a.gitBatch == nil {
		var err error
		if a.gitBatch, err = a.g.startGit(a.ctx, a.dir, []string{"GIT_FLUSH=1"}, "check-attr", "--stdin", "-z", "diff"); err != nil {
			return false, err
		}
		a.drivers = map[string]bool{}
	}
	asked := path + "\x00"
	if _, err := io.WriteString(a.in, asked); err != nil {
		return false, err
	}
	// Each field keeps the zero byte that ends it, which one cut short lacks.
	var answer [3]string
	for i := range answer {
		field, err := a.out.ReadString(0)
		if err != nil && !errors.Is(err, io.EOF) {
			return false, err
		}
		answer[i] = field
	}
	value, ended := strings.CutSuffix(answer[2], "\x00")
	if answer[0] != asked || answer[1] != "diff\x00" || !ended {
		return false, &answerError{a.gitBatch, fmt.Errorf("git check-attr answered %q for the diff attribute of %s", strings.Join(answer[:], ""), shownText(path))}
	}
	if value == "set" {
		return true, nil
	}
	if text, ok := a.drivers[value]; ok {
		return text, nil
	}
	key := "diff." + value + ".binary"
	var stderr bytes.Buffer
	status, out, err := a.g.run(a.ctx, child{argv: gitArgv("config", "--type=bool", "--get", key), dir: a.dir, stderr: &stderr})
	switch {
	case err != nil:
		return false, fmt.Errorf("git config --get %s: %w", shownText(key), procgroup.Said(err, gitSaid(stderr.String())))
	case status > 1:
		return false, fmt.Errorf("git config --get %s exited %d: %s", shownText(key), status, gitSaid(stderr.String()))
	}
	a.drivers[value] = status == 0 && strings.TrimSpace(out) == "false"
	return a.drivers[value], nil
}
