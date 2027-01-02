package bus

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
)

const (
	leaderAskBound = time.Second
	keptLeaderAsks = 2
)

// KeptPosition is one kept message: its stream sequence and its stored time, which tells it from
// the message stored at that sequence after the stream lost its newest messages.
type KeptPosition struct {
	Sequence uint64
	Stored   time.Time
}

// Is reports whether stored is the message at p.
func (p KeptPosition) Is(stored StoredMessage) bool {
	return stored.Sequence == p.Sequence && stored.Time.Equal(p.Stored)
}

// KeptMessageAt reads the kept message at, and reports whether the stream still holds it. One that
// the stream holds and the server cannot read is ErrUnreadableSubject, never one that left.
func (c *Client) KeptMessageAt(ctx context.Context, at KeptPosition) (StoredMessage, bool, error) {
	if at.Sequence == 0 {
		return StoredMessage{}, false, nil
	}
	stored, err := c.StoredMessageAt(ctx, KeptFilter(), at.Sequence)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return StoredMessage{}, false, nil
	}
	if err != nil {
		return StoredMessage{}, false, fmt.Errorf("read back the kept message at %d: %w", at.Sequence, err)
	}
	return stored, at.Is(stored), nil
}

// StreamLeader is one term of a server as the leader of one notification stream. A search passes over
// a message that is damaged on the leader's own disk, so what one leader's reads left out, another
// can answer, and so can the same server when it leads again. A stream that was recovered can hold a
// message again that had left it, under a server that gives no time for its term, so its new identity
// begins a term too.
type StreamLeader struct {
	Stream string
	Name   string
	Since  time.Time
}

// Is reports whether l and other are one term. Two reads of a leader that gives no time are not,
// unless it holds the stream's only copy.
func (l StreamLeader) Is(other StreamLeader) bool {
	return l.Name != "" && l.Name == other.Name && l.Since.Equal(other.Since) && l.Stream == other.Stream
}

func (i leaderStreamInfo) leader() StreamLeader {
	leader := StreamLeader{Stream: i.Config.Metadata[StreamIDMetadataKey], Name: i.Cluster.Leader}
	switch {
	case i.Cluster.LeaderSince != nil:
		leader.Since = *i.Cluster.LeaderSince
		return leader
	case len(i.Cluster.Replicas) == 0:
		return leader
	}
	return StreamLeader{}
}

// StreamLeader reads which server leads the notification stream, and since when. The same term before
// and after a read says that the leader did not change in between. It gives up after one second, half
// of what Dispatch's outbox gives one search, so that a leader slow to say so costs a reader little of
// its own time.
func (c *Client) StreamLeader(ctx context.Context) (StreamLeader, error) {
	ctx, cancel := clock.WithShownTimeout(c.ownClock(), ctx, leaderAskBound)
	defer cancel()
	info, err := c.leaderStreamInfo(ctx, "info", struct{}{})
	if err != nil {
		return StreamLeader{}, err
	}
	return info.leader(), nil
}

// NewestKeptPosition is the newest kept message, or the zero position where the stream's leader
// lists none, and that leader, as it stood before the message was read.
func (c *Client) NewestKeptPosition(ctx context.Context) (KeptPosition, StreamLeader, error) {
	end, err := c.storedEnd(ctx, storedRead{subject: KeptFilter(), read: "end"})
	return KeptPosition{Sequence: end.seq, Stored: end.time}, end.leader, err
}

// KeptSearch is how far a search for the messages of one kept subject past After got: none of them
// lies at or before Through, for as long as the stream holds Witness and Leader leads it. One that
// the server could not read can lie there where pastUnread is set, so only a search that still cannot
// read the subject's newest message goes on from it. Alone is a search that started again because the
// subject's newest message stands inside the stretch that the one before it had passed: another search
// of that stretch passed it too, so its progress must not take this one's place.
type KeptSearch struct {
	After, Through uint64
	Witness        KeptPosition
	Leader         StreamLeader
	Alone          bool
	pastUnread     bool
}

// Covers reports whether a search from past after can go on from s.
func (s KeptSearch) Covers(after uint64) bool {
	return s.After <= after && after < s.Through
}

// NextKeptOfAnyRole is NextStoredMessage for the kept messages of every role. On a client whose searches
// take turns (WithKeptSearchesInTurn) it is sent once, since a second one would run beside it, and waits
// as long as a read with no deadline does. One that is lost with its connection holds the turn for that
// time too, since the server can still be at work on it.
func (c *Client) NextKeptOfAnyRole(ctx context.Context, seq uint64) (StoredMessage, error) {
	return c.nextStoredMessage(ctx, KeptFilter(), seq, c.keptSearchTry())
}

func (c *Client) keptSearchTry() readTry {
	if c.keptSearch != nil {
		return readTry{turn: c.keptSearch}
	}
	return searchReadTry
}

// UnreadKeptError is a search that crossed the kept messages before From, and got none from there on,
// though the stream lists a later one. It is ErrUnreadableSubject, as the error of a search is that read
// all it had to and could not read the newest message of its own subject. That one is no UnreadKeptError.
type UnreadKeptError struct {
	From uint64
	Err  error
}

func (e *UnreadKeptError) Error() string {
	return fmt.Sprintf("the search for a kept message stopped before %d: %v", e.From, e.Err)
}

func (e *UnreadKeptError) Unwrap() error { return e.Err }

// Report is UnreadableSubjectError.Report for the read that the search ended on.
func (e *UnreadKeptError) Report() {
	if unreadable, ok := errors.AsType[*UnreadableSubjectError](e.Err); ok {
		unreadable.Report()
	}
}

// AnswersKeptSearch reports whether the stream's leader finds a kept message of any role at or after seq,
// with one search in its turn (NextKeptOfAnyRole). A false answer is no proof that the stream lists one.
// It is neither logged nor counted.
func (c *Client) AnswersKeptSearch(ctx context.Context, seq uint64) (bool, error) {
	_, err := c.searchStored(ctx, KeptFilter(), seq, c.keptSearchTry())
	if LeaderReturnedNoMessage(err) {
		return false, nil
	}
	return err == nil, err
}

// UnreadKeptThrough is the last sequence from which the leader answers no search for the kept messages of
// every role, for a caller whose NextKeptOfAnyRole from `from` was ErrUnreadableSubject, and that has read
// the kept message at end. It is from-1 where the leader answers from there again, and
// ErrUnreadableSubject where it does not answer from end any more. It asks from further and further ahead
// and then halves the rest, so a storage block costs two searches for each doubling of its length.
//
// Where a second block that the leader cannot read lies close behind the first, the readable messages
// between the two can lie in the answer too.
func (c *Client) UnreadKeptThrough(ctx context.Context, from, end uint64) (uint64, error) {
	answers, err := c.AnswersKeptSearch(ctx, from)
	if err != nil || answers {
		return from - 1, err
	}
	unread, read := from, from
	for step := uint64(1); !answers; step *= 2 {
		if unread >= end {
			return 0, &UnreadableSubjectError{Stream: Stream, Subject: KeptFilter()}
		}
		read = min(from+step, end)
		if answers, err = c.AnswersKeptSearch(ctx, read); err != nil {
			return 0, err
		}
		if !answers {
			unread = read
		}
	}
	for read-unread > 1 {
		middle := unread + (read-unread)/2
		answers, err := c.AnswersKeptSearch(ctx, middle)
		switch {
		case err != nil:
			return 0, err
		case answers:
			read = middle
		default:
			unread = middle
		}
	}
	return unread, nil
}

// CountUnreadKept counts in envoy_unreadable_subject_total as many reads of a role's kept messages, for a
// caller that writes the line itself: of a gap in a lane (KeptGap), or of messages that the stream's leader
// counts (CountKept) and passes over in every search, on which no read ends.
func (c *Client) CountUnreadKept(messages uint64) {
	for range messages {
		c.unreadable.count(listenerRoleUnreadableWriter)
	}
}

// KeptCount is one answer of the stream's leader: how many messages it counts on each subject of the kept
// lanes, those that it cannot read among them, the stream's first and last sequence, and how many messages
// of any subject were removed between the two. The server passes over an unreadable message when it removes
// the others by their age (StoredMessageAt), so with one at the stream's start the rest leave from inside.
type KeptCount struct {
	Subjects    map[string]uint64
	First, Last uint64
	Removed     uint64
	Leader      StreamLeader
}

// CountKept asks the stream's leader for its KeptCount, with one STREAM.INFO. More subjects than one
// answer lists are an error, never a shorter count. The sweep's record (KeptSweepSubject) lies under
// KeptFilter but is no lane, so the count leaves it out, as main's stream, which holds no record,
// does. Where the answer lists fewer subjects than it counts and does not list the record, one more
// STREAM.INFO, filtered to the record's subject, tells whether the count holds it.
func (c *Client) CountKept(ctx context.Context) (KeptCount, error) {
	info, err := c.filteredStreamInfo(ctx, KeptFilter(), 0)
	if err != nil {
		return KeptCount{}, err
	}
	subjects, total := info.State.Subjects, *info.Total
	if _, listed := subjects[KeptSweepSubject]; listed {
		delete(subjects, KeptSweepSubject)
		total--
	} else if len(subjects) != total {
		record, err := c.filteredStreamInfo(ctx, KeptSweepSubject, 0)
		if err != nil {
			return KeptCount{}, err
		}
		if *record.Total != 0 {
			total--
		}
	}
	if len(subjects) != total {
		return KeptCount{}, fmt.Errorf("bus: %s lists %d of the %d subjects it holds under %s", Stream, len(subjects), total, KeptFilter())
	}
	return KeptCount{Subjects: subjects, First: info.State.FirstSeq, Last: info.State.LastSeq, Removed: info.State.NumDeleted, Leader: info.leader()}, nil
}

// ErrKeptSearchFar is what NextKeptMessageWithin answers in place of a search past its limit.
var ErrKeptSearchFar = errors.New("bus: the next kept message can lie further than this search may go")

// ErrKeptSearchYield is a search that crossed its kept-message budget. Its KeptSearch keeps the
// finished stretch, so a shared walk can take over without treating that stretch as a missing copy.
var ErrKeptSearchYield = errors.New("bus: the kept-message search used its share of reads")

// NextKeptMessage answers for subject, a subject or a pattern under KeptTopicPrefix, what
// NextStoredMessage answers from the sequence past after, and how far the search got, with an error
// too. It goes on from searched where that covers after, its leader still leads and its Witness reads
// back.
//
// nats-server answers a search by subject under its stream's lock, which every publish waits for,
// and loads each block from the search's start to its match, however rare the subject. A search from
// the stream's start is no exception: the server's index can still name the block of a message on
// subject that has left. So this reads from one kept message of any subject to the next.
//
// The stream can lose its newest messages between two of those reads and give their sequences to
// others, and a leader that was frozen answers for a stream that ends too early until it learns of
// its successor. So the search rests on the newest message of subject, read before anything is
// crossed: it answers a message only while the stream holds that one, and else starts again past
// after. Where the server cannot read that message, the newest kept message of any subject stands in
// for it, so that one damaged message does not hide the whole ones before it. A newest message at or
// before after can be a former leader's answer, so the search ends there only once the end, read
// again behind the leader's own answer, lies there too.
//
// Two leaders can each pass over a message that the other one reads. So an answer that lies past a
// crossed message counts only while the leader that the search began under still leads. A search
// that no leader answers for in time begins past after, answers what it read, and keeps no progress.
//
// A search that comes to a kept message which the leader cannot read, of any role, answers UnreadKeptError.
func (c *Client) NextKeptMessage(ctx context.Context, subject string, after uint64, searched KeptSearch) (StoredMessage, KeptSearch, error) {
	stored, searched, err := c.NextKeptMessageWithin(ctx, subject, after, searched, math.MaxUint64, math.MaxUint64)
	if unread, ok := errors.AsType[*UnreadKeptError](err); ok {
		unread.Report()
	}
	return stored, searched, err
}

// NextKeptMessageWithin is NextKeptMessage for a caller that can wait for another search of the same
// stretch. Where the newest message of subject lies within sequences or more past the search's start,
// it answers ErrKeptSearchFar and searches nothing. After crossing messages kept messages, it answers
// ErrKeptSearchYield with its progress. A search with no leader's answer begins past after, further
// back than it may have to, so where that is far, it asks a leader that was only slow a second time. A
// search that knows no leader's name keeps no progress, and one that ended at a limit would begin at the
// same place again. So the limit of messages does not hold for it, and neither limit holds after a
// second slow answer. No distance limit holds where searched covers the newest message of subject: a
// search that passed that message did not find it, so another one of the same stretch would not either.
// Its UnreadKeptError is not reported yet: the caller does that, unless a walk finds out first whose
// messages lie there.
func (c *Client) NextKeptMessageWithin(ctx context.Context, subject string, after uint64, searched KeptSearch, within, messages uint64) (StoredMessage, KeptSearch, error) {
	unowned := ctx
	if role, _, ok := ParseKeptRoleSubject(subject); ok {
		ctx = WithStoredReadOwner(ctx, KeptRoleReadOwner, role)
	}
	var unread error
	endOf, ends := subject, ctx
	newest, err := c.LastStoredMessage(ends, endOf)
	if errors.Is(err, ErrUnreadableSubject) {
		unread, endOf, ends = err, KeptFilter(), unowned
		newest, err = c.LastStoredMessage(ends, endOf)
	}
	if err != nil {
		return StoredMessage{}, searched, err
	}
	witness := KeptPosition{Sequence: newest.Sequence, Stored: newest.Time}
	if witness.Sequence <= after {
		end, err := c.storedEnd(ends, storedRead{subject: endOf, read: "end"})
		if err != nil {
			return StoredMessage{}, searched, err
		}
		if end.seq <= after {
			return StoredMessage{}, searched, nats.ErrMsgNotFound
		}
		witness = KeptPosition{Sequence: end.seq, Stored: end.time}
	}
	var leader StreamLeader
	var onSubject uint64
	info, unled := c.keptLeaderInfo(ctx, subject, witness.Sequence-after > within)
	if unled == nil {
		leader = info.leader()
		for _, on := range info.State.Subjects {
			onSubject += on
		}
	}
	if leader.Name != "" && !searched.Leader.Is(leader) {
		searched = KeptSearch{}
	}
	if unread == nil && onSubject == 1 && info.State.LastSeq >= witness.Sequence {
		stored, stands, err := c.KeptMessageAt(ctx, witness)
		if stands || err != nil {
			return stored, searched, err
		}
		return c.NextKeptMessageWithin(unowned, subject, after, KeptSearch{}, within, messages)
	}
	next, alone := after+1, false
	if searched.Covers(after) && (unread != nil || !searched.pastUnread) && searched.Leader.Is(leader) {
		_, stands, err := c.KeptMessageAt(unowned, searched.Witness)
		switch {
		case stands && unread == nil && witness.Sequence <= searched.Through:
			searched, alone = KeptSearch{}, true
		case stands:
			next, alone = searched.Through+1, searched.Alone
		case err == nil || errors.Is(err, ErrUnreadableSubject):
			searched = KeptSearch{}
		default:
			return StoredMessage{}, searched, err
		}
	}
	if !alone && witness.Sequence >= next && witness.Sequence-next >= within {
		switch {
		case unled == nil:
			return StoredMessage{}, searched, ErrKeptSearchFar
		case ctx.Err() != nil || !errors.Is(unled, context.DeadlineExceeded):
			return StoredMessage{}, searched, unled
		}
	}
	for crossed := uint64(0); ; crossed++ {
		if crossed >= messages && leader.Name != "" {
			return StoredMessage{}, searched, ErrKeptSearchYield
		}
		stored, err := c.NextKeptOfAnyRole(WithUnreadableUnreported(ctx), next)
		if errors.Is(err, ErrUnreadableSubject) {
			return StoredMessage{}, searched, &UnreadKeptError{From: next, Err: err}
		}
		if err == nil && !SubjectContains(subject, stored.Subject) {
			if leader.Name != "" {
				searched = KeptSearch{After: after, Through: stored.Sequence, Witness: witness, Leader: leader, Alone: alone, pastUnread: unread != nil}
			}
			next = stored.Sequence + 1
			if unread != nil && next > witness.Sequence {
				return StoredMessage{}, searched, unread
			}
			continue
		}
		if unread != nil && errors.Is(err, nats.ErrMsgNotFound) {
			return StoredMessage{}, searched, unread
		}
		stands := err == nil && witness.Is(stored)
		if err == nil && !stands {
			_, stands, err = c.KeptMessageAt(ends, witness)
		}
		switch {
		case stands:
			if next > after+1 && leader.Name != "" {
				if now, err := c.StreamLeader(ctx); err != nil || !now.Is(leader) {
					return c.NextKeptMessageWithin(unowned, subject, after, searched, within, messages-crossed)
				}
			}
			return stored, searched, nil
		case err != nil && !errors.Is(err, nats.ErrMsgNotFound):
			return StoredMessage{}, searched, err
		}
		return c.NextKeptMessageWithin(unowned, subject, after, KeptSearch{}, within, messages-min(crossed, messages))
	}
}

func (c *Client) keptLeaderInfo(ctx context.Context, subject string, far bool) (info leaderStreamInfo, err error) {
	for range keptLeaderAsks {
		asked, cancel := clock.WithShownTimeout(c.ownClock(), ctx, leaderAskBound)
		info, err = c.filteredStreamInfo(asked, subject, 0)
		cancel()
		if !far || ctx.Err() != nil || !errors.Is(err, context.DeadlineExceeded) {
			break
		}
	}
	return info, err
}
