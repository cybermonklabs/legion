package bus

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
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

// KeptMessageAt reads the kept message at, and reports whether the stream still holds it.
func (c *Client) KeptMessageAt(ctx context.Context, at KeptPosition) (StoredMessage, bool, error) {
	if at.Sequence == 0 {
		return StoredMessage{}, false, nil
	}
	stored, err := c.NextStoredMessage(ctx, KeptTopicPrefix+">", at.Sequence)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return StoredMessage{}, false, nil
	}
	if err != nil {
		return StoredMessage{}, false, fmt.Errorf("read back the kept message at %d: %w", at.Sequence, err)
	}
	return stored, at.Is(stored), nil
}

// StreamLeader is one term of a server as the notification stream's leader. A search passes over a
// message that is damaged on the leader's own disk, so what one leader's reads left out, another
// can answer, and so can the same server when it leads again.
type StreamLeader struct {
	Name  string
	Since time.Time
}

// Is reports whether l and other are one term. Two reads of a leader that gives no time are not,
// unless it holds the stream's only copy.
func (l StreamLeader) Is(other StreamLeader) bool {
	return l.Name != "" && l.Name == other.Name && l.Since.Equal(other.Since)
}

func (i leaderStreamInfo) leader() StreamLeader {
	switch {
	case i.Cluster.LeaderSince != nil:
		return StreamLeader{Name: i.Cluster.Leader, Since: *i.Cluster.LeaderSince}
	case len(i.Cluster.Replicas) == 0:
		return StreamLeader{Name: i.Cluster.Leader}
	}
	return StreamLeader{}
}

// StreamLeader reads which server leads the notification stream, and since when.
func (c *Client) StreamLeader(ctx context.Context) (StreamLeader, error) {
	info, err := c.leaderStreamInfo(ctx, "info", struct{}{})
	if err != nil {
		return StreamLeader{}, err
	}
	return info.leader(), nil
}

// NewestKeptPosition is the newest kept message, or the zero position where the stream's leader
// lists none, and that leader, as it stood before the message was read.
func (c *Client) NewestKeptPosition(ctx context.Context) (KeptPosition, StreamLeader, error) {
	end, err := c.storedEnd(ctx, storedRead{subject: KeptTopicPrefix + ">", read: "end"})
	return KeptPosition{Sequence: end.seq, Stored: end.time}, end.leader, err
}

// KeptSearch is how far a search for the messages of one kept subject past After got: none of them
// lies at or before Through, for as long as the stream holds Witness and Leader leads it.
type KeptSearch struct {
	After, Through uint64
	Witness        KeptPosition
	Leader         StreamLeader
}

// NextKeptMessage answers for subject, a subject or a pattern under KeptTopicPrefix, what
// NextStoredMessage answers from the sequence past after, and how far the search got, with an error
// too. It goes on from searched where that covers after and its leader still leads.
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
// after.
func (c *Client) NextKeptMessage(ctx context.Context, subject string, after uint64, searched KeptSearch) (StoredMessage, KeptSearch, error) {
	if role, _, ok := ParseKeptRoleSubject(subject); ok {
		ctx = WithStoredReadOwner(ctx, KeptRoleReadOwner, role)
	}
	newest, err := c.LastStoredMessage(ctx, subject)
	if err != nil {
		return StoredMessage{}, searched, err
	}
	if newest.Sequence <= after {
		return StoredMessage{}, searched, nats.ErrMsgNotFound
	}
	witness := KeptPosition{Sequence: newest.Sequence, Stored: newest.Time}
	info, err := c.filteredStreamInfo(ctx, subject, 0)
	if err != nil {
		return StoredMessage{}, searched, err
	}
	leader := info.leader()
	var messages uint64
	for _, on := range info.State.Subjects {
		messages += on
	}
	if messages == 1 && info.State.LastSeq >= witness.Sequence {
		stored, stands, err := c.KeptMessageAt(ctx, witness)
		if stands || err != nil {
			return stored, searched, err
		}
		return c.NextKeptMessage(ctx, subject, after, KeptSearch{})
	}
	next := after + 1
	if searched.After <= after && after < searched.Through && searched.Leader.Is(leader) {
		_, stands, err := c.KeptMessageAt(ctx, searched.Witness)
		if err != nil {
			return StoredMessage{}, searched, err
		}
		if stands {
			next = searched.Through + 1
		}
	}
	for {
		stored, err := c.NextStoredMessage(ctx, KeptTopicPrefix+">", next)
		if err == nil && !SubjectContains(subject, stored.Subject) {
			searched = KeptSearch{After: after, Through: stored.Sequence, Witness: witness, Leader: leader}
			next = stored.Sequence + 1
			continue
		}
		stands := err == nil && witness.Is(stored)
		if err == nil && !stands {
			_, stands, err = c.KeptMessageAt(ctx, witness)
		}
		switch {
		case stands:
			return stored, searched, nil
		case err != nil && !errors.Is(err, nats.ErrMsgNotFound):
			return StoredMessage{}, searched, err
		}
		return c.NextKeptMessage(ctx, subject, after, KeptSearch{})
	}
}
