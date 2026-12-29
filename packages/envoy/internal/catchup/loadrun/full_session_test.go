//go:build catchupload

package loadrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// fullSession is one session with its library. It takes a live text only behind the copy that it has: each
// names the one before it, and where that is another one it reads what is missing first. Its handling of a
// copy ends with the answer on the receipt, for which its reading does not wait.
type fullSession struct {
	run   *fullRun
	index int
	name  string
	nc    *natsgo.Conn
	live  chan fullText
	wake  chan string
	stop  context.CancelFunc
	done  chan struct{}
	// returned is when the session began to ask.
	returned time.Time
	// had has the first moment at which the session had every copy that was there, and caught the one at which the
	// receipts of all of these were answered as well.
	had, caught chan time.Time

	// handed is what the session has got and not confirmed yet, and owes says that there is something in it.
	handedMu sync.Mutex
	handed   []fullHanded
	owes     chan struct{}

	// have is the copy up to which the session has all, and known says that it knows its place. reach is the newest
	// copy of which it had a live text: it names it when it reads, since fan-out's number is stored about a second after
	// the copy.
	have, reach uint64
	// confirmed is the stored place that the session came with, and then the last copy whose receipt was answered.
	// It can lie behind have: a session is let go before an answer came, or was told of copies that it has lost.
	confirmed uint64
	known     bool
	questions uint64
	// stopsIn is how many pages of the reader the program still gets before it stops and starts again. Until then its agent
	// is idle and handles none of what came. handedMu guards idle.
	stopsIn int
	idle    bool
	rights  string
}

// fullHanded is texts that came together, without their bodies, or with none of them the end of a read that found no
// more.
type fullHanded struct {
	texts []fullText
	how   string
	got   time.Time
}

// fullOdd is what no sound run has.
type fullOdd struct {
	repeated, unchained, unknown, overrun atomic.Uint64
}

func (r *fullRun) connect(index int) (*fullSession, error) {
	name := r.c.name(index)
	s := &fullSession{run: r, index: index, name: name, live: make(chan fullText, 2048), wake: make(chan string, 1), done: make(chan struct{}), had: make(chan time.Time, 1), caught: make(chan time.Time, 1)}
	var err error
	for {
		s.nc, err = natsgo.Connect(r.cluster.urls(), append(plainOptions(name), natsgo.ReconnectHandler(func(*natsgo.Conn) { s.signal("reconnect") }))...)
		if err == nil || r.ctx.Err() != nil {
			break
		}
		r.connectRetries.Add(1)
		time.Sleep(time.Duration(200+rand.IntN(400)) * time.Millisecond)
	}
	if err != nil {
		return nil, err
	}
	if r.c.StopEarly && index < fullStopping {
		s.stopsIn, s.idle = 2, true
	}
	ctx, stop := context.WithCancel(r.ctx)
	s.stop = stop
	if _, err := s.nc.Subscribe(fullLivePrefix+name+".*", s.arrived); err != nil {
		return nil, err
	}
	if err := s.nc.FlushTimeout(30 * time.Second); err != nil {
		return nil, err
	}
	askAt := fullReturnAsk(r.askAt, r.even)
	go s.serve(ctx, askAt)
	return s, nil
}

func fullReturnAsk(at time.Time, over time.Duration) time.Time {
	if at.IsZero() || over == 0 {
		return at
	}
	return at.Add(time.Duration(rand.Int64N(int64(over))))
}

func (s *fullSession) signal(why string) {
	select {
	case s.wake <- why:
	default:
	}
}

func (s *fullSession) close() {
	s.stop()
	<-s.done
	s.nc.Close()
}

// arrived takes a live text off the connection, but for those that the run loses on purpose.
func (s *fullSession) arrived(msg *natsgo.Msg) {
	now := time.Now()
	number, err := strconv.ParseUint(msg.Header.Get(jetstream.SequenceHeader), 10, 64)
	var before, message uint64
	if err == nil {
		before, err = strconv.ParseUint(msg.Header.Get(fullBeforeHeader), 10, 64)
	}
	if err == nil {
		_, message, err = fullParseFrom(msg.Header.Get(fullFromHeader))
	}
	var logged, stored time.Time
	if err == nil {
		logged, err = fullBodyStored(msg.Data)
	}
	if err == nil {
		stored, err = time.Parse(time.RFC3339Nano, msg.Header.Get(jetstream.TimeStampHeaer))
	}
	if err != nil {
		s.run.event("%s got a live text that is none: %v", s.name, err)
		return
	}
	rights := msg.Subject[len(fullLivePrefix)+len(s.name)+1:]
	if last := msg.Header.Get(jetstream.LastSequenceHeader); last != strconv.FormatUint(before, 10) {
		s.run.currentRows().row("nats-last", s.name, number, before, last, s.rights != rights)
	}
	s.rights = rights
	if lost, _ := fullLot("live", s.name, message, s.run.c.Lose); lost {
		s.run.currentRows().row("lost", s.name, number, message, now)
		return
	}
	select {
	case s.live <- fullText{Number: number, Before: before, Message: message, Stored: stored.UnixNano(), Logged: logged.UnixNano()}:
	default:
		// The library's own buffer is full. The next text shows the hole.
		s.run.odd.overrun.Add(1)
	}
}

func (s *fullSession) serve(ctx context.Context, askAt time.Time) {
	defer close(s.done)
	defer s.confirming(ctx)()
	if !askAt.IsZero() {
		fullSleep(ctx, time.Until(askAt))
	}
	timer := time.NewTimer(time.Duration(rand.Int64N(int64(s.run.c.Heartbeat))))
	defer timer.Stop()
	s.returned = time.Now()
	s.signal("connect")
	for {
		select {
		case <-ctx.Done():
			return
		case text := <-s.live:
			s.reach = max(s.reach, text.Number)
			switch {
			case text.Number <= s.have:
			case s.known && text.Before == s.have:
				s.take([]fullText{text}, "live")
			default:
				s.read(ctx, "gap")
			}
		case why := <-s.wake:
			s.read(ctx, why)
		case <-timer.C:
			timer.Reset(s.run.c.Heartbeat)
			s.read(ctx, "heartbeat")
		}
	}
}

// lost has the session told that copies behind its place have left the mailbox, up to the one with the
// number gone.
func (s *fullSession) lost(gone, first uint64) {
	if gone > s.have {
		s.run.currentRows().row("gaps", s.name, time.Now(), s.have, gone, first)
		s.have = gone
	}
}

// read asks for what lies behind the last copy of the session, page after page.
func (s *fullSession) read(ctx context.Context, why string) {
	for ctx.Err() == nil {
		var answer fullReadAnswer
		s.questions++
		asked := time.Now()
		tries := s.ask(ctx, fullReadSubject, fullReadRequest{SID: s.name, Question: s.questions, Have: s.have, Reach: s.reach, Stored: !s.known, Why: why}, &answer, func() (bool, string) { return answer.Busy, answer.Error })
		if ctx.Err() != nil {
			return
		}
		if why != "heartbeat" || len(answer.Texts) != 0 || tries > 1 {
			s.run.currentRows().row("questions", s.name, s.questions, why, asked, time.Now(), tries, answer.Place, len(answer.Texts), answer.RetryAfter, answer.Old)
		}
		if !s.known {
			s.have, s.confirmed, s.known = answer.Place, answer.Place, true
		}
		if answer.Unknown {
			s.run.odd.unknown.Add(1)
			return
		}
		if answer.RetryAfter != 0 {
			s.pause(ctx, time.Duration(answer.RetryAfter)*time.Millisecond)
			continue
		}
		s.lost(answer.Gone, answer.First)
		for _, number := range answer.Beside {
			s.run.currentRows().row("beside", s.name, time.Now(), number)
		}
		how := "read"
		if answer.Old {
			how = "old"
		}
		s.take(answer.Texts, how)
		if answer.Old && s.stopsIn != 0 {
			if s.stopsIn--; s.stopsIn == 0 {
				s.startsAgain()
				why = "again"
				continue
			}
		}
		if !answer.More {
			select {
			case s.had <- time.Now():
			default:
			}
			s.hand(fullHanded{})
			return
		}
		why = "more"
	}
}

// startsAgain is a program that stops before its agent has handled what it got, and the next one, which knows only the
// place in the store.
func (s *fullSession) startsAgain() {
	s.handedMu.Lock()
	s.handed, s.idle = nil, false
	s.handedMu.Unlock()
	s.run.event("%s starts again after copy %d, and has confirmed copy %d", s.name, s.have, s.confirmed)
	s.known, s.have, s.reach = false, 0, 0
}

// pause waits for as long as an answer asks for. A live text that comes meanwhile lies behind copies that the session
// lacks, so the answers to come bring it.
func (s *fullSession) pause(ctx context.Context, long time.Duration) {
	over := time.NewTimer(long)
	defer over.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-over.C:
			return
		case text := <-s.live:
			s.reach = max(s.reach, text.Number)
		}
	}
}

// take has texts count as got, and hands them on to be confirmed. It waits for no receipt:
// the session reads on from what it has.
func (s *fullSession) take(texts []fullText, how string) {
	handed := fullHanded{how: how, got: time.Now()}
	for _, text := range texts {
		if text.Number <= s.have {
			// A page that was sent again.
			s.run.odd.repeated.Add(1)
			continue
		}
		if text.Before != s.have {
			if s.run.odd.unchained.Add(1) <= 20 {
				s.run.event("%s has copy %d, and the next one that came (%s) is %d, which names %d as the one before it", s.name, s.have, how, text.Number, text.Before)
			}
		}
		s.have = text.Number
		text.Body = nil
		handed.texts = append(handed.texts, text)
	}
	if len(handed.texts) != 0 {
		s.hand(handed)
	}
}

func (s *fullSession) hand(handed fullHanded) {
	s.handedMu.Lock()
	s.handed = append(s.handed, handed)
	s.handedMu.Unlock()
	select {
	case s.owes <- struct{}{}:
	default:
	}
}

// confirming confirms what is handed on, in its order: each receipt is answered before the next one goes out. finish
// waits until nothing is left; what is left when the time of ctx is over stays unconfirmed.
func (s *fullSession) confirming(ctx context.Context) (finish func()) {
	s.owes = make(chan struct{}, 1)
	over := make(chan struct{})
	go func() {
		defer close(over)
		for range s.owes {
			s.handedMu.Lock()
			all := s.handed
			if s.handed = nil; s.idle {
				all = nil
			}
			s.handedMu.Unlock()
			if s.run.c.Receipts == "collect" {
				s.confirmNewest(ctx, all)
				continue
			}
			for _, handed := range all {
				s.confirmEach(ctx, handed)
			}
		}
	}()
	return func() {
		close(s.owes)
		<-over
	}
}

// confirmNewest confirms all that was handed on with one receipt, for the newest copy of it.
func (s *fullSession) confirmNewest(ctx context.Context, all []fullHanded) {
	last, through := uint64(0), false
	for _, handed := range all {
		through = through || len(handed.texts) == 0
		for _, text := range handed.texts {
			last = max(last, text.Number)
		}
	}
	var at time.Time
	if last != 0 {
		at = s.confirm(ctx, last)
	}
	for _, handed := range all {
		for _, text := range handed.texts {
			var confirmed time.Time
			if text.Number == last {
				confirmed = at
			}
			s.run.currentRows().row("received", s.name, text.Number, text.Before, text.Message, text.Logged, text.Stored, handed.got, handed.how, confirmed)
		}
	}
	if through {
		s.isThrough(ctx)
	}
}

func (s *fullSession) confirmEach(ctx context.Context, handed fullHanded) {
	for i, text := range handed.texts {
		var confirmed time.Time
		if s.run.c.Receipts != "page" || i == len(handed.texts)-1 {
			confirmed = s.confirm(ctx, text.Number)
		}
		s.run.currentRows().row("received", s.name, text.Number, text.Before, text.Message, text.Logged, text.Stored, handed.got, handed.how, confirmed)
	}
	if len(handed.texts) == 0 {
		s.isThrough(ctx)
	}
}

func (s *fullSession) isThrough(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	select {
	case s.caught <- time.Now():
	default:
	}
}

func (s *fullSession) confirm(ctx context.Context, number uint64) time.Time {
	// One answer in so many is lost on its way, and the session sends its receipt again.
	drop, _ := fullLot("receipt", s.name, number, s.run.c.Lose)
	var answer plainReceiptAnswer
	s.ask(ctx, fullReceiptSubject, fullReceiptRequest{SID: s.name, Number: number}, &answer, func() (bool, string) { return answer.Busy, answer.Error })
	if drop && ctx.Err() == nil {
		fullSleep(ctx, plainAskWait)
		s.ask(ctx, fullReceiptSubject, fullReceiptRequest{SID: s.name, Number: number}, &answer, func() (bool, string) { return answer.Busy, answer.Error })
	}
	if ctx.Err() != nil {
		return time.Time{}
	}
	if answer.After.Seq < number {
		s.run.event("the receipt of %s for copy %d leaves its place at %d", s.name, number, answer.After.Seq)
	}
	s.confirmed = number
	return time.Now()
}

// ask sends request until an answer comes that is neither busy nor an error, and answers how often.
func (s *fullSession) ask(ctx context.Context, subject string, request, answer any, said func() (busy bool, reason string)) (tries int) {
	body, wait := encodePlain(request), s.run.askWait
	if subject == fullReadSubject {
		wait = max(wait, fullQuestionIn)
	}
	for ctx.Err() == nil {
		tries++
		msg, err := plainAsk(ctx, s.nc, subject, body, wait)
		switch {
		case err == nil:
			fullReset(answer)
			if err := json.Unmarshal(msg.Data, answer); err != nil {
				s.run.countNotReady(false, err.Error())
			} else if busy, reason := said(); !busy && reason == "" {
				return tries
			} else {
				s.run.countNotReady(busy, reason)
			}
			sleepPlain(ctx, 250*time.Millisecond)
		case errors.Is(err, context.DeadlineExceeded):
			s.run.timeouts.Add(1)
		default:
			s.run.askErrors.Add(1)
			sleepPlain(ctx, 250*time.Millisecond)
		}
	}
	return tries
}

func fullReset(answer any) {
	switch answer := answer.(type) {
	case *fullReadAnswer:
		*answer = fullReadAnswer{}
	case *plainReceiptAnswer:
		*answer = plainReceiptAnswer{}
	}
}

// letIn connects sessions at once and answers them by their index.
func (r *fullRun) letIn(indexes []int) map[int]*fullSession {
	r.t.Helper()
	sessions := make(map[int]*fullSession, len(indexes))
	var mu sync.Mutex
	var wg sync.WaitGroup
	var failed atomic.Pointer[string]
	for _, index := range indexes {
		wg.Go(func() {
			s, err := r.connect(index)
			if err != nil {
				text := fmt.Sprintf("%s does not connect: %v", r.c.name(index), err)
				failed.CompareAndSwap(nil, &text)
				return
			}
			mu.Lock()
			sessions[index] = s
			mu.Unlock()
		})
	}
	wg.Wait()
	if text := failed.Load(); text != nil {
		r.t.Fatal(*text)
	}
	return sessions
}

func letOut(sessions map[int]*fullSession) {
	var wg sync.WaitGroup
	for _, s := range sessions {
		wg.Go(s.close)
	}
	wg.Wait()
}
