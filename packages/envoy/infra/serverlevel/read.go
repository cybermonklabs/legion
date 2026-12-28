package serverlevel

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Monitor is one server's monitoring port, as writerhold's Monitor reads it.
type Monitor interface {
	// Get reads path, with its query, and decodes the JSON answer into into. An answer other than
	// 200 is an error.
	Get(ctx context.Context, path string, into any) error
}

// Open opens server's monitoring port, which stop closes.
type Open func(ctx context.Context, server string) (m Monitor, stop func(), err error)

// Through is the Open of an open that answers a Monitor by another name: writerhold imports this
// package, so its Hub.Monitor cannot answer this one's.
func Through[M Monitor](open func(ctx context.Context, server string) (M, func(), error)) Open {
	return func(ctx context.Context, server string) (Monitor, func(), error) {
		return open(ctx, server)
	}
}

// round is one reading of every server, in the comparison's order. read leaves out each server that
// is in unread.
type round struct {
	began, ended time.Time
	read         []reading
	unread       []Unread
}

type reading struct {
	server, id string
	started    time.Time
	copies     map[Store]held
}

type held struct {
	Copy
	maxAge time.Duration
	// ownLives: the store takes messages with a life of their own (allow_msg_ttl).
	ownLives bool
}

func (r round) starts() map[string]time.Time {
	starts := make(map[string]time.Time, len(r.read))
	for _, one := range r.read {
		starts[one.server] = one.started
	}
	return starts
}

func (c Comparison) read(ctx context.Context) round {
	r := round{began: c.Clock.Now()}
	answeredAs := map[string]string{}
	for _, server := range c.Servers {
		one, err := readServer(ctx, c.Open, server)
		if other, ok := answeredAs[one.id]; err == nil && ok {
			err = fmt.Errorf("its port answers as the server that %s's port reaches, id %s", other, one.id)
		}
		if err != nil {
			r.unread = append(r.unread, Unread{Server: server, Reason: err.Error()})
			continue
		}
		answeredAs[one.id] = server
		r.read = append(r.read, one)
	}
	r.ended = c.Clock.Now()
	return r
}

// readServer reads one server. A server that does not serve its stores is an error too: one whose
// /healthz does not answer 200, since that asks each stream whether it still catches up, and one
// without JetStream, whose /healthz answers 200.
func readServer(ctx context.Context, open Open, server string) (reading, error) {
	monitor, stop, err := open(ctx, server)
	if err != nil {
		return reading{}, fmt.Errorf("open its monitoring port: %w", err)
	}
	defer stop()
	var varz struct {
		ID    string    `json:"server_id"`
		Start time.Time `json:"start"`
	}
	if err := monitor.Get(ctx, "/varz", &varz); err != nil {
		return reading{}, err
	}
	if varz.ID == "" || varz.Start.IsZero() {
		return reading{}, errors.New("/varz answers no server id or no start time")
	}
	var healthz struct{}
	if err := monitor.Get(ctx, "/healthz", &healthz); err != nil {
		return reading{}, err
	}
	var jsz struct {
		ID       string `json:"server_id"`
		Disabled bool   `json:"disabled"`
		Streams  int    `json:"streams"`
		Accounts []struct {
			ID      string `json:"id"`
			Streams []struct {
				Name   string `json:"name"`
				Config struct {
					MaxAge      time.Duration `json:"max_age"`
					AllowMsgTTL bool          `json:"allow_msg_ttl"`
				} `json:"config"`
				State struct {
					Messages uint64 `json:"messages"`
					First    uint64 `json:"first_seq"`
					Last     uint64 `json:"last_seq"`
				} `json:"state"`
			} `json:"stream_detail"`
		} `json:"account_details"`
	}
	// A limit below 0 lists every account; without one, nats-server lists 1,024.
	if err := monitor.Get(ctx, "/jsz?accounts=true&streams=true&config=true&limit=-1", &jsz); err != nil {
		return reading{}, err
	}
	if jsz.ID != varz.ID {
		return reading{}, fmt.Errorf("/varz answered as server %s and /jsz as %s: it started again during the reading", varz.ID, jsz.ID)
	}
	if jsz.Disabled {
		return reading{}, errors.New("it runs without JetStream")
	}
	one := reading{server: server, id: varz.ID, started: varz.Start, copies: map[Store]held{}}
	for _, account := range jsz.Accounts {
		for _, stream := range account.Streams {
			one.copies[Store{Account: account.ID, Name: stream.Name}] = held{
				Copy:     Copy{First: stream.State.First, Last: stream.State.Last, Messages: stream.State.Messages},
				maxAge:   stream.Config.MaxAge,
				ownLives: stream.Config.AllowMsgTTL,
			}
		}
	}
	// A store that the listing leaves out would show no difference on any server.
	if len(one.copies) != jsz.Streams {
		return reading{}, fmt.Errorf("/jsz counts %d stores and lists %d", jsz.Streams, len(one.copies))
	}
	return one, nil
}
