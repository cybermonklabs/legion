package logmove

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

const (
	readAhead = 2
	batch     = 64
	// placements is how many readers are made at most until each server has one. The servers choose where one goes.
	placements = 60
	// told is how many differences an error names.
	told = 10
)

// copied is a message as a comparison sees it.
type copied struct {
	seq uint64
	sum [sha256.Size]byte
}

func digest(message *nats.Msg, seq uint64, stored time.Time) copied {
	sum := sha256.New()
	field := func(text string) { _, _ = fmt.Fprintf(sum, "%d:%s", len(text), text) }
	field(message.Subject)
	field(stored.UTC().Format(time.RFC3339Nano))
	for _, key := range slices.Sorted(maps.Keys(message.Header)) {
		field(key)
		for _, value := range message.Header[key] {
			field(value)
		}
		_, _ = io.WriteString(sum, ";")
	}
	_, _ = sum.Write(message.Data)
	d := copied{seq: seq}
	sum.Sum(d.sum[:0])
	return d
}

// cursor reads a store from its start through a consumer with one copy, which reads the copy of the server
// that holds it.
type cursor struct {
	server string
	read   <-chan []copied
	failed error
	rest   []copied
}

func (c *cursor) next() (copied, bool) {
	for len(c.rest) == 0 {
		more, going := <-c.read
		if !going {
			return copied{}, false
		}
		c.rest = more
	}
	first := c.rest[0]
	c.rest = c.rest[1:]
	return first, true
}

func makeCursor(ctx context.Context, at Asker, stream string) (name, server string, err error) {
	var made struct {
		Name    string       `json:"name"`
		Cluster *clusterInfo `json:"cluster"`
	}
	err = call(ctx, at, "CONSUMER.CREATE."+stream, settings{"stream_name": stream, "config": settings{
		"deliver_policy": "all", "ack_policy": "none", "replay_policy": "instant", "num_replicas": 1, "mem_storage": true, "inactive_threshold": int64(time.Minute),
	}}, &made)
	if err == nil && made.Cluster != nil {
		server = made.Cluster.Leader
	}
	return made.Name, server, err
}

func follow(ctx context.Context, at Asker, stream, name, server string, upTo uint64) *cursor {
	read := make(chan []copied, readAhead)
	c := &cursor{server: server, read: read}
	go func() {
		defer close(read)
		defer func() { _ = call(context.WithoutCancel(ctx), at, "CONSUMER.DELETE."+stream+"."+name, settings{}, nil) }()
		var delivered uint64
		for {
			messages, err := at.Fetch(ctx, apiPrefix+"CONSUMER.MSG.NEXT."+stream+"."+name, fmt.Appendf(nil, `{"batch":%d,"no_wait":true}`, batch), batch)
			if err != nil {
				c.failed = err
				return
			}
			var some []copied
			for _, message := range messages {
				meta, err := message.Metadata()
				if err != nil {
					c.failed = err
					return
				}
				if delivered++; meta.Sequence.Consumer != delivered {
					c.failed = fmt.Errorf("the connection lost messages before number %d", meta.Sequence.Stream)
					return
				}
				if meta.Sequence.Stream > upTo {
					break
				}
				some = append(some, digest(message, meta.Sequence.Stream, meta.Timestamp))
			}
			if len(some) > 0 {
				select {
				case read <- some:
				case <-ctx.Done():
					c.failed = context.Cause(ctx)
					return
				}
			}
			if len(some) < batch {
				return
			}
		}
	}()
	return c
}

// Compare reads each store on both sides at once, on each of the new servers, and compares each message's
// number, subject, headers, body and time up to the number that the old store has now.
func (m *Move) Compare(ctx context.Context) error {
	pairs, err := m.look(ctx)
	if err != nil {
		return err
	}
	return m.each(ctx, pairs, m.compare)
}

func (m *Move) compare(ctx context.Context, p *pair) error {
	upTo := p.old.State.LastSeq
	for {
		if p.new == nil {
			return errors.New("the new servers do not have it")
		}
		caught, err := m.caughtUp(ctx, &pair{Store: p.Store, old: &streamInfo{State: p.old.State}, new: p.new})
		if err != nil {
			return err
		}
		if caught || p.new.State.LastSeq >= upTo {
			break
		}
		if err := pause(ctx, readPause); err != nil {
			return fmt.Errorf("the new store is at number %d of %d: %w", p.new.State.LastSeq, upTo, err)
		}
		if p.new, err = readStream(ctx, p.To, p.Stream); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	name, server, err := makeCursor(ctx, m.Old, p.Stream)
	if err != nil {
		return err
	}
	old := follow(ctx, m.Old, p.Stream, name, server, upTo)
	copies, err := p.cursors(ctx, upTo)
	if err != nil {
		return err
	}
	heads := make([]copied, len(copies))
	more := make([]bool, len(copies))
	for i, c := range copies {
		heads[i], more[i] = c.next()
	}
	doubts := map[uint64][]string{}
	n := 0
	for was, going := old.next(); going; was, going = old.next() {
		n++
		for i, c := range copies {
			for more[i] && heads[i].seq < was.seq {
				doubts[heads[i].seq] = append(doubts[heads[i].seq], c.server+" has one that the old servers lack")
				heads[i], more[i] = c.next()
			}
			switch {
			case !more[i] || heads[i].seq > was.seq:
				doubts[was.seq] = append(doubts[was.seq], c.server+" lacks it")
			case heads[i].sum != was.sum:
				doubts[was.seq] = append(doubts[was.seq], c.server+" has another message")
				fallthrough
			default:
				heads[i], more[i] = c.next()
			}
		}
	}
	for i, c := range copies {
		for more[i] {
			doubts[heads[i].seq] = append(doubts[heads[i].seq], c.server+" has one that the old servers lack")
			heads[i], more[i] = c.next()
		}
	}
	for _, c := range append(copies, old) {
		if c.failed != nil {
			return fmt.Errorf("read %s: %w", c.server, c.failed)
		}
	}
	if err := m.judge(ctx, p, doubts); err != nil {
		return err
	}
	m.Say("%s: %d messages up to number %d are the same on the old servers and on %s", p.Stream, n, upTo, servers(copies))
	return nil
}

func servers(copies []*cursor) string {
	var names []string
	for _, c := range copies {
		names = append(names, c.server)
	}
	return strings.Join(names, ", ")
}

// cursors reads the new store on each server that holds a copy.
func (p *pair) cursors(ctx context.Context, upTo uint64) ([]*cursor, error) {
	wanted := map[string]bool{"": true}
	if p.new.Cluster != nil {
		wanted = map[string]bool{p.new.Cluster.Leader: true}
		for _, follower := range p.new.Cluster.Replicas {
			wanted[follower.Name] = true
		}
	}
	var copies []*cursor
	for range placements {
		if len(wanted) == 0 {
			return copies, nil
		}
		name, server, err := makeCursor(ctx, p.To, p.Stream)
		if err != nil {
			return nil, err
		}
		if !wanted[server] {
			if err := call(ctx, p.To, "CONSUMER.DELETE."+p.Stream+"."+name, settings{}, nil); err != nil {
				return nil, err
			}
			continue
		}
		delete(wanted, server)
		copies = append(copies, follow(ctx, p.To, p.Stream, name, server, upTo))
	}
	return nil, fmt.Errorf("no reader came to %v in %d tries", slices.Sorted(maps.Keys(wanted)), placements)
}

// judge asks again for each number that differs. A message that the old servers lack by now went while the two
// sides were read, by its age or by a program's call, and one whose subject has a newer message on the new
// servers was replaced there after the switch. Neither is a difference.
func (m *Move) judge(ctx context.Context, p *pair, doubts map[uint64][]string) error {
	var differ []string
	for _, seq := range slices.Sorted(maps.Keys(doubts)) {
		was, err := readMessage(ctx, m.Old, p.Stream, settings{"seq": seq})
		if err != nil {
			return err
		}
		if was == nil {
			continue
		}
		if p.old.Config.number("max_msgs_per_subject") > 0 {
			is, err := readMessage(ctx, p.To, p.Stream, settings{"last_by_subj": was.Subject})
			if err != nil {
				return err
			}
			if is != nil && is.Seq > seq {
				continue
			}
		}
		differ = append(differ, fmt.Sprintf("number %d: %s", seq, strings.Join(doubts[seq], ", ")))
	}
	if len(differ) == 0 {
		return nil
	}
	return fmt.Errorf("%d messages differ: %s", len(differ), strings.Join(differ[:min(told, len(differ))], "; "))
}
