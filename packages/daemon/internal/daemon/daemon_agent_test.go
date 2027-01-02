package daemon

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// tells gives the machine of a claim the events that the reports of its agent's launcher raise, each after the last
// one is decided.
func (d *daemon) tells(token claim.Token, events ...supervise.Event) {
	d.t.Helper()
	d.settles(token)
	m, release, found, err := d.sup.Load().MachineOf(context.Background(), token)
	if err != nil || !found {
		d.t.Fatalf("read the machine of %s: found %t, %v", token, found, err)
	}
	defer release()
	for _, ev := range events {
		if err := m.Handle(context.Background(), ev); err != nil {
			d.t.Fatalf("handle %T for %s: %v", ev, token, err)
		}
	}
}

// settles waits until the machine of a claim has decided each event that it was given.
func (d *daemon) settles(token claim.Token) {
	d.t.Helper()
	m, release, found, err := d.sup.Load().MachineOf(context.Background(), token)
	if err != nil || !found {
		d.t.Fatalf("read the machine of %s: found %t, %v", token, found, err)
	}
	defer release()
	testwait.Returns(d.t, "the decisions in flight of "+string(token)+" to end", m.Wait)
}

// registers connects the launch of a claim, and its launcher says that its agent opened session.
func (d *daemon) registers(token claim.Token, generation uint64, session string) {
	d.t.Helper()
	d.tells(token, supervise.StreamHello{Claim: token, Generation: generation},
		supervise.RequestRegister{Claim: token, Generation: generation, Session: session,
			PluginContract: api.DaemonAPIVersion(), Launcher: true})
}

// answers registers the agent of a launch under session, and the agent is ready.
func (d *daemon) answers(token claim.Token, generation uint64, session string) {
	d.t.Helper()
	d.registers(token, generation, session)
	d.tells(token, supervise.RequestReady{Claim: token, Generation: generation, Session: session, Launcher: true})
}

// joins is answers for a launch that may no longer stand: it says whether the daemon took the agent.
func (d *daemon) joins(token claim.Token, generation uint64, session string) bool {
	d.t.Helper()
	d.settles(token)
	m, release, found, err := d.sup.Load().MachineOf(context.Background(), token)
	if err != nil || !found {
		d.t.Fatalf("read the machine of %s: found %t, %v", token, found, err)
	}
	defer release()
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: generation},
		supervise.RequestRegister{Claim: token, Generation: generation, Session: session, PluginContract: api.DaemonAPIVersion(), Launcher: true},
		supervise.RequestReady{Claim: token, Generation: generation, Session: session, Launcher: true},
	} {
		if m.Handle(context.Background(), ev) != nil {
			return false
		}
	}
	return true
}
