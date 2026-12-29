//go:build catchupload

package loadrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

const (
	fullOldSubject = "full.old"
	// A session whose old mail is still being fetched asks again after fullOldLeast to fullOldMost. Only these questions
	// tell a reader that starts anew who waits, so the upper end is what the death of one costs.
	fullOldLeast = 5 * time.Second
	fullOldMost  = 30 * time.Second
	// fullOldForgets is how long the reader still has a session that does not ask once its wait is over.
	fullOldForgets = 2 * time.Minute
	// fullOldHandsOut is how many copies a second the servers handed out when every session came back at once and all of
	// its copies lay ready. Where they are slower, a question whose turn has come finds the line still full and waits again.
	fullOldHandsOut = 56_000
	// fullOldInTime is half of the time for which a replica waits for the reader's word.
	fullOldInTime = 500 * time.Millisecond
)

// fullOldRequest asks the reader for the next page of SID behind After. Newest is the session's newest copy, for a
// session that the reader is to fetch for; without it the question is only whether the reader has the session.
type fullOldRequest struct {
	SID      string `json:"sid"`
	Question uint64 `json:"question"`
	After    uint64 `json:"after"`
	Newest   uint64 `json:"newest,omitempty"`
}

// fullOldAnswer is a page, or with RetryAfter a wait in milliseconds, or that the reader does not have the session.
type fullOldAnswer struct {
	Texts      []fullText `json:"texts,omitempty"`
	Gone       uint64     `json:"gone,omitempty"`
	RetryAfter int64      `json:"retry_after_ms,omitempty"`
	Unknown    bool       `json:"unknown,omitempty"`
}

// fullReader is the one program that reads the old copies for all.
type fullReader struct {
	c       fullConfig
	rows    *fullRows
	copyAt  func(ctx context.Context, sid string, number uint64) (fullCopy, error)
	mailbox func(ctx context.Context, session int) (string, error)
	stretch uint64
	every   time.Duration
	asked   chan struct{}

	mu      sync.Mutex
	waiting map[string]*fullWaiting
	pass    fullPass
	// took is how long a stretch and the pause after it take.
	took time.Duration
	held int
	// answering is the copies in answers that the server has not taken yet, and line when the last question that was
	// told to wait for its turn has it.
	answering int
	line      time.Time
}

func newFullReader(c fullConfig, rows *fullRows) *fullReader {
	every := time.Duration(float64(time.Second) / c.OldBlocks)
	return &fullReader{
		c: c, rows: rows, asked: make(chan struct{}, 1), waiting: map[string]*fullWaiting{}, pass: fullPass{back: c.OldBack}, every: every, took: every,
		stretch: uint64(fullBlockBytes / fullCopySize(fullSubject(c.name(0), fullRights("", 0)), 250, c.CopyBytes)),
	}
}

// fullWaiting is a session for which the reader has fetched copies or still does.
type fullWaiting struct {
	sid     string
	session int
	// mailbox is the identity that the mailbox had before the first of texts was read.
	mailbox string
	// texts is what the session has not confirmed, the newest first, and next the copy that the last of them names as
	// the one before it.
	texts []fullText
	next  uint64
	// have is the place that the last question named, and gone the last copy that has left the mailbox.
	have, gone uint64
	// missed says that next is in the mailbox and did not come. It is read again when the session asks.
	missed bool
	due    time.Time
}

// ready says that the reader holds every copy behind after that the mailbox still has.
func (w *fullWaiting) ready(after uint64) bool { return w.next <= max(after, w.gone) }

func (w *fullWaiting) arrived() bool { return w.ready(w.have) }

// confirm drops the texts up to after, which the session has, and answers how many. The place can lie lower than the
// last one: then the reader goes on back from the oldest text that it holds.
func (w *fullWaiting) confirm(after uint64) (dropped int) {
	w.have = after
	kept := sort.Search(len(w.texts), func(i int) bool { return w.texts[i].Number <= after })
	if dropped = len(w.texts) - kept; dropped != 0 {
		w.next = w.texts[kept].Number
		clear(w.texts[kept:])
		w.texts = w.texts[:kept]
	}
	return dropped
}

// page is the oldest texts, the oldest first.
func (w *fullWaiting) page() []fullText {
	texts := slices.Clone(w.texts[len(w.texts)-min(plainPageMax, len(w.texts)):])
	slices.Reverse(texts)
	return texts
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
	r.copyAt = func(ctx context.Context, sid string, number uint64) (fullCopy, error) {
		return fullCopyAt(ctx, nc, c, r.rows, sid, number)
	}
	r.mailbox = func(ctx context.Context, session int) (string, error) { return fullMailboxOf(ctx, nc, c, session) }
	must(nc.Subscribe(fullOldSubject, func(msg *natsgo.Msg) { go r.respond(nc, msg) }))
	must(0, nc.Flush())
	ctx, stop := context.WithCancel(context.Background())
	var reading sync.WaitGroup
	reading.Go(func() { r.serve(ctx) })
	fmt.Println(plainReady)
	_, _ = io.Copy(io.Discard, os.Stdin)
	stop()
	reading.Wait()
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
	if ctx.Err() != nil {
		r.rows.row("old-answers", request.SID, request.Question, asked, time.Time{}, request.After, 0, 0, "late")
		return
	}
	answer, said := r.answer(ctx, request)
	_ = msg.Respond(encodePlain(answer))
	if len(answer.Texts) != 0 {
		// The server has taken the answer once it has answered what was sent behind it.
		_ = nc.FlushTimeout(fullOldMost)
		r.answered(len(answer.Texts))
	}
	r.rows.row("old-answers", request.SID, request.Question, asked, time.Now(), request.After, len(answer.Texts), answer.RetryAfter, said)
}

// answer is the next page of a session behind request.After, or how long it has to wait for that. It never waits for
// a copy itself.
func (r *fullReader) answer(ctx context.Context, request fullOldRequest) (answer fullOldAnswer, said string) {
	session, err := r.c.index(request.SID)
	if err != nil {
		return fullOldAnswer{Unknown: true}, err.Error()
	}
	r.mu.Lock()
	w := r.waiting[request.SID]
	compares := w == nil && request.Newest != 0 || w != nil && (w.missed || w.ready(request.After))
	r.mu.Unlock()
	mailbox := ""
	if compares {
		// It has to be younger than the texts that go out, and older than the first one that is fetched.
		if mailbox, err = r.mailbox(ctx, session); err != nil {
			return fullOldAnswer{RetryAfter: fullOldLeast.Milliseconds()}, err.Error()
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	w = r.waiting[request.SID]
	if w != nil && compares && w.mailbox != mailbox {
		r.forget(w)
		w = nil
	}
	if w != nil {
		r.held -= w.confirm(request.After)
		w.missed = false
		if len(w.texts) == 0 && w.ready(request.After) && w.gone <= request.After {
			r.forget(w)
			w = nil
		}
	}
	if w == nil {
		if request.Newest <= request.After {
			return fullOldAnswer{Unknown: true}, "unknown"
		}
		w = &fullWaiting{sid: request.SID, session: session, mailbox: mailbox, next: request.Newest, have: request.After}
		if compares {
			r.waiting[request.SID] = w
		}
	}
	wait := func(long time.Duration, said string) (fullOldAnswer, string) {
		w.due = time.Now().Add(long)
		return fullOldAnswer{RetryAfter: long.Milliseconds()}, said
	}
	if !compares || !w.ready(request.After) {
		select {
		case r.asked <- struct{}{}:
		default:
		}
		return wait(r.fetches(w), "fetching")
	}
	answer.Texts = w.page()
	if long := r.turn(len(answer.Texts)); long != 0 {
		return wait(long, "in line")
	}
	if w.gone > request.After {
		answer.Gone = w.gone
	}
	w.due = time.Now()
	return answer, "page"
}

// fetches is how long the reader still takes for w, as far as it can know: how far back the session's copies go shows
// only when they are read, and they can end long before its place.
func (r *fullReader) fetches(w *fullWaiting) time.Duration {
	copies := max(r.pass.position, w.next) - min(w.next, max(w.have, w.gone))
	return min(max(time.Duration(copies/r.stretch+1)*r.took, fullOldLeast), fullOldMost)
}

// turn takes up an answer with copies where the server can still take it in time, and else says when its turn is.
func (r *fullReader) turn(copies int) (wait time.Duration) {
	if r.answering == 0 || r.answering+copies <= int(fullOldHandsOut*fullOldInTime.Seconds()) {
		r.answering += copies
		return 0
	}
	now := time.Now()
	if first := now.Add(fullOldInTime); r.line.Before(first) {
		r.line = first
	}
	wait = min(r.line.Sub(now), fullOldMost)
	r.line = r.line.Add(time.Duration(copies) * time.Second / fullOldHandsOut)
	return wait
}

func (r *fullReader) answered(copies int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answering -= copies
}

func (r *fullReader) forget(w *fullWaiting) {
	r.held -= len(w.texts)
	delete(r.waiting, w.sid)
}

// spare forgets the sessions with the longest way still to go while the reader holds more copies than it may. One that is
// fetched for always stays: a page is ready only at the end of a way, so without it nothing would go out any more.
func (r *fullReader) spare() {
	for r.c.OldHeld != 0 && r.held > r.c.OldHeld {
		var last *fullWaiting
		farthest, fetching := uint64(0), 0
		for _, w := range r.waiting {
			if w.arrived() {
				continue
			}
			way := w.next - max(w.have, w.gone)
			if w.missed {
				way = math.MaxUint64
			} else {
				fetching++
			}
			if len(w.texts) != 0 && way > farthest {
				farthest, last = way, w
			}
		}
		if last == nil || !last.missed && fetching < 2 {
			return
		}
		r.forget(last)
	}
}

// sweep forgets the sessions that ask no more, and counts those that still wait for a copy.
func (r *fullReader) sweep() (fetching int) {
	for _, w := range r.waiting {
		switch {
		case time.Since(w.due) > fullOldForgets:
			r.forget(w)
		case !w.arrived():
			fetching++
		}
	}
	return fetching
}

// fullPass is one way of the reader through the mailbox. It goes on at the newest copy that somebody waits
// for, and while it has read no more than back blocks it goes back for a session that asks when it has passed
// that one's newest copy: of the sessions that return at once nearly all ask after the first block. A later one
// waits for the next pass. To go back at any time would let a stream of late ones keep the first ones waiting
// without an end; so nobody waits for more than two passes and those blocks.
type fullPass struct {
	position   uint64
	read, back int
}

func (p *fullPass) next(waiting map[string]*fullWaiting) (from uint64) {
	for {
		if p.position == 0 {
			p.read = 0
		}
		behind := false
		for _, each := range waiting {
			switch {
			case each.missed || each.arrived():
			case p.position == 0 || each.next <= p.position || p.read <= p.back:
				from = max(from, each.next)
			default:
				behind = true
			}
		}
		if from != 0 {
			return from
		}
		if p.position = 0; !behind {
			return 0
		}
	}
}

// passed notes that every copy down to until is read. The position 0 is that of a pass that has not begun,
// and nobody waits for a copy before the first one.
func (p *fullPass) passed(until uint64) { p.position, p.read = max(1, until)-1, p.read+1 }

// serve goes through the mailbox from its end to its front, a stretch as long as a block at a time and with
// a pause after each. On the way it takes along each copy that somebody waits for, and since each names the
// one before it, one pass has all of them.
func (r *fullReader) serve(ctx context.Context) {
	for ctx.Err() == nil {
		r.mu.Lock()
		fetching := r.sweep()
		from := r.pass.next(r.waiting)
		r.mu.Unlock()
		if from == 0 {
			select {
			case <-ctx.Done():
			case <-r.asked:
			case <-time.After(fullOldLeast):
			}
			continue
		}
		until := uint64(1)
		if from > r.stretch {
			until = from - r.stretch
		}
		began := time.Now()
		taken := r.take(ctx, from, until)
		r.mu.Lock()
		r.pass.passed(until)
		r.spare()
		held := r.held
		r.mu.Unlock()
		r.rows.row("stretches", from, until, began, time.Now(), taken, fetching, held)
		fullSleep(ctx, max(r.every-time.Since(began), r.every/4))
		r.mu.Lock()
		r.took = (3*r.took + time.Since(began)) / 4
		r.mu.Unlock()
	}
}

// take reads every copy with a number from from down to until that somebody waits for.
func (r *fullReader) take(ctx context.Context, from, until uint64) (taken int) {
	var wanted []*fullWaiting
	r.mu.Lock()
	for _, each := range r.waiting {
		if !each.missed && !each.arrived() && each.next <= from && each.next >= until {
			wanted = append(wanted, each)
		}
	}
	r.mu.Unlock()
	work := make(chan *fullWaiting)
	var count atomic.Int64
	var readers sync.WaitGroup
	for range 8 {
		readers.Go(func() {
			for each := range work {
				for r.step(ctx, each, until, &count) {
				}
			}
		})
	}
	for _, each := range wanted {
		work <- each
	}
	close(work)
	readers.Wait()
	return int(count.Load())
}

// step reads the next copy of w where it lies in the stretch down to until.
func (r *fullReader) step(ctx context.Context, w *fullWaiting, until uint64, count *atomic.Int64) (more bool) {
	r.mu.Lock()
	number := w.next
	wanted := r.waiting[w.sid] == w && !w.missed && !w.arrived() && number >= until
	r.mu.Unlock()
	if !wanted || ctx.Err() != nil {
		return false
	}
	wait, stop := context.WithTimeout(ctx, 30*time.Second)
	found, err := r.copyAt(wait, w.sid, number)
	stop()
	var text fullText
	switch {
	case err != nil:
	case int(found.session) != w.session || found.before >= number:
		err = fmt.Errorf("%w: a copy of %s that names %d", errFullMoved, r.c.name(int(found.session)), found.before)
	default:
		text, err = fullTextOf(found)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.waiting[w.sid] != w || w.next != number {
		// A question has changed what is wanted while the copy was read.
		return true
	}
	switch {
	case err == nil:
		w.texts, w.next = append(w.texts, text), found.before
		r.held++
		count.Add(1)
		return true
	case errors.Is(err, errFullAbsent):
		w.missed = true
		return false
	case errors.Is(err, errPlainNoCopy):
		w.gone = number
		return false
	}
	r.rows.row("alerts", time.Now(), w.sid, fmt.Sprintf("old copy %d: %v", number, err))
	if errors.Is(err, errFullMoved) || errors.Is(err, errFullBeyond) {
		r.forget(w)
		return false
	}
	r.mu.Unlock()
	fullSleep(ctx, 200*time.Millisecond)
	r.mu.Lock()
	return true
}
