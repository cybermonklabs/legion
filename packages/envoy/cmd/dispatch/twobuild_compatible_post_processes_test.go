//go:build twobuild

package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
)

const copiesTookHold = "took the publisher hold"

type interchangeRow struct {
	name        string
	hosts       copiesHosts
	first, then func(c *copiesCase)
}

func (r *copiesRig) interchange(t *testing.T, name string, from, to *dispatchProcess, rows []interchangeRow) {
	t.Helper()
	type turned struct {
		interchangeRow
		c     *copiesCase
		ready bool
	}
	t.Run(name, func(t *testing.T) {
		from.WaitForOutput(t, copiesTookHold)
		r.serves(from)
		var cases []*turned
		for _, row := range rows {
			row.hosts.each(func(host string, current bool) {
				one := &turned{interchangeRow: row}
				one.name += "/" + host
				if current || r.older != nil {
					one.c = r.newCase(t, current)
					one.c.keeper = t
				}
				cases = append(cases, one)
			})
		}
		t.Run("before", func(t *testing.T) {
			for _, one := range cases {
				t.Run(one.name, func(t *testing.T) {
					if one.c == nil {
						olderHostBuild(t)
					}
					one.c.t = t
					one.first(one.c)
					one.ready = true
				})
			}
		})
		stop(t, from)
		to.WaitForOutput(t, copiesTookHold)
		r.serves(to)
		t.Run("after", func(t *testing.T) {
			for _, one := range cases {
				t.Run(one.name, func(t *testing.T) {
					if one.c == nil {
						olderHostBuild(t)
					}
					if !one.ready {
						t.Fatal("the part of this case before the change of process did not end")
					}
					one.c.t = t
					one.then(one.c)
				})
			}
		})
	})
}

func (r *copiesRig) startMeasured(t *testing.T, executable twoBuildExecutable) *dispatchProcess {
	t.Helper()
	process := executable.start(t, databaseURLOf(t, r.database), dispatchOptions{
		NATSURL: r.outbox.URL(), SkipProvision: true, SigningKey: multiprocessSigningKey, Env: r.dispatchEnv(t),
	})
	waitTwoBuildHealthy(t, process)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch's output:\n%s", process.Output.String())
		}
	})
	return process
}

func TestFormCopiesAcrossTwoProcesses(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 3)
	executable := currentTwoBuildExecutable(t)
	rig := newCopiesServers(t)
	rig.letsACasePutOffASend(t)
	a := rig.startMeasured(t, executable)
	a.WaitForOutput(t, copiesTookHold)
	b := rig.startMeasured(t, executable)
	rig.migrate(t)
	rows := []interchangeRow{
		{name: "FC15/(3)", first: func(c *copiesCase) {
			c.s = c.claimant("S")
			btw := c.sending(c.s.target(), "btw", 1, sendLost)
			c.post = c.comment("btw", c.s.target())
			c.endsUnanswered(btw, c.post, 1)
		}, then: func(c *copiesCase) {
			c.retry(c.post, c.s.target(), "steer")
			c.attemptReads(c.post, c.s.target(), 2, "sent steer")
			c.s.expectOn("btw, its copy and the Retry",
				[]string{"btw@S#1", "copy created [btw@S#1]", "steer@S#2 retry"},
				[]string{"btw@S#1", "steer@S#2 retry"})
		}},
		{name: "FC15/(7)", first: func(c *copiesCase) {
			c.s = c.claimant("S")
			btw := c.sending(c.s.target(), "btw", 1, sendHeld)
			c.post = c.comment("btw", c.s.target())
			c.endsUnanswered(btw, c.post, 1)
			btw.landHeld(c.t)
		}, then: func(c *copiesCase) {
			c.retry(c.post, c.s.target(), "steer")
			c.attemptReads(c.post, c.s.target(), 2, "sent steer")
			c.s.expectOn("the copy, then btw, then the Retry",
				[]string{"copy created [btw@S#1]", "btw@S#1", "steer@S#2 retry"},
				[]string{"copy created [btw@S#1]", "steer@S#2 retry"})
		}},
		{name: "FC15/(8)", first: func(c *copiesCase) {
			c.s = c.session("S")
			c.s.role = c.routeRole("R")
			c.routes(c.s.role)
			c.sending(c.s.target(), "btw", 1, sendRefused)
			c.post = c.comment("btw", c.s.target())
			c.attemptReads(c.post, c.s.target(), 1, "failed btw")
			c.idle()
		}, then: func(c *copiesCase) {
			c.retry(c.post, c.s.target(), "steer")
			c.attemptReads(c.post, c.s.target(), 2, "sent steer")
			c.s.takes(c.s.role)
			c.s.expect("the Retry, then the role's copy", "steer@S#2 retry", "copy created []")
		}},
		{name: "IC1/one list for a role's copy", hosts: onTheRecorder, first: func(c *copiesCase) {
			c.s = c.session("S")
			c.s.role, c.payload = c.routeRole("R"), c.newText()
			c.routes(c.s.role)
			lane := c.copiesRig.holdCopies(c.t, bus.KeptRoleSubject(c.s.role), c.payload)
			btw := c.sending(c.s.target(), "btw", 1, sendLost)
			c.post = c.commentWith(map[string]any{"body": c.payload}, "btw", c.s.target())
			c.tried(btw, c.post)
			c.expire(c.post, c.s.target(), 1, "btw")
			kept := lane.refuse()
			c.putOffEvent(c.post)
			c.payload = envelopePayload(c.t, kept)
			c.retry(c.post, c.s.target(), "steer")
			c.attemptReads(c.post, c.s.target(), 2, "sent steer")
		}, then: func(c *copiesCase) {
			lane := c.copiesRig.holdCopies(c.t, bus.KeptRoleSubject(c.s.role), c.post)
			c.due(c.post)
			kept := lane.next()
			if again := envelopePayload(c.t, kept); again != c.payload {
				c.t.Errorf("the role's copy is %s from the first process and %s from the second, want the same bytes", c.payload, again)
			}
			lane.store(kept, kept.Data)
			c.idle()
			c.s.takes(c.s.role)
			c.s.expect("the sends, then the copy that names the first alone", "btw@S#1", "steer@S#2 retry", "copy created [btw@S#1]")
		}},
		{name: "IC1/one event id for a try after the first edit", hosts: onTheRecorder, first: func(c *copiesCase) {
			c.s = c.session("S")
			c.held = c.sending(c.s.target(), "steer", 1, sendLost, sendUnavailable)
			c.post = c.comment("steer", c.s.target())
			c.tried(c.held, c.post)
			c.edit(c.post)
		}, then: func(c *copiesCase) {
			c.held.becomes(sendTaken)
			c.due(c.post)
			c.attemptReads(c.post, c.s.target(), 1, "sent steer duplicate")
			c.requireOneSend(c.post, 1)
			c.s.expect("one frame", "steer@S#1")
		}},
		{name: "IC1/a send with an unknown result, then refused", hosts: onTheRecorder, first: func(c *copiesCase) {
			c.s = c.claimant("S")
			c.held = c.sending(c.s.target(), "btw", 1, sendLost, sendUnavailable)
			c.post = c.comment("btw", c.s.target())
			c.tried(c.held, c.post)
		}, then: func(c *copiesCase) {
			c.held.becomes(sendRefused)
			c.due(c.post)
			c.attemptReads(c.post, c.s.target(), 1, "failed btw")
			c.s.expect("btw and the copy that names it", "btw@S#1", "copy created [btw@S#1]")
		}},
		{name: "IC1/one number for a Retry after an edit", hosts: onTheRecorder, first: func(c *copiesCase) {
			c.s = c.session("S")
			c.post = c.comment("steer", c.s.target())
			c.attemptReads(c.post, c.s.target(), 1, "sent steer")
			c.edit(c.post)
			c.held = c.sending(c.s.target(), "steer", 2, sendLostIfNew, sendLostIfNew, sendUnavailable)
			c.retry(c.post, c.s.target(), "steer")
			c.held.awaitTries(c.t, 2)
			c.tried(c.held, c.post)
		}, then: func(c *copiesCase) {
			c.held.becomes(sendTaken)
			c.due(c.post)
			c.attemptReads(c.post, c.s.target(), 2, "sent steer duplicate")
			c.requireOneSend(c.post, 2)
			c.s.expect("the Retry once, with its number", "steer@S#1", "steer@S#2 retry n2 v1")
		}},
	}
	rig.interchange(t, "A then B", a, b, rows)
	a = rig.startMeasured(t, executable)
	rig.interchange(t, "B then A", b, a, rows)
}

func (c *copiesCase) requireOneSend(post string, attempt int) {
	c.t.Helper()
	first, last := "", ""
	for _, send := range c.front.sentOf(post) {
		if send.attempt != attempt || attempt > 1 && send.delivery.RetryNumber == nil {
			continue
		}
		last = jsonBody(c.t, send.delivery)
		if first == "" {
			first = last
		}
	}
	if first == "" || first != last {
		c.t.Errorf("attempt %d goes out as %q from the first process and %q from the second, want one send", attempt, first, last)
	}
}

func TestFormCopiesBesideTheBuildBeforeTheBase(t *testing.T) {
	t.Parallel()
	builds := newTwoBuildsOf(t, openPinnedBuild(t, compatibleBasePredecessorVariable, compatibleBasePredecessor,
		"compatible-base predecessor", "COMPATIBLE_BASE_PREDECESSOR_COMMIT of packages/envoy/scripts/dispatch-build-pins.txt"))
	dispatchSlots.reserve(t, 3)
	rig := copiesServersOn(t, builds.database, builds.nats)
	rig.letsACasePutOffASend(t)
	earlier := func() *dispatchProcess {
		env := rig.dispatchEnv(t)
		delete(env, "DISPATCH_LISTENER_ACCOUNTS")
		return builds.startPrevious(t, env)
	}
	before := earlier()
	before.WaitForOutput(t, copiesTookHold)
	base := builds.startCurrent(t, rig.dispatchEnv(t))
	rows := []interchangeRow{{name: "FC17", first: func(c *copiesCase) {
		c.s = c.session("S")
		c.post = c.comment("btw", c.s.target())
		c.attemptReads(c.post, c.s.target(), 1, "sent btw")
	}, then: func(c *copiesCase) {
		c.retry(c.post, c.s.target(), "steer")
		c.attemptReads(c.post, c.s.target(), 2, "sent steer duplicate")
		c.s.expect("a comment on a database that release 1 has not migrated", "unmarked btw@S#1")
	}}}
	rig.interchange(t, "the build before, then the base", before, base, rows)
	before = earlier()
	rig.interchange(t, "the base, then the build before", base, before, rows)
}
