// The connections the listener's own durable's fresh generations are granted on. A listener beside
// Dispatch holds Dispatch's credential, whose grant reaches its durable's fixed name alone; the auth
// service grants each fresh generation's calls to a connection named for that generation
// (natsgrant.ParseDispatchConnection): listener-intake/<machine id>/<generation> creates it, reads
// it, binds it and acknowledges its messages, and listener-cleanup/<machine id>/<generation> reads
// and deletes a retired one. So in the fresh mode every call on a generation goes on such a
// connection, opened beside the listener's client (bus.Client.Sibling) with its credential, for
// every listener whatever its grant. The durable's fixed name is no generation: its calls, the read
// and the delete Step 0 makes when it settles a convert's open replace of it, go on the listener's
// own client (durableServer), whose grant decides them. A listener's own grant (natsgrant.Listener)
// holds both; Dispatch's holds the fixed name's read and no delete of it (natsgrant.listenerGrant,
// natsgrant.Dispatch), so on that grant Step 0's delete of the fixed name is refused.

package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

// generationAdmittedWithin bounds the wait for a generation's connection to be admitted. The auth
// service answers within its two-second budget; a connection not admitted by then is refused, and
// the call that needed it fails with nothing changed.
const generationAdmittedWithin = 5 * time.Second

// durableConns are the connections of one listener client's durable's generations, by physical
// name: the intake connection of each generation the listener reserved, created or binds.
type durableConns struct {
	client  *bus.Client
	durable string

	mu     sync.Mutex
	byName map[string]*bus.Client
	// subscriber is the connection the listener last bound its durable on, nil before the first
	// bind (subscribed): the connection whose subscription health is the durable's.
	subscriber *bus.Client
}

// durableConnsKey keys the registry by the listener's client and its durable's logical name.
type durableConnsKey struct {
	client  *bus.Client
	durable string
}

// listenerDurableConns is every listener client's durableConns.
var listenerDurableConns sync.Map

// connsOf is client's durableConns for durable. The registry forgets the entry once client stops,
// so a process that connects a client again keeps no entry, and no closed connection, of the
// stopped one.
func connsOf(client *bus.Client, durable string) *durableConns {
	key := durableConnsKey{client, durable}
	if conns, ok := listenerDurableConns.Load(key); ok {
		return conns.(*durableConns)
	}
	conns, loaded := listenerDurableConns.LoadOrStore(key, &durableConns{
		client: client, durable: durable, byName: map[string]*bus.Client{},
	})
	if !loaded {
		go func() {
			<-client.Stopped()
			listenerDurableConns.Delete(key)
		}()
	}
	return conns.(*durableConns)
}

// subscribed records conn as the connection the durable is bound on.
func (d *durableConns) subscribed(conn *bus.Client) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.subscriber = conn
}

// subscriberOK reports whether the connection the durable is bound on still holds that
// subscription (bus.Client.SubOK); false before the first bind.
func (d *durableConns) subscriberOK() bool {
	subscriber := d.subscriptionClient()
	return subscriber != nil && subscriber.SubOK()
}

func (d *durableConns) subscriptionClient() *bus.Client {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.subscriber
}

// drainAll drains every intake connection of every durable of client by deadline, so a delivery
// still in its handler acknowledges before the process exits: the listener's shutdown runs it
// before it drains client, through which the handlers publish, and gives client what remains of
// the one stopClientDrain both drains share (shutdownListener). A connection whose share is gone by
// its turn is closed instead.
func drainAll(client *bus.Client, deadline time.Time) []error {
	var conns []*bus.Client
	listenerDurableConns.Range(func(key, value any) bool {
		if key.(durableConnsKey).client == client {
			d := value.(*durableConns)
			d.mu.Lock()
			for _, conn := range d.byName {
				conns = append(conns, conn)
			}
			d.mu.Unlock()
		}
		return true
	})
	var errs []error
	for _, conn := range conns {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			conn.Close()
			continue
		}
		if err := conn.Drain(remaining); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

// machine is the listener's machine id in its durable's spelling (bus.ListenerSpelling), the token
// the durable's name carries after consumernames.ListenerDurablePrefix: the auth service matches
// it against the spelling of its entry's machine id, and grants the generations of the durable
// bus.ListenerDurable makes of that id (natsgrant.DispatchIntake's entries).
func (d *durableConns) machine() string {
	return strings.TrimPrefix(d.durable, consumernames.ListenerDurablePrefix)
}

// generation is physical's generation, or "" for a name that is no generation of the durable.
func (d *durableConns) generation(physical string) string {
	generation, ok := strings.CutPrefix(physical, d.durable+"~")
	if !ok || generation == "" || strings.Contains(generation, "~") {
		return ""
	}
	return generation
}

// open opens the connection called name beside the listener's client and waits, up to
// generationAdmittedWithin or ctx's end, for the hub to admit it.
func (d *durableConns) open(ctx context.Context, name string) (*bus.Client, error) {
	conn, err := d.client.Sibling(name)
	if err != nil {
		return nil, fmt.Errorf("connect %s: %w", name, err)
	}
	if err := conn.AwaitAdmitted(ctx, name, generationAdmittedWithin); err != nil {
		return nil, err
	}
	return conn, nil
}

// intake is the intake connection of the generation physical names, opened when there is none.
func (d *durableConns) intake(ctx context.Context, physical string) (*bus.Client, error) {
	d.mu.Lock()
	conn := d.byName[physical]
	d.mu.Unlock()
	if conn != nil {
		return conn, nil
	}
	generation := d.generation(physical)
	if generation == "" {
		return nil, fmt.Errorf("consumer names: %s is no generation of %s", physical, d.durable)
	}
	conn, err := d.open(ctx, natsgrant.ListenerIntakeConnection(d.machine(), generation, ""))
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if held := d.byName[physical]; held != nil {
		conn.Close()
		return held, nil
	}
	d.byName[physical] = conn
	return conn, nil
}

// held is the intake connection the listener holds for physical, nil with none.
func (d *durableConns) held(physical string) *bus.Client {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.byName[physical]
}

// cleanup opens the connection that reads and deletes the retired generation physical names; its
// caller closes it.
func (d *durableConns) cleanup(ctx context.Context, physical string) (*bus.Client, error) {
	generation := d.generation(physical)
	if generation == "" {
		return nil, fmt.Errorf("consumer names: %s is no generation of %s", physical, d.durable)
	}
	return d.open(ctx, natsgrant.ListenerCleanupConnection(d.machine(), generation))
}

// keepOnly closes every intake connection but those of the names kept.
func (d *durableConns) keepOnly(keep ...string) {
	d.mu.Lock()
	var closing []*bus.Client
	for name, conn := range d.byName {
		if !slices.Contains(keep, name) {
			closing = append(closing, conn)
			delete(d.byName, name)
		}
	}
	d.mu.Unlock()
	for _, conn := range closing {
		conn.Close()
	}
}

// reserved is consumernames.Config.Reserved: a candidate is reserved, so its intake connection
// opens now, before the protocol creates it, and every other connection the listener holds but its
// old one's is closed: the protocol reserves a candidate only when the record selects none, or
// one the server no longer holds, so none of them delivers any more. A connection the hub does not
// admit ends the call with nothing created.
func (d *durableConns) reserved(ctx context.Context, _ string, op consumernames.Op) error {
	d.keepOnly(op.Candidate, op.Old)
	_, err := d.intake(ctx, op.Candidate)
	return err
}
