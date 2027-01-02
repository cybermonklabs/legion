// Package closer lists the connections of the NATS hub and ends those of a record that has ended.
//
// It knows no cause and no database. Its caller gives each look the open rows, each a record as the hub
// shows it among a connection's labels and the time since the row was found, and learns what still stands
// in the way of each. A connection is its row's where it began before the row was found, by the age that
// its own server gives it, so no two clocks have to agree. A look can also ask which servers hold a
// connection of a session, and it ends none for that.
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

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/natsconn"
)

const (
	triesPerServer = 5
	redialWait     = time.Second
	redialPause    = 30 * time.Second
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
// once since it has one there. Unnamed is told the name of each server that let the closer in and that
// Servers lacks, once for each name.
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
	Unnamed  func(server string)
	Cut      func(Cut)
}

// Closer holds a connection to each server of the hub while Run runs, and looks over them.
type Closer struct {
	o       Options
	lost    chan struct{}
	unnamed map[string]bool
	work    sync.WaitGroup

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
	return &Closer{o: o, lost: make(chan struct{}, 1), unnamed: map[string]bool{}, held: map[string]*nats.Conn{}, kicks: map[connectionID]time.Time{}}, nil
}

// Run holds a connection to each server until ctx ends. It dials the hub until each server has one,
// closes one that lands on a server that has one already, and dials again once one is lost. After five
// tries for each server it waits a second and then pauses, and Look works with what there is. A pause
// ends early when another connection is lost.
//
// The first pause is a second, also after a loss, since a broker that has just started refuses each
// sign-in at once. Each next one is twice as long, up to half a minute while the closer holds a
// connection, over which Look reaches each other server too.
//
// While it holds none, the first dial that fails ends the tries and each pause is a second, so a hub that
// refuses the closer is asked once in two seconds. Nothing is cut then, and a hub that takes sign-ins
// again has to be rid of an ended connection within ten seconds. A dial has two seconds to open its
// connection and two more to sign in. One that is under way at that moment can fail in the half that it is
// in alone, so within two seconds. The wait and the pause take two, the next dial less than four and the
// time until the next look two at most: together less than ten.
func (c *Closer) Run(ctx context.Context) {
	defer c.end()
	pause := redialWait
	for {
		for range triesPerServer * len(c.o.Servers) {
			if ctx.Err() != nil || len(c.unheld()) == 0 {
				break
			}
			if err := c.dial(); err != nil && len(c.unheld()) == len(c.o.Servers) {
				break
			}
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
			pause = redialWait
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

func (c *Closer) dial() error {
	conn, err := natsconn.Connect(c.o.URL, append(slices.Clip(c.o.Login), nats.NoReconnect(), nats.ClosedHandler(c.drop))...)
	c.mu.Lock()
	c.dialErr = err
	if err != nil {
		c.mu.Unlock()
		return err
	}
	name := conn.ConnectedServerName()
	named := slices.Contains(c.o.Servers, name)
	kept := named && c.held[name] == nil
	if kept {
		c.held[name] = conn
	}
	c.mu.Unlock()
	if kept {
		c.o.SignedIn(name)
		return nil
	}
	conn.Close()
	// A connection that its server has ended by now tells no name.
	if name != "" && !named && !c.unnamed[name] {
		c.unnamed[name] = true
		c.o.Unnamed(name)
	}
	return nil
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
