//go:build catchupload

package loadrun

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// fullWayPlaces is how many of a replica's places the ways back take at most, so that receipts and pages
	// always find one.
	fullWayPlaces = plainHandlers / 2
	// fullWayKept is how long a replica keeps the numbers of a way after their last use.
	fullWayKept = time.Minute
	// fullWayNumbers is how many numbers a replica keeps for all of its sessions together, 2 MiB of them. All ways
	// lie in the newest fullNear copies, so that many and those that came meanwhile fit in.
	fullWayNumbers = 1 << 18
	// fullAnswerIn is what a request keeps back of its time, so that its answer still arrives.
	fullAnswerIn   = 500 * time.Millisecond
	fullRetryAfter = 250 * time.Millisecond
	// fullPageReads is how many copies of one page are read at a time where the replica has places free.
	fullPageReads = 8
	// fullOldSteps is how far a replica walks for a session whose place lies among the old copies, and fullOldLine how
	// long that walk stands in line for one of its places. When all sessions come back at once nearly none arrives so,
	// and each step is a read that the mailbox's leader owes the reader of old copies.
	fullOldSteps = 4
	fullOldLine  = time.Second
	// fullOldWord is how long a replica waits for the reader's word at most.
	fullOldWord = time.Second
)

// errFullNoPlace says that a walk found no free place in the time that it had.
var errFullNoPlace = errors.New("no place is free for the walk")

// errFullMoved says that the copies do not bear out the numbers that are kept.
var errFullMoved = errors.New("the kept numbers are not those of the mailbox")

// fullWay is what a replica has found on the way from a session's newest copy back to its place: the numbers
// of its copies, the newest first. A number says where to look and proves nothing: the copies prove
// themselves when a page reads them.
type fullWay struct {
	mu      sync.Mutex
	numbers []uint64
	// next is the copy that the last of numbers names as the one before it, or the newest one where there is
	// no number yet.
	next uint64
	// mailbox is the identity of the mailbox that the numbers are from.
	mailbox string
	// place is what the last request named, so the way goes on to there.
	place uint64
	walk  *fullWalk
	used  time.Time
	// all counts the numbers of every way of the replica.
	all *atomic.Int64
}

// fullWalk is one going back along a way. err is set before over is closed.
type fullWalk struct {
	over chan struct{}
	err  error
}

// aim says what a request needs: the copies from newest down to place. A walk begins at the newest copy only
// where no number is left that the session has not passed, so that it has none to jump over.
func (w *fullWay) aim(mailbox string, place, newest uint64) {
	if w.mailbox != mailbox || len(w.numbers) != 0 && w.numbers[0] <= place {
		w.forget()
	}
	if len(w.numbers) == 0 && (w.next <= place || w.walk == nil) {
		w.next = newest
	}
	w.mailbox, w.place, w.used = mailbox, place, time.Now()
}

// arrived says that the numbers reach back to place: the last of them names it, or a copy before it, so that
// the session has no copy between. A way that still goes on has not arrived, and no page begins on it.
func (w *fullWay) arrived(place uint64) bool { return w.next <= place }

// tooFar says that the rest of the way is for the reader of old copies.
func (w *fullWay) tooFar(edges fullEdges, place uint64) bool {
	return edges.old(w.next) || edges.old(place) && len(w.numbers) >= fullOldSteps
}

// left is the last copy behind place that has left a mailbox which begins with first, or 0.
func (w *fullWay) left(place, first uint64) uint64 {
	last := w.next
	if i := sort.Search(len(w.numbers), func(i int) bool { return w.numbers[i] < first }); i < len(w.numbers) {
		last = w.numbers[i]
	}
	if last <= place || last >= first {
		return 0
	}
	return last
}

// top is the session's newest copy, as far as the way or newest knows it.
func (w *fullWay) top(newest uint64) uint64 {
	if len(w.numbers) != 0 {
		newest = max(newest, w.numbers[0])
	}
	return newest
}

func (w *fullWay) keep(numbers []uint64) {
	w.all.Add(int64(len(numbers) - len(w.numbers)))
	w.numbers = numbers
}

func (w *fullWay) forget() {
	w.keep(nil)
	w.next = 0
}

// passed drops the numbers up to place, which the session has confirmed. The newest of them is the one that the last
// number left names, so a session that comes back with a lower place has its way go on from there.
func (w *fullWay) passed(place uint64) {
	w.place = max(w.place, place)
	if n := sort.Search(len(w.numbers), func(i int) bool { return w.numbers[i] <= place }); n < len(w.numbers) {
		w.next = w.numbers[n]
		w.keep(w.numbers[:n])
	}
}

// behind is the numbers behind place, the oldest first, as many as a page holds.
func (w *fullWay) behind(place uint64) []uint64 {
	n := sort.Search(len(w.numbers), func(i int) bool { return w.numbers[i] <= place })
	page := slices.Clone(w.numbers[max(0, n-plainPageMax):n])
	slices.Reverse(page)
	return page
}

// fullEdges is the first and the last number of the mailbox. A copy that lies further than near before the
// last one is for the reader of old copies; with a near of 0 none is.
type fullEdges struct{ first, last, near uint64 }

func (e fullEdges) old(number uint64) bool { return e.near != 0 && number+e.near < e.last }

// fullWays is the ways of all sessions on one replica. A way belongs to the replica and not to the request
// that began it: it goes on when the request's time is over, and the next one finds what it has found.
type fullWays struct {
	c       fullConfig
	near    uint64
	replica *plainReplica
	rows    *fullRows

	// copyAt reads one copy of a session, bounds the first and the last number of the mailbox, newest the number
	// of the session's newest copy as fan-out keeps it, and mailbox the identity of the mailbox to which fan-out
	// writes the session's copies.
	copyAt  func(ctx context.Context, sid string, number uint64) (fullCopy, error)
	bounds  func(ctx context.Context) (first, last uint64, err error)
	newest  func(ctx context.Context, request fullReadRequest) (uint64, error)
	mailbox func(ctx context.Context, session int) (string, error)
	// reader asks the reader of old copies.
	reader func(ctx context.Context, request fullOldRequest) (fullOldAnswer, error)

	walking chan struct{}

	// edgesAt is when the question was sent whose answer is known, and edgesAsked when the last one was.
	edgesMu             sync.Mutex
	edgesAt, edgesAsked time.Time
	known               fullEdges

	limit   int64
	numbers atomic.Int64

	mu    sync.Mutex
	kept  map[string]*fullWay
	swept time.Time
}

func newFullWays(c fullConfig, near uint64, replica *plainReplica, rows *fullRows) *fullWays {
	return &fullWays{c: c, near: near, replica: replica, rows: rows, walking: make(chan struct{}, fullWayPlaces), limit: fullWayNumbers, kept: map[string]*fullWay{}}
}

// of is the way of sid. It lets those go that nobody has used for fullWayKept.
func (s *fullWays) of(sid string) *fullWay {
	s.mu.Lock()
	defer s.mu.Unlock()
	if now := time.Now(); now.Sub(s.swept) >= time.Second {
		s.swept = now
		for name, w := range s.kept {
			w.mu.Lock()
			if w.walk == nil && now.Sub(w.used) >= fullWayKept {
				w.forget()
				delete(s.kept, name)
			}
			w.mu.Unlock()
		}
	}
	w := s.kept[sid]
	if w == nil {
		w = &fullWay{all: &s.numbers}
		s.kept[sid] = w
	}
	// The request asks the server before it uses the way, and meanwhile another one can sweep.
	w.mu.Lock()
	w.used = time.Now()
	w.mu.Unlock()
	return w
}

// confirmed has a receipt of sid for the copy number, which the store answered with answer, count as a use of what is
// kept for sid: a host can take longer than fullWayKept for the copies of one page. Only a receipt that has set the
// place counts, not one that was refused or came again. It names no mailbox, so the next request still compares it.
func (s *fullWays) confirmed(sid string, number uint64, answer plainReceiptAnswer) {
	if answer.Error != "" || answer.Revision == answer.BeforeRevision {
		return
	}
	s.mu.Lock()
	w := s.kept[sid]
	s.mu.Unlock()
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.used = time.Now()
	w.passed(number)
}

// makeRoom forgets the numbers that were used longest ago until the replica keeps no more than limit. Those of a way
// that goes on stay: without them it would begin anew, and two such ways could keep each other from ever ending.
func (s *fullWays) makeRoom() {
	if s.numbers.Load() <= s.limit {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for s.numbers.Load() > s.limit {
		var oldest *fullWay
		var used time.Time
		for _, w := range s.kept {
			w.mu.Lock()
			if w.walk == nil && len(w.numbers) != 0 && (oldest == nil || w.used.Before(used)) {
				oldest, used = w, w.used
			}
			w.mu.Unlock()
		}
		if oldest == nil {
			return
		}
		oldest.mu.Lock()
		if oldest.walk == nil {
			oldest.forget()
		}
		oldest.mu.Unlock()
	}
}

// edges is the first and the last number of the mailbox, at most a second old, or with fresh as they are now. While
// one request asks for them the others go on with the last ones known, for as long as an answer may take: were they to
// wait for that request, one lost answer would keep every place of the replica.
func (s *fullWays) edges(ctx context.Context, fresh bool) (fullEdges, error) {
	asked := time.Now()
	s.edgesMu.Lock()
	known, age := s.known, asked.Sub(s.edgesAt)
	awaited := s.edgesAsked.After(s.edgesAt) && asked.Sub(s.edgesAsked) < fullAnswerWithin
	if !fresh && (age <= time.Second || awaited && age <= time.Second+fullAnswerWithin) {
		s.edgesMu.Unlock()
		return known, nil
	}
	s.edgesAsked = asked
	s.edgesMu.Unlock()
	edges, err := fullAnswered(ctx, func(ctx context.Context) (fullEdges, error) {
		first, last, err := s.bounds(ctx)
		return fullEdges{first, last, s.near}, err
	})
	if err != nil {
		return fullEdges{}, err
	}
	s.edgesMu.Lock()
	defer s.edgesMu.Unlock()
	if asked.After(s.edgesAt) {
		s.known, s.edgesAt = edges, asked
	}
	return edges, nil
}

// fullWayPage is what a request gets. Old is the copy from which on the reader of old copies has to go.
type fullWayPage struct {
	texts []fullText
	gone  uint64
	old   uint64
	more  bool
	// newest is the session's newest copy as this round found it, and 0 where the round only waited.
	newest uint64
	// notYet says that the time was over before there was anything to hand out.
	notYet bool
	// wait is how long the session has to wait for its old copies, and read says that the page or the wait is the
	// reader's.
	wait time.Duration
	read bool
	// steps is how far the way came while the request waited for it, and reads the copies that it read.
	steps, reads int
}

// next is page for a session with any place. Where that lies among the old copies the reader of these is asked first,
// so that a session walks once and not with each question.
func (s *fullWays) next(ctx context.Context, request fullReadRequest, place, newest uint64) (page fullWayPage, err error) {
	if newest = max(newest, request.Reach); newest <= place {
		return page, nil
	}
	edges, err := s.edges(ctx, false)
	if err != nil {
		return page, err
	}
	old := fullOldRequest{SID: request.SID, Question: request.Question, After: place}
	speaks := true
	if edges.old(place) {
		answer, err := s.asksReader(ctx, old)
		if speaks = err == nil; speaks && !answer.Unknown {
			return s.passesOn(ctx, request, answer, newest)
		}
	}
	if page, err = s.page(ctx, request, place, newest); err != nil || page.old == 0 {
		return page, err
	}
	if speaks {
		old.Newest = page.old
		if answer, err := s.asksReader(ctx, old); err == nil && !answer.Unknown {
			handed, err := s.passesOn(ctx, request, answer, page.old)
			handed.steps, handed.reads = page.steps, page.reads
			return handed, err
		}
	}
	page.wait = fullOldLeast + rand.N(fullOldMost-fullOldLeast)
	return page, nil
}

// asksReader leaves half of the request's time for what the replica does without the reader's word.
func (s *fullWays) asksReader(ctx context.Context, old fullOldRequest) (fullOldAnswer, error) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return fullOldAnswer{}, errors.New("a request without an end")
	}
	ctx, stop := context.WithTimeout(ctx, min(fullOldWord, time.Until(deadline)/2))
	defer stop()
	return s.reader(ctx, old)
}

// passesOn is the page or the wait of the reader as the session gets it.
func (s *fullWays) passesOn(ctx context.Context, request fullReadRequest, answer fullOldAnswer, newest uint64) (page fullWayPage, err error) {
	page = fullWayPage{texts: answer.Texts, gone: answer.Gone, wait: time.Duration(answer.RetryAfter) * time.Millisecond, read: true}
	if page.wait != 0 {
		return page, nil
	}
	reached := page.gone
	if n := len(page.texts); n != 0 {
		reached = page.texts[n-1].Number
	}
	if reached >= newest {
		// Another copy can have come since the replica asked.
		last, err := s.newest(ctx, request)
		if err != nil {
			return fullWayPage{}, err
		}
		newest = max(newest, last)
	}
	page.more = reached < newest
	return page, nil
}

// page hands out the oldest copies of a session behind place, as soon as the way reaches there. newest is the
// number of its newest copy as fan-out keeps it, and can lie before the one that the request names. A page
// without a text says that the session has none left, or that it is to ask again.
func (s *fullWays) page(ctx context.Context, request fullReadRequest, place, newest uint64) (page fullWayPage, err error) {
	newest = max(newest, request.Reach)
	if newest <= place {
		return page, nil
	}
	session, err := s.c.index(request.SID)
	if err != nil {
		return page, err
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return page, errors.New("a request without an end")
	}
	until, stop := context.WithDeadline(ctx, deadline.Add(-fullAnswerIn))
	defer stop()
	w := s.of(request.SID)
	for asked := place; until.Err() == nil; {
		var round fullWayPage
		err := s.hand(ctx, until, request, session, w, place, newest, &round)
		page.steps += round.steps
		page.reads += round.reads
		page.gone = max(page.gone, round.gone)
		switch {
		case errors.Is(err, errFullMoved):
			w.mu.Lock()
			w.forget()
			w.mu.Unlock()
			place, page.gone = asked, 0
		case until.Err() != nil && err != nil:
		case err != nil || len(round.texts) != 0:
			page.texts, page.more = round.texts, round.more
			return page, err
		case round.old != 0:
			page.old = round.old
			return page, nil
		case round.more && page.gone > place:
			place, newest = page.gone, round.newest
		case round.more:
			return fullWayPage{notYet: true, steps: page.steps, reads: page.reads}, nil
		case round.newest != 0:
			return page, nil
		}
	}
	return fullWayPage{notYet: true, steps: page.steps, reads: page.reads}, nil
}

// hand fills page once, or waits until the way has gone on and leaves it empty.
func (s *fullWays) hand(ctx, until context.Context, request fullReadRequest, session int, w *fullWay, place, newest uint64, page *fullWayPage) error {
	mailbox, err := s.mailbox(until, session)
	if err != nil {
		return err
	}
	edges, err := s.edges(until, false)
	if err != nil {
		return err
	}
	w.mu.Lock()
	w.aim(mailbox, place, newest)
	gone := w.left(place, edges.first)
	from := max(place, gone)
	switch {
	case w.arrived(from):
	case w.tooFar(edges, place):
		page.old = w.top(newest)
		w.mu.Unlock()
		return nil
	default:
		walk, had := w.walk, len(w.numbers)
		if walk == nil {
			walk = &fullWalk{over: make(chan struct{})}
			w.walk = walk
			go s.goBack(request.SID, session, w, walk, edges.old(place))
		}
		w.mu.Unlock()
		over := s.wait(until, walk.over)
		w.mu.Lock()
		page.steps += max(0, len(w.numbers)-had)
		if edges.old(place) && (!over || errors.Is(walk.err, errFullNoPlace)) {
			page.old = w.top(newest)
			w.mu.Unlock()
			return nil
		}
		w.mu.Unlock()
		if over {
			return walk.err
		}
		return until.Err()
	}
	numbers := w.behind(from)
	newest = w.top(newest)
	w.mu.Unlock()

	reads := s.read(ctx, until, request.SID, numbers)
	page.reads += len(reads)
	texts, later, err := fullProven(session, from, numbers, reads)
	if err != nil {
		return err
	}
	gone = max(gone, later)
	// What proves the page has to be younger than its copies: another one can have come, and the mailbox can
	// have been restored.
	if gone != 0 {
		if edges, err = s.edges(ctx, true); err != nil {
			return err
		}
		if gone >= edges.first {
			return errFullMoved
		}
	}
	last, err := s.newest(ctx, request)
	if err != nil {
		return err
	}
	now, err := s.mailbox(ctx, session)
	if err != nil {
		return err
	}
	if now != mailbox {
		return errFullMoved
	}
	reached := gone
	if len(texts) != 0 {
		reached = texts[len(texts)-1].Number
	}
	page.newest = max(newest, last)
	page.texts, page.gone, page.more = texts, gone, reached < page.newest
	return nil
}

// wait gives the request's place back while it waits for a way, so that it keeps no receipt and no page from
// being served.
func (s *fullWays) wait(ctx context.Context, over <-chan struct{}) (ended bool) {
	s.replica.held.Add(-1)
	<-s.replica.slots
	select {
	case <-over:
		ended = true
	case <-ctx.Done():
	}
	s.replica.slots <- struct{}{}
	s.replica.held.Add(1)
	return ended
}

// goBack reads one copy after the other until the way reaches the session's place or is too far, whether or not
// somebody still waits for it. The walk to an old place leaves the line after fullOldLine.
func (s *fullWays) goBack(sid string, session int, w *fullWay, walk *fullWalk, old bool) {
	queued := time.Now()
	var leaves <-chan time.Time
	if old {
		leaves = time.After(fullOldLine)
	}
	select {
	case s.walking <- struct{}{}:
	case <-leaves:
		w.mu.Lock()
		w.walk, walk.err = nil, errFullNoPlace
		close(walk.over)
		w.mu.Unlock()
		s.rows.row("ways", sid, queued, time.Time{}, time.Now(), 0, errFullNoPlace.Error())
		return
	}
	s.replica.slots <- struct{}{}
	defer func() {
		<-s.replica.slots
		<-s.walking
	}()
	began, steps := time.Now(), 0
	for s.step(sid, session, w, walk) {
		steps++
		s.makeRoom()
	}
	why := ""
	if walk.err != nil {
		why = walk.err.Error()
	}
	s.rows.row("ways", sid, queued, began, time.Now(), steps, why)
}

// step reads the copy that is next, and ends walk where there is none to read.
func (s *fullWays) step(sid string, session int, w *fullWay, walk *fullWalk) (more bool) {
	ctx, stop := context.WithTimeout(context.Background(), 30*time.Second)
	defer stop()
	end := func(err error) bool {
		w.walk, walk.err = nil, err
		close(walk.over)
		return false
	}
	edges, err := s.edges(ctx, false)
	w.mu.Lock()
	number := w.next
	if err != nil || w.arrived(w.place) || number < edges.first || w.tooFar(edges, w.place) {
		defer w.mu.Unlock()
		return end(err)
	}
	w.mu.Unlock()

	found, err := s.copyAt(ctx, sid, number)
	if errors.Is(err, errPlainNoCopy) && !errors.Is(err, errFullAbsent) {
		// It has left the mailbox since the mailbox's first number was read.
		_, err = s.edges(ctx, true)
		w.mu.Lock()
		defer w.mu.Unlock()
		return end(err)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.used = time.Now()
	switch {
	case number != w.next:
		// The way has begun anew meanwhile.
		return true
	case errors.Is(err, errFullAbsent), errors.Is(err, errFullBeyond):
		w.forget()
	case err == nil && int(found.session) != session:
		w.forget()
		err = fmt.Errorf("copy %d is one of %s", number, s.c.name(int(found.session)))
	case err == nil && found.before >= number:
		w.forget()
		err = fmt.Errorf("copy %d names %d as the one before it", number, found.before)
	}
	// Any other error says nothing about the numbers, so the next request goes on behind them.
	if err != nil {
		return end(err)
	}
	w.keep(append(w.numbers, number))
	w.next = found.before
	return true
}

// fullRead is the answer to the read of one copy of a page. One that the time did not allow for has the
// error of the time.
type fullRead struct {
	copied fullCopy
	err    error
}

// read reads the copies with numbers until the time is over, several at a time, each in a place of the
// replica's. It takes only places that are free, so the replica never reads more copies at once than it has
// places. The first one has the whole time of the request: without it the page has nothing.
func (s *fullWays) read(ctx, until context.Context, sid string, numbers []uint64) []fullRead {
	reads := make([]fullRead, len(numbers))
	var taken atomic.Int64
	work := func() {
		for i := int(taken.Add(1)) - 1; i < len(numbers); i = int(taken.Add(1)) - 1 {
			within := until
			if i == 0 {
				within = ctx
			}
			if reads[i].err = within.Err(); reads[i].err == nil {
				reads[i].copied, reads[i].err = s.copyAt(within, sid, numbers[i])
			}
		}
	}
	var others sync.WaitGroup
	for range min(fullPageReads, len(numbers)) - 1 {
		select {
		case s.replica.slots <- struct{}{}:
			others.Go(func() {
				defer func() { <-s.replica.slots }()
				work()
			})
		default:
		}
	}
	work()
	others.Wait()
	return reads
}

// fullProven is the texts of the copies that a page read, in a row from the oldest one, as far as they
// prove that the session gets each of its copies behind place: the oldest one names place or a copy before
// it, and each later one names the copy that was handed out before it. gone is the last one of them that has
// left the mailbox. A session's rights change with time, so its copies need not have the same ones. That a
// page judges them is owed by the tests of the real service: this program judges none.
func fullProven(session int, place uint64, numbers []uint64, reads []fullRead) (texts []fullText, gone uint64, err error) {
	for i, read := range reads {
		switch {
		case errors.Is(read.err, errFullAbsent):
			return nil, 0, errFullMoved
		case errors.Is(read.err, errPlainNoCopy) && len(texts) == 0:
			gone, place = numbers[i], numbers[i]
			continue
		case read.err != nil && (len(texts) != 0 || gone != 0):
			return texts, gone, nil
		case read.err != nil:
			return nil, 0, read.err
		}
		before := read.copied.before
		if int(read.copied.session) != session || len(texts) == 0 && before > place || len(texts) != 0 && before != numbers[i-1] {
			return nil, 0, errFullMoved
		}
		text, err := fullTextOf(read.copied)
		if err != nil {
			return nil, 0, err
		}
		texts = append(texts, text)
	}
	return texts, gone, nil
}
