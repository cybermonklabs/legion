// Package search looks through the log for the stored messages of a topic, one page at a time. A page ends after at most
// 15 seconds on a log of any size, and says up to which number it has looked. It knows no session, right or wire form.
package search

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/stores"
)

const textsAtOnce = 1

// ErrBusy means that no further search can begin now, since each of the names of topology.CatchupTopicDurables is in
// use, or since its session has one under way.
var ErrBusy = errors.New("search: every reader is in use")

// ErrNotMoved means that the page could not look at a single number, so the same question would begin the same search.
var ErrNotMoved = errors.New("search: the page could not get past its beginning")

// Log asks the log's leader. *stores.Store has both methods.
type Log interface {
	bus.Requester
	ReadLogIdentity(ctx context.Context) (stores.Identity, error)
}

// Searcher makes the pages of one copy of the service. Between them they read one text at a time, also where they run
// on more than one connection.
type Searcher struct {
	logger *slog.Logger
	clock  clock.Clock
	turn   chan struct{}

	mu    sync.Mutex
	inUse map[string]bool
}

// New makes a searcher that has read nothing yet.
func New(logger *slog.Logger, c clock.Clock) *Searcher {
	return &Searcher{logger: logger, clock: c, turn: make(chan struct{}, textsAtOnce), inUse: map[string]bool{}}
}

// Place is a number of the log under the identity that gave it.
type Place struct {
	LogID string
	Seq   uint64
}

// Range has both its ends in it.
type Range struct{ From, To uint64 }

// Verdict says whether the caller may have the messages of a subject.
type Verdict uint8

// Unknown is a right that cannot be read now. The page ends before such a message.
const (
	Unknown Verdict = iota
	Open
	Closed
)

// Question asks for one page. With After it begins behind that place, with Since at the first message of that time, and
// with neither at the oldest one that still stands. After Bytes of messages the page reads no further one.
type Question struct {
	Topic string
	After *Place
	Since time.Time
	Limit int
	Bytes int
	Judge func(ctx context.Context, subject string) Verdict
}

func (q Question) asksFor(subject string) bool { return bus.SubjectContains(q.Topic, subject) }

// Message is one stored message.
type Message struct {
	Seq      uint64
	Subject  string
	Header   nats.Header
	Data     []byte
	StoredAt time.Time
}

// Page is what one search has seen. Only a page without More says that nothing else stood in the log. OtherLog means that
// After counts under another log than LogID, and nothing else is set then.
type Page struct {
	LogID    string
	OtherLog bool
	Messages []Message
	Reached  uint64
	More     bool
	// Unreadable are numbers up to Reached at which the leader has no message.
	Unreadable []Range
	// Expired are the numbers behind After that the log has let go.
	Expired *Range
	// Withheld are the numbers of the topic's messages that Judge closed.
	Withheld []uint64
	// Texts has how long each read of one number took. It stands beside an error too.
	Texts []time.Duration
}

// Before is the page as if it had ended before seq.
func (p Page) Before(seq uint64) Page {
	if seq > p.Reached {
		return p
	}
	p.Reached, p.More = seq-1, true
	p.Messages = p.Messages[:upTo(p.Messages, p.Reached, func(m Message) uint64 { return m.Seq })]
	p.Withheld = p.Withheld[:upTo(p.Withheld, p.Reached, func(seq uint64) uint64 { return seq })]
	p.Unreadable = slices.Clone(p.Unreadable[:upTo(p.Unreadable, p.Reached, func(r Range) uint64 { return r.From })])
	if n := len(p.Unreadable); n > 0 {
		p.Unreadable[n-1].To = min(p.Unreadable[n-1].To, p.Reached)
	}
	return p
}

func upTo[T any](of []T, reached uint64, number func(T) uint64) int {
	if i := slices.IndexFunc(of, func(one T) bool { return number(one) > reached }); i >= 0 {
		return i
	}
	return len(of)
}

func ranges(numbers []uint64) []Range {
	var all []Range
	for _, seq := range numbers {
		if n := len(all); n > 0 && all[n-1].To == seq-1 {
			all[n-1].To = seq
			continue
		}
		all = append(all, Range{seq, seq})
	}
	return all
}

// Cleanup deletes the readers of a page and repeats that until the server has answered, for a minute at most: then the
// server has let them go by itself. The caller runs it once its answer has gone out, also after an error.
type Cleanup func(ctx context.Context)

// Page looks for the messages that q asks for. It pulls from its readers on conn and asks the log's leader through log.
// Its Cleanup is never nil.
func (s *Searcher) Page(ctx context.Context, conn *nats.Conn, log Log, q Question) (Page, Cleanup, error) {
	js, err := jetstream.New(conn)
	if err != nil {
		return Page{}, func(context.Context) {}, fmt.Errorf("search: use JetStream: %w", err)
	}
	return s.pageOf(ctx, log, natsReaders{conn: conn, js: js, logger: s.logger, clock: s.clock}, q, []string{q.Topic})
}

func (s *Searcher) pageOf(ctx context.Context, log Log, from readers, q Question, filters []string) (Page, Cleanup, error) {
	r := &run{Searcher: s, log: log, readers: from, question: q, filters: filters, began: s.clock.Now(), asks: asksMost}
	r.searchEnd = r.began.Add(searchFor)
	ctx, cancel := s.clock.WithDeadline(ctx, r.began.Add(pageFor))
	defer cancel()
	page, err := r.page(ctx)
	if err != nil {
		page = Page{Texts: r.texts}
	}
	return page, r.cleanup, err
}
