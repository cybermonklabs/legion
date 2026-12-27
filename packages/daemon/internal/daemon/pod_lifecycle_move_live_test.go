//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	podLifeMoveScope  = "kind proves ordering only; target-runtime proof stays open"
	podLifeRepointing = "supervise: the process is alive at a stale address; replacing it with one at the current address"
)

var podLifeMovedVariables = map[string]string{
	"stream": "--connect",
	"daemon": "LEGION_DAEMON_URL",
	"envoy":  "ENVOY_URL",
	"nats":   "ENVOY_NATS_URL",
}

type podLifeMove struct {
	addr, variable string
	service        string
	old, now       *podLifeRoute
	oldURL, newURL string
	movedAt        time.Time
	probes         int
}

func (p *podLife) moveStepRuns() map[string]func(*upgradeStep) {
	return map[string]func(*upgradeStep){
		"give-the-moved-address-a-route-the-driver-owns":          p.routeMovedAddress,
		"the-turn-ends-over-the-old-route-before-one-replacement": p.moveReachable,
		"the-pod-and-claim-outlast-a-move-with-no-route":          p.moveDisconnected,
		"the-moved-address-replaces-the-idle-process":             p.moveIdle,
	}
}

func podLifeMovedAddress(arm string) (string, bool) {
	rest, isMove := strings.CutPrefix(arm, "move-")
	addr, _, named := strings.Cut(rest, "-")
	_, known := podLifeMovedVariables[addr]
	return addr, isMove && named && known
}

type podLifeRoute struct {
	port   int
	held   *net.TCPListener
	socket *os.File
	bytes  atomic.Int64

	mu      sync.Mutex
	target  string
	serving bool
	closed  bool
	carried int
	open    []net.Conn
}

func (p *podLife) holdRoute(daemonOwned bool) *podLifeRoute {
	held, port := heldPort(p.t, p.bind)
	route := &podLifeRoute{port: port, held: held}
	if daemonOwned {
		socket, err := held.File()
		if err != nil {
			p.t.Fatalf("take the socket of port %d: %v", port, err)
		}
		route.socket = socket
	}
	p.t.Cleanup(route.close)
	return route
}

func (rt *podLifeRoute) local() string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(rt.port)) }

func (rt *podLifeRoute) forward(target string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.target = target
	if !rt.serving && !rt.closed {
		rt.serving = true
		go rt.serve()
	}
}

func (rt *podLifeRoute) serve() {
	for {
		in, err := rt.held.Accept()
		if err != nil {
			return
		}
		go rt.pipe(in)
	}
}

func (rt *podLifeRoute) pipe(in net.Conn) {
	rt.mu.Lock()
	target := rt.target
	rt.mu.Unlock()
	out, err := net.DialTimeout("tcp", target, 10*time.Second)
	rt.mu.Lock()
	if err != nil || rt.closed {
		rt.mu.Unlock()
		_ = in.Close()
		if err == nil {
			_ = out.Close()
		}
		return
	}
	rt.carried++
	rt.open = append(rt.open, in, out)
	rt.mu.Unlock()
	go rt.copy(out, in)
	go rt.copy(in, out)
}

type podLifeCounted struct {
	w io.Writer
	n *atomic.Int64
}

func (c podLifeCounted) Write(b []byte) (int, error) {
	n, err := c.w.Write(b)
	c.n.Add(int64(n))
	return n, err
}

func (rt *podLifeRoute) copy(dst, src net.Conn) {
	_, _ = io.Copy(podLifeCounted{w: dst, n: &rt.bytes}, src)
	_ = dst.Close()
	_ = src.Close()
}

func (rt *podLifeRoute) close() {
	rt.mu.Lock()
	rt.closed = true
	open := rt.open
	rt.open = nil
	rt.mu.Unlock()
	_ = rt.held.Close()
	if rt.socket != nil {
		_ = rt.socket.Close()
	}
	for _, conn := range open {
		_ = conn.Close()
	}
}

func (rt *podLifeRoute) stats() (int, int64) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.carried, rt.bytes.Load()
}

func (rt *podLifeRoute) refused() error {
	conn, err := net.DialTimeout("tcp", rt.local(), 2*time.Second)
	if err == nil {
		_ = conn.Close()
		return fmt.Errorf("port %d still takes connections", rt.port)
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("port %d answered %v, not a refusal", rt.port, err)
	}
	return nil
}

func (rt *podLifeRoute) reaches() error {
	before, _ := rt.stats()
	conn, err := net.DialTimeout("tcp", rt.local(), 5*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	if !testwait.Holds(10*time.Second, 100*time.Millisecond, func() bool {
		carried, _ := rt.stats()
		return carried > before
	}) {
		return fmt.Errorf("a connection to port %d reached no listener behind it within 10s", rt.port)
	}
	return nil
}

func podLifeNamedURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return raw
	}
	return u.Scheme + "://" + u.Host
}

func (p *podLife) withPort(s *upgradeStep, raw string, port int) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		s.fail("UNKNOWN: the %s address %q is no URL the driver can put behind a port of its own", p.move.addr, raw)
	}
	u.Host = net.JoinHostPort(p.host, strconv.Itoa(port))
	return u.String()
}

func (p *podLife) movedURL() string {
	r := p.upgradeRun
	switch p.move.addr {
	case "stream":
		return "tcp://" + net.JoinHostPort(r.host, strconv.Itoa(r.streamPort))
	case "daemon":
		return "http://" + net.JoinHostPort(r.host, strconv.Itoa(r.apiPort))
	case "envoy":
		return r.listener
	}
	return r.natsURL
}

func (p *podLife) takeRoute(s *upgradeStep) *podLifeRoute {
	r := p.upgradeRun
	m := &p.move
	switch m.addr {
	case "stream":
		route := p.holdRoute(true)
		r.streamSocket, r.streamPort = route.socket, route.port
		return route
	case "daemon":
		route := p.holdRoute(true)
		r.apiSocket, r.apiPort = route.socket, route.port
		return route
	}
	route := p.holdRoute(false)
	route.forward(m.service)
	if m.addr == "envoy" {
		r.listener = p.withPort(s, r.listener, route.port)
	} else {
		r.natsURL = p.withPort(s, r.natsURL, route.port)
	}
	return route
}

func (p *podLife) routeMovedAddress(s *upgradeStep) {
	r := p.upgradeRun
	addr, ok := podLifeMovedAddress(p.arm)
	if !ok {
		s.fail("the arm %s names no address the driver moves", p.arm)
	}
	m := &p.move
	m.addr, m.variable = addr, podLifeMovedVariables[addr]
	switch addr {
	case "envoy":
		m.service = podLifeHostOf(s, r.listener)
	case "nats":
		m.service = podLifeHostOf(s, r.natsURL)
	}
	m.old = p.takeRoute(s)
	m.oldURL = p.movedURL()
	behind := "the daemon's own listener"
	if m.service != "" {
		behind = m.service
	}
	s.note("pods are handed the %s address %s (%s) at port %d, which the driver holds in front of %s; %s", addr, m.oldURL, m.variable, m.old.port,
		behind, podLifeMoveScope)
}

func podLifeHostOf(s *upgradeStep, raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		s.fail("UNKNOWN: the service address %q names no host and port", raw)
	}
	return u.Host
}

func (p *podLife) moveAddress(s *upgradeStep, reachable bool) {
	r := p.upgradeRun
	m := &p.move
	m.now = p.takeRoute(s)
	m.newURL = p.movedURL()
	old := "has no route: it refuses connections"
	if reachable {
		m.old.forward(m.now.local())
		old = fmt.Sprintf("forwards each connection to the new listener at port %d", m.now.port)
	} else {
		m.old.close()
		if err := m.old.refused(); err != nil {
			s.fail("UNKNOWN: the old %s address %s must have no route after the move: %v", m.addr, m.oldURL, err)
		}
	}
	r.boot(s, r.images[0])
	if reachable {
		if err := m.old.reaches(); err != nil {
			s.fail("UNKNOWN: the old %s address %s does not reach the new listener at %s: %v", m.addr, m.oldURL, m.newURL, err)
		}
		m.probes = 1
	}
	s.note("the daemon stopped at %s and booted handing the %s address %s; the old address %s %s", m.movedAt.Format(time.RFC3339Nano),
		m.addr, m.newURL, m.oldURL, old)
}

type podLifeAddressRecord struct {
	Generation uint64 `json:"generation"`
	Addresses  []struct {
		Variable string `json:"variable"`
		Name     string `json:"name"`
	} `json:"addresses"`
}

func (p *podLife) addressRecord(sandbox string) (podLifeAddressRecord, error) {
	var record podLifeAddressRecord
	slot, ok := p.implementer.Slot()
	if !ok {
		return record, fmt.Errorf("the claim %s names no slot", p.implementer)
	}
	ctx, cancel := context.WithTimeout(p.t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "kubectl", "--kubeconfig", p.kubeconfig, "--context", p.kubeContext, "-n", podLifeNamespace,
		"get", "sandboxes.agents.x-k8s.io", sandbox, "-o", "json")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return record, fmt.Errorf("read Sandbox %s: %v: %s", sandbox, err, stderr.Bytes())
	}
	var object struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(out, &object); err != nil {
		return record, fmt.Errorf("decode Sandbox %s: %w", sandbox, err)
	}
	key := "legion.dev/addresses-" + string(slot)
	held, ok := object.Metadata.Annotations[key]
	if !ok {
		return record, fmt.Errorf("the Sandbox %s holds no %s", sandbox, key)
	}
	if err := json.Unmarshal([]byte(held), &record); err != nil {
		return record, fmt.Errorf("decode %s of Sandbox %s: %w", key, sandbox, err)
	}
	return record, nil
}

func (p *podLife) processHolds(s *upgradeStep, c supervise.Claim, want string) (string, bool) {
	r := p.upgradeRun
	m := p.move
	if c.Locator == nil || c.Locator.Sandbox == nil {
		return "no process", false
	}
	loc := c.Locator.Sandbox
	if m.addr == "stream" {
		for _, pod := range r.livePods(s, r.issue) {
			if pod.UID != loc.PodUID {
				continue
			}
			for _, container := range pod.spec.Containers {
				if at := slices.Index(container.Command, m.variable); at >= 0 && at+1 < len(container.Command) {
					held := container.Command[at+1]
					return fmt.Sprintf("pod %s %s %s", pod.UID, m.variable, held), podLifeNamedURL(held) == podLifeNamedURL(want)
				}
			}
			return "pod " + pod.UID + " with no " + m.variable, false
		}
		return "no live pod " + loc.PodUID, false
	}
	record, err := p.addressRecord(loc.Name)
	if err != nil {
		return err.Error(), false
	}
	if record.Generation != loc.Generation {
		return fmt.Sprintf("Sandbox %s records the addresses of generation %d, not %d", loc.Name, record.Generation, loc.Generation), false
	}
	for _, held := range record.Addresses {
		if held.Variable == m.variable {
			return fmt.Sprintf("generation %d in pod %s %s %s", loc.Generation, loc.PodUID, held.Variable, held.Name), held.Name == podLifeNamedURL(want)
		}
	}
	return fmt.Sprintf("generation %d with no %s", loc.Generation, m.variable), false
}

func podLifeIncarnation(c supervise.Claim) string {
	if c.Locator == nil {
		return "(none)"
	}
	return c.Locator.Incarnation
}

func (p *podLife) moveSetup(s *upgradeStep, held bool) (supervise.Claim, int) {
	r := p.upgradeRun
	m := &p.move
	if held {
		if ok, read := p.active(s, "running turn"); !ok {
			s.fail("UNKNOWN: the implementer's turn is not running at the move: %s", read)
		}
	} else {
		p.awaitIdle(s)
	}
	c := r.storedWorker(s)
	pods := r.livePods(s, r.issue)
	suspended := p.suspendedSince(0, r.pod1.Sandbox)
	if c.Locator == nil || c.Locator.Sandbox == nil || c.Locator.Sandbox.PodUID != r.pod1.UID || len(pods) != 1 || pods[0].UID != r.pod1.UID || suspended {
		s.fail("UNKNOWN: before the move the implementer's process is %+v, the issue runs %+v, and the daemon suspended Sandbox %s: %t; want pod %s alone, as it came up, holding the process",
			c.Locator, pods, r.pod1.Sandbox, suspended, r.pod1.UID)
	}
	if _, open := c.OpenTurn(); open != held {
		s.fail("UNKNOWN: before the move the stored turn of %s is open %t, want %t", r.implementer, open, held)
	}
	holds, ok := p.processHolds(s, c, m.oldURL)
	if !ok {
		s.fail("UNKNOWN: process %s does not hold the %s address the arm moves, %s: %s", podLifeIncarnation(c), m.addr, m.oldURL, holds)
	}
	launches := r.launches(r.implementer)
	s.note("before the move: process %s (claim generation %d, %d launches) in pod %s, the only pod of %s, turn open %t, holds %s",
		podLifeIncarnation(c), c.Generation, launches, r.pod1.UID, r.issue, held, holds)
	return c, launches
}

func (p *podLife) restartOnMovedAddress(s *upgradeStep, reachable bool) (podLifeWindow, int) {
	r := p.upgradeRun
	firstOp := r.kubePosition()
	r.d.stop()
	p.move.movedAt = time.Now().UTC()
	w := p.window()
	p.moveAddress(s, reachable)
	return w, firstOp
}

func (p *podLife) moveEvidence(s *upgradeStep, w podLifeWindow, firstOp int) string {
	r := p.upgradeRun
	var proxied []string
	for _, op := range p.kubeOpsSince(firstOp) {
		if strings.HasSuffix(op.Path, "/sandboxes/"+r.pod1.Sandbox) || strings.HasSuffix(op.Path, "/pods/"+r.pod1.Name) {
			proxied = append(proxied, fmt.Sprintf("%s %s at %s (%d)", op.Action, op.Path, op.At.Format(time.RFC3339Nano), op.Status))
		}
	}
	var audited []string
	tally := p.auditSince(s, w)
	for _, act := range slices.Concat(tally.actsOn("sandboxes", r.pod1.Sandbox, "patch", "delete"), tally.actsOn("pods", r.pod1.Name, "delete")) {
		audited = append(audited, fmt.Sprintf("%s %s %s by %s at %s", act.Verb, act.Resource, act.Name, act.User, act.At.Format(time.RFC3339Nano)))
	}
	var repoints []string
	for _, line := range p.logged(s, p.currentBoot(), podLifeRepointing) {
		repoints = append(repoints, fmt.Sprintf("%v %v", line["time"], line["detail"]))
	}
	carried, moved := p.move.old.stats()
	return fmt.Sprintf("the driver's proxy record %v; the API server audited %v; the gate's suspensions %+v; the boot's repoints %q; the old route carried %d connections, %d bytes",
		proxied, audited, p.gate.suspensionsSince(p.move.movedAt), repoints, carried, moved)
}

func (p *podLife) moveTook(s *upgradeStep, w podLifeWindow, firstOp int, before supervise.Claim, launches int) string {
	r := p.upgradeRun
	var took []string
	if p.suspendedSince(firstOp, r.pod1.Sandbox) {
		took = append(took, "the driver's proxy recorded the daemon's suspension of Sandbox "+r.pod1.Sandbox)
	}
	tally := p.auditSince(s, w)
	deletes := slices.DeleteFunc(tally.actsOn("sandboxes", r.pod1.Sandbox, "delete"), func(act podLifeAuditAct) bool { return act.User != podLifeDaemonUsername })
	if pods := tally.actsOn("pods", r.pod1.Name, "create", "delete"); len(deletes)+len(pods) != 0 {
		took = append(took, fmt.Sprintf("the API server audited %+v", slices.Concat(deletes, pods)))
	}
	if r.podGone(s, r.pod1) {
		took = append(took, "pod "+r.pod1.UID+" is gone")
	}
	if now := r.storedWorker(s); podLifeIncarnation(now) != podLifeIncarnation(before) {
		took = append(took, fmt.Sprintf("the implementer's process is %s, was %s", podLifeIncarnation(now), podLifeIncarnation(before)))
	}
	if n := r.launches(r.implementer); n != launches {
		took = append(took, fmt.Sprintf("the implementer has %d launches, %d at the move", n, launches))
	}
	return strings.Join(took, ", ")
}

func (p *podLife) holdOverMove(s *upgradeStep, w podLifeWindow, firstOp int, before supervise.Claim, launches int) {
	m := p.move
	p.watchNoRead(s, w, podLifeStartWindow, "the observation window while the implementer's turn runs over the moved "+m.addr+" address", func() {
		if took := p.moveTook(s, w, firstOp, before, launches); took != "" {
			s.fail("the moved %s address replaced the implementer's process while its turn ran: %s; %s; %s", m.addr, took, p.siblingSeen(s, "running turn"),
				p.moveEvidence(s, w, firstOp))
		}
		if ok, read := p.active(s, "running turn"); !ok {
			s.fail("the implementer's turn ended after the %s address moved, before the driver ended it: %s; %s; %s", m.addr, read,
				p.siblingSeen(s, "running turn"), p.moveEvidence(s, w, firstOp))
		}
	})
}

func podLifeOutcomeAfter(c supervise.Claim, generation, sequence uint64) bool {
	return slices.ContainsFunc(c.TurnOutcomes, func(o supervise.TurnOutcome) bool { return o.Generation == generation && o.Sequence > sequence })
}

func podLifeNewestSequence(c supervise.Claim) uint64 {
	var newest uint64
	for _, o := range c.TurnOutcomes {
		if o.Generation == c.Generation {
			newest = max(newest, o.Sequence)
		}
	}
	return newest
}

func (p *podLife) moveReachable(s *upgradeStep) {
	r := p.upgradeRun
	m := &p.move
	before, launches := p.moveSetup(s, true)
	w, firstOp := p.restartOnMovedAddress(s, true)
	p.holdOverMove(s, w, firstOp, before, launches)
	s.note("for %s after the move process %s kept its turn in pod %s, with no suspension and no launch", podLifeStartWindow, podLifeIncarnation(before), r.pod1.UID)
	sequence := podLifeNewestSequence(before)
	ended := p.endActivity(s, "running turn")
	var closed supervise.Claim
	s.await(5*time.Minute, "the end of the implementer's turn to arrive after the driver ended it", func() (bool, string) {
		closed = r.storedWorker(s)
		reported := podLifeOutcomeAfter(closed, before.Generation, sequence)
		if !reported {
			if took := p.moveTook(s, w, firstOp, before, launches); took != "" {
				s.fail("the moved %s address replaced the implementer's process before the end of its turn arrived: %s; %s", m.addr, took, p.moveEvidence(s, w, firstOp))
			}
		}
		return reported && closed.LastTurnEnd.After(ended), fmt.Sprintf("last turn end %s, outcomes %+v", closed.LastTurnEnd.Format(time.RFC3339Nano), closed.TurnOutcomes)
	})
	carried, moved := m.old.stats()
	s.note("the driver ended the turn at %s; the turn closed at %s with an outcome of generation %d after sequence %d; the old route has carried %d connections and %d bytes",
		ended.Format(time.RFC3339Nano), closed.LastTurnEnd.Format(time.RFC3339Nano), before.Generation, sequence, carried, moved)
	if m.addr == "stream" && carried <= m.probes {
		s.fail("the end of the turn arrived, but the old stream route carried no connection beside the driver's probe, so it did not come over the old route")
	}
	var now supervise.Claim
	s.await(5*time.Minute, "one replacement of the implementer's process at the new address after the end of its turn", func() (bool, string) {
		now = r.storedWorker(s)
		if podLifeIncarnation(now) == podLifeIncarnation(before) {
			return false, "the process is still " + podLifeIncarnation(now)
		}
		holds, ok := p.processHolds(s, now, m.newURL)
		return ok, holds
	})
	quiet := time.Now().Add(podLifeQuietWindow)
	s.await(podLifeQuietWindow+time.Minute, "the quiet window after the replacement", func() (bool, string) {
		n := r.launches(r.implementer)
		if n > launches+1 {
			s.fail("after the end of the turn the daemon launched the implementer %d times, want exactly one replacement: %s", n-launches, p.moveEvidence(s, w, firstOp))
		}
		if c := r.storedWorker(s); podLifeIncarnation(c) != podLifeIncarnation(now) {
			s.fail("the replacement process %s was itself replaced by %s: %s", podLifeIncarnation(now), podLifeIncarnation(c), p.moveEvidence(s, w, firstOp))
		}
		return n == launches+1 && !time.Now().Before(quiet), fmt.Sprintf("%d launches since the move", n-launches)
	})
	suspensions := p.gate.suspensionsSince(m.movedAt)
	if len(suspensions) > 1 || slices.ContainsFunc(suspensions, func(c podLifeCaught) bool { return c.At.Before(closed.LastTurnEnd) }) {
		s.fail("the daemon suspended Sandbox %s %d times after the move, at %+v; want at most one, after the turn closed at %s", r.pod1.Sandbox, len(suspensions),
			suspensions, closed.LastTurnEnd.Format(time.RFC3339Nano))
	}
	if m.addr == "stream" {
		if deleted := p.requireAuditedDelete(s, w, r.pod1); deleted.At.Before(closed.LastTurnEnd) {
			s.fail("the API server audited the delete of pod %s at %s, before the turn closed at %s", r.pod1.UID, deleted.At.Format(time.RFC3339Nano),
				closed.LastTurnEnd.Format(time.RFC3339Nano))
		}
	}
	holds, _ := p.processHolds(s, now, m.newURL)
	s.note("after the end of the turn the daemon replaced process %s once, with %s (%s); %s; %s", podLifeIncarnation(before), podLifeIncarnation(now), holds,
		p.moveEvidence(s, w, firstOp), podLifeMoveScope)
	p.noRead(s, w)
}

func (p *podLife) moveDisconnected(s *upgradeStep) {
	r := p.upgradeRun
	before, launches := p.moveSetup(s, true)
	w, firstOp := p.restartOnMovedAddress(s, false)
	p.holdOverMove(s, w, firstOp, before, launches)
	s.note("for %s after the %s address moved, with no route to the old one, process %s kept its turn in pod %s and claim %s stayed %s, with no suspension and no launch; %s",
		podLifeStartWindow, p.move.addr, podLifeIncarnation(before), r.pod1.UID, r.implementer, r.storedWorker(s).State, podLifeMoveScope)
	p.noRead(s, w)
}

func (p *podLife) moveIdle(s *upgradeStep) {
	r := p.upgradeRun
	m := &p.move
	before, launches := p.moveSetup(s, false)
	w, firstOp := p.restartOnMovedAddress(s, true)
	var now supervise.Claim
	s.await(5*time.Minute, "the daemon to replace the idle process at the moved "+m.addr+" address", func() (bool, string) {
		now = r.storedWorker(s)
		if podLifeIncarnation(now) == podLifeIncarnation(before) {
			return false, "the process is still " + podLifeIncarnation(now)
		}
		holds, ok := p.processHolds(s, now, m.newURL)
		return ok, holds
	})
	holds, _ := p.processHolds(s, now, m.newURL)
	podReplaced := now.Locator.Sandbox.PodUID != r.pod1.UID
	if podReplaced {
		s.await(5*time.Minute, "pod "+r.pod1.UID+" to go after the replacement", func() (bool, string) {
			return p.uidGone(s, r.pod1), r.pod1.UID
		})
		p.requireAuditedDelete(s, w, r.pod1)
	}
	s.note("the daemon replaced the idle process %s with %s (%s; launches %d, then %d; pod replaced %t); %s; %s", podLifeIncarnation(before), podLifeIncarnation(now),
		holds, launches, r.launches(r.implementer), podReplaced, p.moveEvidence(s, w, firstOp), podLifeMoveScope)
	p.noRead(s, w)
}
