//go:build catchupload

package loadrun

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"sync"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

const (
	plainAskWait   = 2 * time.Second
	plainHeartbeat = 90 * time.Second
)

// plainSession is one session that is present. It reads when a signal comes, at each heartbeat and
// when its connection returns, and sends a receipt for each copy it has read, one after another.
// caught has the first moment at which it had read and confirmed all that was there.
type plainSession struct {
	run    *plainRun
	sid    string
	nc     *natsgo.Conn
	wake   chan struct{}
	stop   context.CancelFunc
	done   chan struct{}
	held   []string
	caught chan time.Time
}

func (r *plainRun) connectSession(sid string) (*plainSession, error) {
	s := &plainSession{run: r, sid: sid, wake: make(chan struct{}, 1), done: make(chan struct{}), caught: make(chan time.Time, 1)}
	var err error
	for {
		s.nc, err = natsgo.Connect(r.cluster.urls(), append(plainOptions(sid), natsgo.ReconnectHandler(func(*natsgo.Conn) { s.signal() }))...)
		if err == nil || r.ctx.Err() != nil {
			break
		}
		r.connectRetries.Add(1)
		time.Sleep(time.Duration(200+rand.IntN(400)) * time.Millisecond)
	}
	if err != nil {
		return nil, err
	}
	if _, err := s.nc.Subscribe(plainSignalPrefix+sid, func(*natsgo.Msg) { s.signal() }); err != nil {
		return nil, err
	}
	if err := s.nc.FlushTimeout(30 * time.Second); err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancel(r.ctx)
	s.stop = stop
	go s.serve(ctx)
	return s, nil
}

func (s *plainSession) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *plainSession) serve(ctx context.Context) {
	defer close(s.done)
	timer := time.NewTimer(time.Duration(rand.Int64N(int64(plainHeartbeat))))
	defer timer.Stop()
	for {
		heartbeat := false
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		case <-timer.C:
			timer.Reset(plainHeartbeat)
			heartbeat = true
		}
		for s.drain(ctx, heartbeat) {
			heartbeat = false
		}
		if ctx.Err() == nil {
			select {
			case s.caught <- time.Now():
			default:
			}
		}
	}
}

// close ends the session with no farewell to a copy it has not read.
func (s *plainSession) close() {
	s.stop()
	<-s.done
	s.nc.Close()
}

// drain reads one page and confirms each copy of it, and reports whether more are there.
func (s *plainSession) drain(ctx context.Context, heartbeat bool) bool {
	if !s.run.position.Load() {
		s.held = nil
	}
	first := time.Now()
	var page plainReadAnswer
	_, timeouts := s.ask(ctx, plainRead, func() any {
		if s.run.config.stored {
			return plainReadRequest{SID: s.sid, Stored: true}
		}
		return plainReadRequest{SID: s.sid, Held: s.held, Place: s.run.placeOf(s.sid).id}
	}, &page, func() bool { return !page.Busy && page.Error == "" })
	if ctx.Err() != nil {
		return false
	}
	answered := time.Now()
	if timeouts != 0 {
		s.run.waitedRead(s.sid, first, answered, timeouts, len(page.Copies))
	}
	if heartbeat && len(page.Copies) == 0 {
		s.run.quietRead(first, answered)
	}
	s.run.unfound.Add(uint64(page.Unfound))
	if s.run.config.stored {
		s.run.observe(s.sid, plainSeen{page.Mark, page.Revision})
	}
	for _, read := range page.Copies {
		position := s.run.position.Load()
		known := plainKind(read.ID) == 'c'
		if known {
			s.run.ledger.read(read, first, answered, page.Replica)
		}
		receipt := plainReceiptRequest{SID: s.sid, plainCopy: plainCopy{Seq: read.Seq, ID: read.ID, Stored: read.Stored}, Position: position, Move: s.run.config.stored}
		sent := time.Now()
		if known {
			s.run.ledger.receiptSent(read.ID, sent, position)
		}
		var answer plainReceiptAnswer
		tries, timeouts := s.ask(ctx, plainReceipt, func() any { return receipt }, &answer, func() bool { return !answer.Busy && answer.Error == "" })
		if ctx.Err() != nil {
			return false
		}
		now := time.Now()
		took := answer.Took
		if tries != 1 {
			took = now.Sub(sent)
		}
		if !known {
			s.run.endUnread(read.ID)
			continue
		}
		s.run.ledger.receiptAnswered(read.ID, now, answer.Replica, took, tries, timeouts, answer.Ended)
		switch {
		case s.run.config.stored:
			s.run.moved(plainMoved{sid: s.sid, id: read.ID, sent: sent, answered: now, tries: tries}, answer)
		case position && s.run.places:
			s.run.setPlace(s.sid, plainPlace{id: read.ID, seq: read.Seq})
		case position:
			s.held = append(s.held, read.ID)
		}
	}
	return page.More
}

// ask sends the request until ready accepts its answer, and returns how many times it sent it, and how
// many times no answer came within plainAskWait. A busy replica, an error and a request that no replica takes are asked again
// after a wait; each is counted.
func (s *plainSession) ask(ctx context.Context, subject string, request func() any, answer any, ready func() bool) (tries, timeouts int) {
	for ctx.Err() == nil {
		tries++
		msg, err := plainAsk(ctx, s.nc, subject, encodePlain(request()), plainAskWait)
		switch {
		case err == nil:
			resetPlain(answer)
			if err := json.Unmarshal(msg.Data, answer); err == nil && ready() {
				return tries, timeouts
			}
			s.run.notReady(answer)
			sleepPlain(ctx, 250*time.Millisecond)
		case errors.Is(err, context.DeadlineExceeded):
			timeouts++
			s.run.timeouts.Add(1)
		default:
			s.run.askErrors.Add(1)
			sleepPlain(ctx, 250*time.Millisecond)
		}
	}
	return tries, timeouts
}

func resetPlain(answer any) {
	switch answer := answer.(type) {
	case *plainReadAnswer:
		*answer = plainReadAnswer{}
	case *plainReceiptAnswer:
		*answer = plainReceiptAnswer{}
	}
}

func sleepPlain(ctx context.Context, least time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(least + time.Duration(rand.Int64N(int64(3*least)))):
	}
}

// plainEntry is one copy of the run, from its planned moment to the answer on its receipt. A zero
// time is an answer that never came. swept says that the program deleted the copy itself, after a
// receipt that wrote a position, and left that no session was to read it. again is when a read last
// returned it that began after the answer on its receipt.
type plainEntry struct {
	id, sid string
	phase   string
	seq     uint64
	// readSeq is the sequence that the session read first, which its receipt names.
	readSeq                                      uint64
	due, acked, stored, read, receipt, confirmed time.Time
	again                                        time.Time
	signal, readReplica, receiptReplica          string
	deleteTook                                   time.Duration
	receiptTries, receiptTimeouts                int
	reads, publishTries                          int
	ended                                        uint64
	position, swept, left                        bool
}

// plainLedger is every copy the program wrote for a session that is present, by its id.
type plainLedger struct {
	mu      sync.Mutex
	entries map[string]*plainEntry
	order   []*plainEntry
	unknown int
}

func (l *plainLedger) add(entry *plainEntry) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries[entry.id] = entry
	l.order = append(l.order, entry)
}

func (l *plainLedger) change(id string, change func(*plainEntry)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if entry := l.entries[id]; entry != nil {
		change(entry)
	} else {
		l.unknown++
	}
}

func (l *plainLedger) read(read plainCopy, began, at time.Time, replica string) {
	l.change(read.ID, func(e *plainEntry) {
		e.reads++
		if !e.confirmed.IsZero() && !began.Before(e.confirmed) {
			e.again = at
		}
		if e.read.IsZero() {
			e.read, e.stored, e.readSeq, e.readReplica = at, read.Stored, read.Seq, replica
		}
	})
}

func (l *plainLedger) receiptSent(id string, at time.Time, position bool) {
	l.change(id, func(e *plainEntry) {
		if e.receipt.IsZero() {
			e.receipt, e.position = at, position
		}
	})
}

func (l *plainLedger) receiptAnswered(id string, at time.Time, replica string, took time.Duration, tries, timeouts int, ended uint64) {
	l.change(id, func(e *plainEntry) {
		if e.confirmed.IsZero() {
			e.confirmed, e.receiptReplica, e.deleteTook, e.receiptTries, e.receiptTimeouts, e.ended = at, replica, took, tries, timeouts, ended
		}
	})
}

// snapshot copies the entries of phase, or of every phase where phase is empty.
func (l *plainLedger) snapshot(phase string) []plainEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	var entries []plainEntry
	for _, entry := range l.order {
		if phase == "" || entry.phase == phase {
			entries = append(entries, *entry)
		}
	}
	return entries
}

// unconfirmed is how many copies of phase whose publish was answered have no answer on a receipt,
// or where phase is empty, of every phase but those that nobody was to read.
func (l *plainLedger) unconfirmed(phase string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, entry := range l.order {
		if !entry.acked.IsZero() && entry.confirmed.IsZero() && (entry.phase == phase || phase == "" && !entry.left) {
			n++
		}
	}
	return n
}
