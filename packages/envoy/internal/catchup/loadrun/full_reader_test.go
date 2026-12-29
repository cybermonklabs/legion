//go:build catchupload

package loadrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	fullOldSubject = "full.old"
	fullOldTick    = 100 * time.Millisecond
)

// fullOldRight is the record that names the one process which may read as the reader of old copies.
type fullOldRight struct {
	Reader string `json:"reader"`
}

const fullOldRightSubject = "fan.reader"

// fullReader is the one program that reads the old copies for all.
type fullReader struct {
	c    fullConfig
	rows *fullRows
	// copyAt has the leader read one copy, and bounds is the first and the last number of the mailbox.
	copyAt func(ctx context.Context, number uint64) (fullCopy, error)
	bounds func(ctx context.Context) (first, last uint64, err error)
	// consumer reads each copy from a number on, in a mailbox that began with first before that.
	consumer interface {
		copies(ctx context.Context, from, until, reach uint64, count int) (copies []fullCopy, through uint64, err error)
		began() (first uint64)
	}
	// stops ends the program: another reader has taken its place.
	stops func()
	woken chan struct{}

	mu   sync.Mutex
	mail *fullOldMail
}

func newFullReader(c fullConfig, rows *fullRows) *fullReader {
	r := &fullReader{c: c, rows: rows, woken: make(chan struct{}, 1)}
	r.mail = newFullOldMail(c.OldHeld, uint64(c.OldAhead), uint64(c.OldNear), func(sid, what string) { rows.row("alerts", time.Now(), sid, what) })
	return r
}

// TestFullReaderProcess is the reader of old copies, and does nothing in an ordinary run.
func TestFullReaderProcess(t *testing.T) {
	name := os.Getenv("FULL_READER")
	if name == "" {
		return
	}
	c := must(fullDecode(os.Getenv("FULL_CONFIG")))
	r := newFullReader(c, newFullRows(os.Getenv("FULL_ROWS"), name))
	defer r.rows.close()
	nc := must(natsgo.Connect(os.Getenv("PLAIN_URLS"), plainOptions(name)...))
	defer nc.Close()
	r.copyAt = func(ctx context.Context, number uint64) (fullCopy, error) { return fullGetAt(ctx, nc, c, number) }
	r.bounds = func(ctx context.Context) (uint64, uint64, error) { return fullFirst(ctx, nc) }
	right := func(ctx context.Context) (bool, error) {
		var right fullOldRight
		_, err := fullRecordOf(ctx, nc, fullFanout, fullOldRightSubject, &right)
		return right.Reader == name, err
	}
	r.consumer = &fullConsumer{js: must(jetstream.New(nc)), c: c, rows: r.rows, bounds: r.bounds, right: right}
	ctx, stop := context.WithCancel(context.Background())
	asked := must(nc.Subscribe(fullOldSubject, func(msg *natsgo.Msg) { go r.respond(nc, msg) }))
	r.stops = func() {
		_ = asked.Unsubscribe()
		stop()
	}
	must(0, nc.Flush())
	var serving sync.WaitGroup
	serving.Go(func() { r.serve(ctx) })
	fmt.Println(plainReady)
	_, _ = io.Copy(io.Discard, os.Stdin)
	stop()
	serving.Wait()
}

// respond answers one question, unless its replica waits no longer.
func (r *fullReader) respond(nc *natsgo.Conn, msg *natsgo.Msg) {
	asked := time.Now()
	ctx, stop := context.WithDeadline(context.Background(), must(time.Parse(time.RFC3339Nano, msg.Header.Get(plainUntil))))
	defer stop()
	var request fullOldRequest
	if err := json.Unmarshal(msg.Data, &request); err != nil {
		r.rows.row("alerts", time.Now(), "", fmt.Sprintf("a question to the reader of old copies: %v", err))
		return
	}
	answer := r.answer(ctx, request)
	_ = msg.Respond(encodePlain(answer))
	if len(answer.Texts) != 0 {
		// The server has taken the answer once it has answered what was sent behind it.
		_ = nc.FlushTimeout(fullOldMost)
		r.answered(len(answer.Texts))
	}
	r.rows.row("old-answers", request.SID, request.Question, asked, time.Now(), request.After, len(answer.Texts), answer.RetryAfter, answer.Why)
}

// answer is the next page of a session behind request.After, or how long it has to wait for that.
func (r *fullReader) answer(ctx context.Context, request fullOldRequest) fullOldAnswer {
	session, err := r.c.index(request.SID)
	if err != nil {
		return fullOldAnswer{RetryAfter: fullOldMost.Milliseconds(), Why: err.Error()}
	}
	answer, over := make(chan fullOldAnswer, 1), false
	r.mu.Lock()
	r.mail.ask(time.Now(), session, request, func(said fullOldAnswer) {
		if over {
			r.mail.answering -= len(said.Texts)
			return
		}
		answer <- said
	})
	r.mu.Unlock()
	r.wake()
	select {
	case said := <-answer:
		return said
	case <-ctx.Done():
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	select {
	case said := <-answer:
		return said
	default:
		over = true
		return fullOldAnswer{RetryAfter: fullOldWait().Milliseconds(), Why: ctx.Err().Error()}
	}
}

func (r *fullReader) answered(copies int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.mail.answering -= copies
}

func (r *fullReader) wake() {
	select {
	case r.woken <- struct{}{}:
	default:
	}
}

// serve reads for the sessions that ask until ctx is over: on one way up, and beside it the numbers that did not come there.
func (r *fullReader) serve(ctx context.Context) {
	var beside sync.WaitGroup
	beside.Go(func() {
		for ctx.Err() == nil {
			r.mu.Lock()
			r.mail.tick(time.Now())
			r.mu.Unlock()
			fullSleep(ctx, fullOldTick)
		}
	})
	beside.Go(func() {
		for ctx.Err() == nil {
			if !r.asksLeader(ctx) {
				fullSleep(ctx, fullOldAsksIn)
			}
		}
	})
	for ctx.Err() == nil {
		if !r.goesUp(ctx) {
			select {
			case <-ctx.Done():
			case <-r.woken:
			case <-time.After(fullOldTick):
			}
		}
	}
	beside.Wait()
}

// goesUp reads what comes next on the way up, and says whether there was something.
func (r *fullReader) goesUp(ctx context.Context) bool {
	began := time.Now()
	r.mu.Lock()
	work := r.mail.work(began)
	way, held, waiting := r.mail.ways, r.mail.held, len(r.mail.sessions)
	r.mu.Unlock()
	if work.count == 0 {
		return false
	}
	copies, through, err := r.consumer.copies(ctx, work.from, work.until, work.reach, work.count)
	if errors.Is(err, errFullNoRight) {
		r.rows.row("consumer-errors", time.Now(), work.from, fullSaid(err))
		r.stops()
		return false
	}
	if err != nil {
		r.rows.row("consumer-errors", time.Now(), work.from, fullSaid(err))
	}
	reads := make([]fullOldRead, 0, len(copies))
	for _, copied := range copies {
		if text, err := copied.text(nil); err == nil {
			reads = append(reads, fullOldRead{int(copied.session), text})
		}
	}
	r.mu.Lock()
	r.mail.brought(time.Now(), work, reads, through, r.consumer.began())
	r.mu.Unlock()
	r.rows.row("stretches", work.from, through, began, time.Now(), len(copies), waiting, held, way)
	if err != nil {
		// No question ends this, or a server that makes no consumer would be asked for one as often as questions come.
		fullSleep(ctx, fullOldTick)
	}
	return true
}

// asksLeader asks for the number whose turn it is, and says whether there was one.
func (r *fullReader) asksLeader(ctx context.Context) bool {
	asked := time.Now()
	r.mu.Lock()
	w := r.mail.asksNext(asked)
	var number uint64
	if w != nil {
		number = w.asks
	}
	r.mu.Unlock()
	if w == nil {
		return false
	}
	found, text, first, err := r.look(ctx, w.session, number)
	r.rows.row("old-gets", w.sid, number, asked, time.Now(), int(found), fullSaid(err))
	r.mu.Lock()
	r.mail.answered(time.Now(), w, found, text, first)
	r.mu.Unlock()
	r.wake()
	return true
}

// look asks the leader once for the copy of session with number. Where it has none, first is the number with which the
// mailbox began after that.
func (r *fullReader) look(ctx context.Context, session int, number uint64) (found fullOldFound, text fullText, first uint64, err error) {
	ctx, stop := context.WithTimeout(ctx, fullAnswerWithin)
	defer stop()
	copied, err := r.copyAt(ctx, number)
	text, err = copied.text(err)
	switch {
	case errors.Is(err, errFullUnread), err == nil && copied.before >= number:
		return fullFoundUnread, text, 0, err
	case err == nil && int(copied.session) != session:
		return fullFoundOther, text, 0, nil
	case err == nil:
		return fullFoundCopy, text, 0, nil
	case !errors.Is(err, errPlainNoCopy):
		return fullFoundNothing, text, 0, err
	}
	first, last, failed := r.bounds(ctx)
	switch {
	case failed != nil:
		return fullFoundNothing, text, 0, failed
	case number < first:
		return fullFoundGone, text, first, nil
	case number > last:
		return fullFoundBeyond, text, first, nil
	}
	return fullFoundAbsent, text, first, nil
}

// text is the copy as a session gets it.
func (c fullCopy) text(err error) (fullText, error) {
	if err != nil {
		return fullText{}, err
	}
	text, err := fullTextOf(c)
	if err != nil {
		err = fmt.Errorf("%w: %w", errFullUnread, err)
	}
	return text, err
}

// fullSaid is what an error says, in one cell of a row.
func fullSaid(err error) string {
	if err == nil {
		return ""
	}
	return strings.ReplaceAll(err.Error(), "\t", " ")
}
