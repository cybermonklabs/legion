// The paged listings of a stream's subjects under a filter, from the stream's leader: ListSubjects,
// which accepts a listing only at one sequence of the stream, and ListOwnKeys, which takes no such
// fence for a stream every writer commits to all the time and reads one writer's own keys of it.

package bus

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
)

// SubjectListing is a stream's subjects under a filter, each with the count of messages the stream
// holds on it, and the pair of the stream's last sequence and message count the listing was read
// at (LastSeq, Messages): the listing's sequence.
type SubjectListing struct {
	Subjects map[string]uint64
	LastSeq  uint64
	Messages uint64
}

// listingRounds is how many times a listing reads its pages before it answers ErrUnavailable.
const listingRounds = 3

// errListingMoved is a round of a listing whose pages, or whose closing read, did not name one
// pair of the stream's last sequence and message count.
var errListingMoved = errors.New("the stream moved while its subjects were listed")

// errBelowMinSeq is a page of ListOwnKeys from a copy of the stream that has not stored through the
// sequence the listing asks for.
var errBelowMinSeq = errors.New("the copy that answered has not stored through the sequence the listing needs")

// streamPair is a page's pair of the stream's last sequence and message count. A STREAM.MSG.DELETE
// leaves the last sequence as it was, so the count moves where the sequence does not.
type streamPair struct{ lastSeq, messages uint64 }

func pairOf(page subjectsPage) streamPair {
	return streamPair{lastSeq: page.State.LastSeq, messages: page.State.Msgs}
}

// ListSubjects lists stream's subjects under filter (wildcards allowed) from the stream's leader,
// each with its message count: STREAM.INFO pages from offset 0 until the offsets reach the total,
// each asked as StreamStatus asks its own (streamStatusPageAt, everySubject) and taken from the
// stream's leader alone (answeredByLeader), then one closing STREAM.INFO with no filter. nats-server
// v2.15.4 reads a page's state before its subject totals (server/jetstream_api.go), so it accepts
// the listing only where every page and the closing read name one pair of the stream's last
// sequence and message count, which a key written or deleted between two reads moves; the listing
// is then the stream's subjects at that pair. A round whose pair moved, or one of whose pages a copy
// that is not the stream's leader answered or that answers nothing a page holds, lists again, at
// most listingRounds times in all, and the listing then answers ErrUnavailable; a listing never
// fails because it pages.
//
// A stream that does not exist is ErrNoStream, the server's answer; a refusal of the send while
// nats.go reconnects the connection is ErrReconnecting; neither lists again. A stream name that would
// not stay one token of the request's subject, or a filter a read cannot filter on, an empty one
// among them, is ErrInvalidSubject, refused before anything is sent. ctx bounds every round; one
// carrying no deadline is bounded by the client's request wait (jetStreamWait).
func (c *Client) ListSubjects(ctx context.Context, stream, filter string) (SubjectListing, error) {
	return c.listRounds(ctx, stream, filter, func(read func(filter string, offset int) (subjectsPage, error)) (SubjectListing, error) {
		var first *subjectsPage
		listing := SubjectListing{Subjects: map[string]uint64{}}
		err := everySubject(func(offset int) (subjectsPage, error) {
			page, err := read(filter, offset)
			if err != nil {
				return subjectsPage{}, err
			}
			if len(page.State.Subjects) < page.Total {
				return subjectsPage{}, ErrUnavailable
			}
			if first == nil {
				first = &page
			} else if pairOf(page) != pairOf(*first) {
				return subjectsPage{}, fmt.Errorf("%w: the page at %d names last sequence %d and %d messages, the first page %d and %d",
					errListingMoved, offset, page.State.LastSeq, page.State.Msgs, first.State.LastSeq, first.State.Msgs)
			}
			return page, nil
		}, errIncompleteSubjectList, func(subject string, count uint64) error {
			listing.Subjects[subject] = count
			return nil
		})
		if err != nil {
			return SubjectListing{}, err
		}
		closing, err := read("", 0)
		if err != nil {
			return SubjectListing{}, err
		}
		if pairOf(closing) != pairOf(*first) || closing.id() != first.id() || !closing.Created.Equal(first.Created) {
			return SubjectListing{}, fmt.Errorf("%w: the closing read names last sequence %d and %d messages, the pages %d and %d",
				errListingMoved, closing.State.LastSeq, closing.State.Msgs, first.State.LastSeq, first.State.Msgs)
		}
		listing.LastSeq, listing.Messages = first.State.LastSeq, first.State.Msgs
		return listing, nil
	})
}

// ListOwnKeys lists stream's subjects under filter from the stream's leader as ListSubjects pages
// them, with no pair fence and no closing read, for a stream every writer commits to all the time,
// envoy_fanout, where the caller reads only the keys it alone writes: each page is accepted where
// its last sequence is at least minSeq, the caller's own last write to the stream, so no page comes
// from before it, and everySubject's overlap loses no subject the stream held throughout. A page
// below minSeq, or from a copy that is not the stream's leader, lists again, as ListSubjects lists
// again, and so do its errors. The listing names the pair of its first page.
func (c *Client) ListOwnKeys(ctx context.Context, stream, filter string, minSeq uint64) (SubjectListing, error) {
	return c.listRounds(ctx, stream, filter, func(read func(filter string, offset int) (subjectsPage, error)) (SubjectListing, error) {
		var listing SubjectListing
		subjects := map[string]uint64{}
		err := everySubject(func(offset int) (subjectsPage, error) {
			page, err := read(filter, offset)
			if err != nil {
				return subjectsPage{}, err
			}
			if page.State.LastSeq < minSeq {
				return subjectsPage{}, fmt.Errorf("%w: the page at %d is stored through sequence %d, the listing needs %d", errBelowMinSeq, offset, page.State.LastSeq, minSeq)
			}
			if listing.Subjects == nil {
				listing = SubjectListing{Subjects: subjects, LastSeq: page.State.LastSeq, Messages: page.State.Msgs}
			}
			return page, nil
		}, errIncompleteSubjectList, func(subject string, count uint64) error {
			subjects[subject] = count
			return nil
		})
		if err != nil {
			return SubjectListing{}, err
		}
		return listing, nil
	})
}

// listRounds runs round, one listing of stream's subjects under filter through the page reader it
// is handed, until a round answers a listing, listingRounds rounds in all: a page reader's error
// that decides the listing (listingEnds) ends it at once, and any other ends the round. Past the
// last round it answers ErrUnavailable beside the last round's error.
func (c *Client) listRounds(ctx context.Context, stream, filter string, round func(read func(filter string, offset int) (subjectsPage, error)) (SubjectListing, error)) (SubjectListing, error) {
	named := func(err error) error {
		return fmt.Errorf("bus: list the subjects of stream %s under %s from its leader: %w", stream, filter, err)
	}
	if err := checkName("stream", stream); err != nil {
		return SubjectListing{}, named(err)
	}
	if err := CheckFilterSubject(filter); err != nil {
		return SubjectListing{}, named(err)
	}
	conn, err := c.liveConnection()
	if err != nil {
		return SubjectListing{}, named(err)
	}
	ctx, cancel := c.requestBound(ctx)
	defer cancel()
	read := func(filter string, offset int) (subjectsPage, error) {
		if err := c.connectionReady(ctx, conn); err != nil {
			return subjectsPage{}, err
		}
		page, err := streamStatusPageAt(ctx, conn, stream, filter, offset)
		if err != nil {
			return subjectsPage{}, c.readConnectionError(err)
		}
		return page, nil
	}
	var last error
	for range listingRounds {
		listing, err := round(read)
		if err == nil {
			return listing, nil
		}
		if listingEnds(ctx, err) {
			return SubjectListing{}, named(err)
		}
		last = err
	}
	return SubjectListing{}, named(fmt.Errorf("%w: %d rounds of the listing were refused, the last: %w", ErrUnavailable, listingRounds, last))
}

// listingEnds reports whether err, a page reader's error, decides the listing rather than its
// round: ctx's end, a stream the server does not hold, or a connection that could not send.
func listingEnds(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, ErrNoStream) || errors.Is(err, ErrReconnecting) ||
		errors.Is(err, ErrConnectionEnded) || errors.Is(err, nats.ErrConnectionClosed)
}
