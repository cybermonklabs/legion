//go:build catchupload

package loadrun

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// fullPlaces is how many copies a replica reads at once for all of its sessions, and fullPlaceIn how long a page waits
	// for the first of its places.
	fullPlaces  = plainHandlers
	fullPlaceIn = time.Second
	// fullOldWord is how long a replica waits for the reader's word, and fullQuestionIn how long a session waits for the
	// replica's.
	fullOldWord    = fullOldHolds + 2*fullOldInTime
	fullQuestionIn = 2 * fullOldWord
	// fullAnswerIn is what a request keeps back of its time, so that its answer still arrives.
	fullAnswerIn   = 500 * time.Millisecond
	fullRetryAfter = 250 * time.Millisecond
	// fullRowIn is how long after a copy the row that names it is there at the latest. Fan-out stores one a second.
	fullRowIn = 3 * time.Second
)

const (
	fullWaitsForRow     = "the row is behind"
	fullWaitsForPlace   = "no place is free"
	fullWaitsForCopy    = "a copy does not come"
	fullWaitsForMailbox = "the mailbox is another one"
	fullWaitsForReader  = "the reader says nothing"
)

// fullReaderSilent is how long a replica hears nothing from the reader before that is an alert: old mail comes to nobody.
const fullReaderSilent = 2 * time.Minute

// fullAbove is the numbers of listed above place, and whether listed reaches down to it. listed has the newest first.
func fullAbove(listed []uint64, place uint64) (above []uint64, whole bool) {
	for i, number := range listed {
		if number <= place {
			return listed[:i], true
		}
	}
	return listed, false
}

// fullEdges is the first and the last number of the mailbox. All but the newest near copies are for the reader of old
// ones; with a near of 0 none is.
type fullEdges struct{ first, last, near uint64 }

// old is the number below which the copies are old.
func (e fullEdges) old() uint64 {
	if e.near == 0 {
		return 0
	}
	return e.last - min(e.last, e.near)
}

// fullPages is the pages of one replica. It keeps nothing between two questions.
type fullPages struct {
	c       fullConfig
	near    uint64
	replica *plainReplica
	places  chan struct{}

	// copyAt reads one copy of a session, bounds the first and the last number of the mailbox, row fan-out's row of the
	// session, and mailbox the identity of the mailbox to which fan-out writes the session's copies.
	copyAt  func(ctx context.Context, sid string, number uint64) (fullCopy, error)
	bounds  func(ctx context.Context) (first, last uint64, err error)
	row     func(ctx context.Context, request fullReadRequest) (fullRowSays, error)
	mailbox func(ctx context.Context, session int) (string, error)
	// reader asks the reader of old copies.
	reader func(ctx context.Context, request fullOldRequest) (fullOldAnswer, error)
	// withheld says that a session may not read a copy. The trial's sessions may read all of theirs, so there it is nil.
	withheld func(sid string, text fullText) bool
	alert    func(what string)
	// unheard is when the first question to the reader was asked behind its last answer, and told that the alert is out.
	readerMu sync.Mutex
	unheard  time.Time
	told     bool

	// edgesAt is when the question was sent whose answer is known, and edgesAsked when the last one was.
	edgesMu             sync.Mutex
	edgesAt, edgesAsked time.Time
	known               fullEdges
}

// fullRowSays is what fan-out's row says: the numbers of the session's newest copies, the newest first, and when the newest
// one was stored. Behind the first copy of a session stands a 0.
type fullRowSays struct {
	numbers []uint64
	at      int64
}

func newFullPages(c fullConfig, near uint64, replica *plainReplica) *fullPages {
	return &fullPages{c: c, near: near, replica: replica, places: make(chan struct{}, fullPlaces)}
}

// edges is the first and the last number of the mailbox, at most a second old. While one request asks for them the
// others go on with the last ones known, for as long as an answer may take: were they to wait for that request, one lost
// answer would keep every place of the replica.
func (s *fullPages) edges(ctx context.Context) (fullEdges, error) {
	asked := time.Now()
	s.edgesMu.Lock()
	known, age := s.known, asked.Sub(s.edgesAt)
	awaited := s.edgesAsked.After(s.edgesAt) && asked.Sub(s.edgesAsked) < fullAnswerWithin
	if age <= time.Second || awaited && age <= time.Second+fullAnswerWithin {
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

// fullPage is what a request gets: copies, which more can follow, or a wait and what it is for.
type fullPage struct {
	texts []fullText
	// gone and beside are what the session has lost: each copy up to gone, and those that stand beside its chain.
	gone   uint64
	beside []uint64
	first  uint64
	more   bool
	wait   time.Duration
	why    string
	// read says that it is the word of the reader of old copies, and reads how many copies the replica read for it.
	read  bool
	reads int
}

// next is the page with which a replica answers. What the session may read is judged here and not where a copy is read,
// since it can have waited at the reader for minutes. A copy that is withheld keeps its number and the one before it,
// or the session would see a loss.
func (s *fullPages) next(ctx context.Context, request fullReadRequest, place uint64, row fullRowSays) (page fullPage, err error) {
	page, err = s.page(ctx, request, place, row)
	for i, text := range page.texts {
		if s.withheld != nil && s.withheld(request.SID, text) {
			page.texts[i] = fullText{Number: text.Number, Before: text.Before}
		}
	}
	return page, err
}

// page hands out what the session lacks next: the replica itself reads the newest copies, where the row reaches down to
// the session's place, and the reader has all others.
func (s *fullPages) page(ctx context.Context, request fullReadRequest, place uint64, row fullRowSays) (page fullPage, err error) {
	// The session can have had a live text of a copy before fan-out's row names it.
	listed := row.numbers
	behind := len(listed) == 0 || request.Reach > listed[0]
	if behind && request.Reach != 0 {
		listed = slices.Insert(slices.Clone(listed), 0, request.Reach)
	}
	above, whole := fullAbove(listed, place)
	if len(above) == 0 {
		return page, nil
	}
	session, err := s.c.index(request.SID)
	if err != nil {
		return page, err
	}
	mailbox, err := s.mailbox(ctx, session)
	if err != nil {
		return page, err
	}
	edges, err := s.edges(ctx)
	if err != nil {
		return page, err
	}
	old := fullOldRequest{SID: request.SID, Question: request.Question, After: place, Listed: above, Whole: whole, Old: edges.old(), Last: edges.last, Mailbox: mailbox, Rowed: row.at}
	var got fullFetched
	if above[len(above)-1] >= old.Old {
		got = s.fetch(ctx, request.SID, session, place, above, whole)
		old.Whole, old.Misfit = got.whole, got.misfit
	}
	switch {
	case got.noPlace:
		return fullPage{wait: fullOldWait(), why: fullWaitsForPlace}, nil
	case got.failed:
		// The reader would read everything behind the session's place for it.
		return fullPage{wait: fullOldWait(), why: fullWaitsForCopy, reads: got.reads}, nil
	case len(got.texts) != 0:
		page = fullPage{texts: got.texts, reads: got.reads}
	case behind && time.Since(got.unfit) < fullRowIn:
		return fullPage{wait: fullRetryAfter, why: fullWaitsForRow, reads: got.reads}, nil
	default:
		if edges.near != 0 {
			old.Old = edges.last - min(edges.last, edges.near/2)
		}
		page = s.asksReader(ctx, old)
		if page.wait != 0 {
			page.reads = got.reads
			return page, nil
		}
		page.reads = got.reads
	}
	now, err := s.mailbox(ctx, session)
	if err != nil {
		return fullPage{}, err
	}
	if now != mailbox {
		return fullPage{wait: fullRetryAfter, why: fullWaitsForMailbox}, nil
	}
	if page.more = page.read; page.more {
		return page, nil
	}
	reached := page.texts[len(page.texts)-1].Number
	if page.more = reached < above[0]; !page.more {
		// Another copy can have come since the row was read.
		later, err := s.row(ctx, request)
		if err != nil {
			return fullPage{}, err
		}
		page.more = len(later.numbers) != 0 && later.numbers[0] > reached
	}
	return page, nil
}

// asksReader is the page or the wait of the reader. One that says nothing has the session wait as well.
func (s *fullPages) asksReader(ctx context.Context, old fullOldRequest) (page fullPage) {
	ctx, stop := context.WithTimeout(ctx, fullOldWord)
	defer stop()
	asked := time.Now()
	var answer fullOldAnswer
	var err error
	s.aside(func() { answer, err = s.reader(ctx, old) })
	s.hears(asked, err == nil)
	if err != nil {
		return fullPage{wait: fullOldWait(), why: fullWaitsForReader, read: true}
	}
	return fullPage{texts: answer.Texts, gone: answer.Gone, first: answer.First, beside: answer.Beside, wait: time.Duration(answer.RetryAfter) * time.Millisecond, why: answer.Why, read: true}
}

// hears takes note of whether the question to the reader that was sent at asked has been answered.
func (s *fullPages) hears(asked time.Time, answered bool) {
	s.readerMu.Lock()
	defer s.readerMu.Unlock()
	switch {
	case answered:
		s.unheard, s.told = time.Time{}, false
	case s.unheard.IsZero():
		s.unheard = asked
	case !s.told && time.Since(s.unheard) >= fullReaderSilent:
		s.told = true
		s.alert(fmt.Sprintf("the reader of old copies has answered nothing since %s", s.unheard.UTC().Format(time.RFC3339)))
	}
}

// aside gives the request's place at the replica back while it waits, so that it keeps no receipt and no page from being
// served.
func (s *fullPages) aside(wait func()) {
	s.replica.held.Add(-1)
	<-s.replica.slots
	wait()
	s.replica.slots <- struct{}{}
	s.replica.held.Add(1)
}

// fullRead is the answer to the read of one copy of a page. One that the time did not allow for has the error of the
// time.
type fullRead struct {
	copied fullCopy
	err    error
}

// fullFetched is the copies that a replica has read for a page, as far as each names the one before it.
type fullFetched struct {
	texts []fullText
	reads int
	// whole says that the row reaches down to the session's place.
	whole bool
	// misfit says that the first copy does not bear the row out, and unfit when the mailbox stored it.
	misfit bool
	unfit  time.Time

	noPlace, failed bool
}

// fetch reads the oldest copies of above, a page of them at most and as many at once as there are places. Where the row
// does not reach down to the session's place, the oldest copy says whether the session has another one between, before the
// others are read.
func (s *fullPages) fetch(ctx context.Context, sid string, session int, place uint64, above []uint64, whole bool) (got fullFetched) {
	free := false
	s.aside(func() {
		select {
		case s.places <- struct{}{}:
			free = true
		case <-time.After(fullPlaceIn):
		case <-ctx.Done():
		}
	})
	if !free {
		return fullFetched{noPlace: true}
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(fullQuestionIn)
	}
	ctx, stop := context.WithDeadline(ctx, deadline.Add(-fullOldWord-fullAnswerIn))
	defer stop()
	numbers := slices.Clone(above[len(above)-min(plainPageMax, len(above)):])
	slices.Reverse(numbers)
	reads := make([]fullRead, len(numbers))
	from := 0
	if !whole {
		reads[0].copied, reads[0].err = s.copyAt(ctx, sid, numbers[0])
		if from = 1; reads[0].err != nil || reads[0].copied.before > place {
			reads = reads[:1]
		} else {
			whole = int(reads[0].copied.session) == session
		}
	}
	s.read(ctx, sid, numbers[:len(reads)], reads, from)

	got.reads, got.whole = len(reads), whole
	last := place
	for i, read := range reads {
		text, err := read.copied.text(read.err)
		stands := err == nil && int(read.copied.session) == session
		if stands && (read.copied.before == last || i == 0 && read.copied.before < last) {
			got.texts, last = append(got.texts, text), text.Number
			continue
		}
		absent := errors.Is(err, errPlainNoCopy) || errors.Is(err, errFullUnread) || errors.Is(err, errFullBeyond)
		got.failed = !whole && err != nil && !absent
		if got.misfit = i <= 1 && (absent || err == nil && (whole || !stands)); got.misfit && err == nil {
			got.unfit = time.Unix(0, read.copied.at)
		}
		break
	}
	if len(got.texts) != 0 && last != above[0] {
		// Whether the last one stands beside the chain says only the next one.
		got.texts = got.texts[:len(got.texts)-1]
	}
	return got
}

// read reads the copies with numbers from the one at from on. It has one place already and takes those that are free, and
// gives all of them back.
func (s *fullPages) read(ctx context.Context, sid string, numbers []uint64, reads []fullRead, from int) {
	var taken atomic.Int64
	taken.Store(int64(from))
	work := func() {
		defer func() { <-s.places }()
		for i := int(taken.Add(1)) - 1; i < len(numbers); i = int(taken.Add(1)) - 1 {
			if reads[i].err = ctx.Err(); reads[i].err == nil {
				reads[i].copied, reads[i].err = s.copyAt(ctx, sid, numbers[i])
			}
		}
	}
	var others sync.WaitGroup
	for range len(numbers) - from - 1 {
		select {
		case s.places <- struct{}{}:
			others.Go(work)
		default:
		}
	}
	work()
	others.Wait()
}
