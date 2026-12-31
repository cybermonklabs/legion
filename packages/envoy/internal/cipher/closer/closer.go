// Package closer lists the connections of the NATS hub and ends those of a record that has ended.
//
// It knows no cause and no database. Its caller gives each look the open rows, each a record as the hub
// shows it among a connection's labels and the time since the row was found, and learns what still stands
// in the way of each. A connection is a row's only where it is older than the row. Its age comes from its
// server's own clock, so no two clocks have to agree. An inquiry asks which servers hold a session and ends none.
//
// A server works its list out some time after the question. A row's age is taken no later than at the question,
// so a connection from before the find is always older than its row, however late the list is. One from after the
// find can be older too, where it began within that delay: it is ended without need, and comes back.
//
// A sign-in that was judged just before the record ended shows no label until the hub has its answer,
// which is within the hub's auth_timeout. So a list finishes a row only where it was asked for at least
// 5 seconds after the find, which is longer.
//
// The hub's servers share one address and tell none of their own. So Run dials that address until it
// has landed on each server, and a list is asked for over the connection to its own server: a broken
// link between two servers hides no connection.
package closer

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/natsconn"
)

const (
	triesPerServer = 5
	redialWait     = time.Second
	redialPause    = 30 * time.Second
	hublessPause   = 2 * time.Second
)

// Options are the hub and what the closer asks of it.
//
// URL is the one address of the hub's servers, and Login signs the closer in there, with the right to
// ask $SYS.REQ.SERVER.PING.CONNZ and $SYS.REQ.SERVER.*.KICK and to hear the answers in the inbox that
// it names. The closer dials each connection anew, so it sets NoReconnect and the ClosedHandler
// itself.
//
// Servers are the names of the hub's servers, each of which has to answer before a row is finished.
// Services are the names that the sign-in gives our own services: a connection of one of them, or of a
// session, that has no label was let in without one and belongs to every row.
//
// SignedIn is told the server of each connection that the closer keeps, and of none that it closes at
// once since it has one there.
//
// Cut is told how each request to end a connection went: once its server has answered, or has given no
// answer for 5 seconds. A connection is asked for again only where a later list still holds it. Cut is
// called from several goroutines, also between two looks, and no more once Run has returned.
type Options struct {
	URL      string
	Login    []nats.Option
	Servers  []string
	Services []string
	Clock    clock.Clock
	SignedIn func(server string)
	Cut      func(Cut)
}

// Closer holds a connection to each server of the hub while Run runs, and looks over them.
type Closer struct {
	o    Options
	lost chan struct{}
	work sync.WaitGroup

	mu      sync.Mutex
	held    map[string]*nats.Conn
	kicks   map[connectionID]time.Time
	dialErr error
	replies []Reply
	ended   bool
}

// New is a closer of the hub that o describes. It refuses a list of servers that is empty, or that
// holds a name twice or an empty one, since no connections could ever cover it.
func New(o Options) (*Closer, error) {
	if len(o.Servers) == 0 {
		return nil, errors.New("closer: no server is named, so a look that heard no answer would finish every row")
	}
	for i, name := range o.Servers {
		if name == "" || slices.Contains(o.Servers[:i], name) {
			return nil, fmt.Errorf("closer: the servers %q hold an empty name or one twice", o.Servers)
		}
	}
	return &Closer{o: o, lost: make(chan struct{}, 1), held: map[string]*nats.Conn{}, kicks: map[connectionID]time.Time{}}, nil
}

// Run holds a connection to each server until ctx ends. It dials the hub until each server has one,
// closes one that lands on a server that has one already, and dials again once one is lost. After five
// tries for each server it waits a second and then pauses, and Look works with what there is. A pause
// ends early when another connection is lost.
//
// The first pause is a second, also after a loss, since a broker that has just started refuses each
// sign-in at once. Each next one is twice as long, up to half a minute while the closer holds a
// connection, over which Look reaches each other server too. While it holds none, nothing is cut, and a
// hub that is back has to be rid of an ended connection within ten seconds. Of these a dial that hangs as
// the hub comes back takes two, the wait and the pause three, the next dial up to two and the time until
// the next look two, so a pause is then never longer than two.
func (c *Closer) Run(ctx context.Context) {
	defer c.end()
	pause := redialWait
	for {
		for range triesPerServer * len(c.o.Servers) {
			if ctx.Err() != nil || len(c.unheld()) == 0 {
				break
			}
			c.dial()
		}
		if c.o.Clock.Sleep(ctx, redialWait) != nil {
			return
		}
		pause = c.awaitRedial(ctx, pause)
	}
}

func (c *Closer) awaitRedial(ctx context.Context, pause time.Duration) (next time.Duration) {
	var over <-chan time.Time
	if unheld := len(c.unheld()); unheld > 0 {
		if unheld == len(c.o.Servers) {
			pause = min(pause, hublessPause)
		}
		timer := c.o.Clock.NewTimer(pause)
		defer timer.Stop()
		over = timer.C()
	}
	select {
	case <-over:
		return min(2*pause, redialPause)
	case <-c.lost:
	case <-ctx.Done():
	}
	return redialWait
}

func (c *Closer) dial() {
	conn, err := natsconn.Connect(c.o.URL, append(slices.Clip(c.o.Login), nats.NoReconnect(), nats.ClosedHandler(c.drop))...)
	c.mu.Lock()
	c.dialErr = err
	if err != nil {
		c.mu.Unlock()
		return
	}
	name := conn.ConnectedServerName()
	wanted := slices.Contains(c.o.Servers, name) && c.held[name] == nil
	if wanted {
		c.held[name] = conn
	}
	c.mu.Unlock()
	if !wanted {
		conn.Close()
		return
	}
	c.o.SignedIn(name)
}

func (c *Closer) drop(conn *nats.Conn) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for name, held := range c.held {
		if held != conn {
			continue
		}
		delete(c.held, name)
		select {
		case c.lost <- struct{}{}:
		default:
		}
	}
}

func (c *Closer) unheld() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.without(c.held)
}

func (c *Closer) without(held map[string]*nats.Conn) []string {
	return slices.DeleteFunc(slices.Clone(c.o.Servers), func(server string) bool { return held[server] != nil })
}

func (c *Closer) end() {
	c.mu.Lock()
	c.ended = true
	held := slices.Collect(maps.Values(c.held))
	c.mu.Unlock()
	for _, conn := range held {
		conn.Close()
	}
	c.work.Wait()
}

func (c *Closer) spawn(work func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.ended {
		c.work.Go(work)
	}
}
