//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	keyedTakeoverCoolSpan = 20 * time.Second
	keyedTakeoverBoot     = 2 * time.Minute
)

//nolint:paralleltest // fixtureenv.Live changes the process environment.
func TestARefusalOfATakeoverCopyOfAnUnreadTaskLeavesItOwedLive(t *testing.T) {
	p := newKeyedTaskPane(t)
	nonce := "KEYED-TAKEOVER-" + randomSuffix(t)
	began := time.Now()
	first := p.stored()
	former, before := first.Session, first.Generation
	frozen := p.freezePane()
	killed := false
	t.Cleanup(func() {
		if !killed {
			keyedTakeoverKill(frozen)
		}
	})

	p.deliver(nonce)
	stored := p.awaitUnreadPublish(nonce, former)
	if testwait.Holds(2*time.Second, 50*time.Millisecond, func() bool { _, taken := p.cardAfter(0, stored.EventID); return taken }) {
		t.Fatalf("setup: frozen session %s took card %s of %s", former, stored.EventID, stored.DeliveryID)
	}
	p.note("the listener stored %s under key %s as event %s for frozen session %s at generation %d; no card of it reached the pane",
		stored.DeliveryID, stored.DedupeKey, stored.EventID, former, stored.Generation)

	if status, body := p.operatorWithin(3*time.Minute, "suspend", nil); status != http.StatusOK && status != http.StatusAccepted {
		t.Fatalf("setup: operator suspend of %s returned %d %s", p.token, status, body)
	}
	if !testwait.Holds(3*time.Minute, 100*time.Millisecond, func() bool {
		pane := p.rt.current(p.token)
		return p.stored().State == supervise.StateSuspended && (pane == nil || !pane.running())
	}) {
		t.Fatalf("setup: %s did not reach suspended with its shim gone: state %s", p.token, p.stored().State)
	}
	keyedTakeoverKill(frozen)
	killed = true
	if !testwait.Holds(15*time.Second, 50*time.Millisecond, func() bool { return keyedTakeoverGone(frozen) }) {
		t.Fatalf("setup: the frozen processes %v of session %s did not end after SIGKILL", frozen, former)
	}
	if d := p.stored().Pending; d == nil || d.ID != stored.DeliveryID || d.EventID != stored.EventID || !d.ConfirmedAt.IsZero() {
		t.Fatalf("setup: the suspended claim must still owe %s unconfirmed under event %s: pending %s", stored.DeliveryID, stored.EventID, keyedTaskPendingText(d))
	}
	if status, body := p.operatorWithin(time.Minute, "forget-session", api.ForgetSessionRequest{Session: former}); status != http.StatusOK {
		t.Fatalf("setup: operator forget-session of %s returned %d %s", former, status, body)
	}
	if c := p.stored(); c.Session != "" || c.Abandoned.Session != former {
		t.Fatalf("setup: after forget-session the claim records session %q and abandoned %q, want none and %s", c.Session, c.Abandoned.Session, former)
	}
	p.note("session %s was killed without reading event %s; the operator suspended %s and forgot the session", former, stored.EventID, p.token)

	gate := &keyedTakeoverGate{delivery: stored.DeliveryID, after: before, open: make(chan struct{})}
	hold := keyedTaskGate(gate.hold)
	p.publish.gate.Store(&hold)
	p.front.holdNext.Store(true)
	start := keyedTakeoverLines(t, p.rpcLog)
	launched := len(p.rt.LaunchesOf(p.token))
	if status, body := p.operatorWithin(time.Minute, "resume", nil); status != http.StatusOK && status != http.StatusAccepted {
		t.Fatalf("setup: operator resume of %s returned %d %s", p.token, status, body)
	}
	if !testwait.Holds(time.Minute, 20*time.Millisecond, func() bool {
		pane := p.rt.current(p.token)
		return len(p.rt.LaunchesOf(p.token)) > launched && pane != nil && pane.running()
	}) {
		t.Fatalf("setup: the resume of %s started no pane", p.token)
	}
	coolUntil := time.Now().Add(keyedTakeoverCoolSpan)
	p.writeCool(2, coolUntil)
	var c supervise.Claim
	if !testwait.Holds(keyedTakeoverBoot, 100*time.Millisecond, func() bool {
		c = p.stored()
		return c.Session != "" && c.Session != former && c.Generation > before
	}) {
		t.Fatalf("setup: no fresh session registered for %s after the resume: session %q generation %d", p.token, c.Session, c.Generation)
	}
	p.session = c.Session
	var cooled time.Time
	if !testwait.Holds(30*time.Second, 20*time.Millisecond, func() bool {
		var ok bool
		cooled, ok = p.cooledFor(2)
		return ok
	}) || cooled.Before(coolUntil.Truncate(time.Millisecond)) {
		t.Fatalf("setup: the new pane's router did not cool its route until %s (cooled %s)", coolUntil.UTC().Format(time.RFC3339Nano), cooled.UTC().Format(time.RFC3339Nano))
	}
	p.note("session %s registered for %s at generation %d, replacing %s; its route is cooled until %s",
		p.session, p.token, c.Generation, former, cooled.UTC().Format(time.RFC3339Nano))

	var card keyedTaskCard
	if !testwait.Holds(keyedTakeoverBoot, 50*time.Millisecond, func() bool {
		var ok bool
		card, ok = p.cardAfter(start, stored.EventID)
		return ok
	}) {
		status, holder := p.roleHolder()
		t.Fatalf("setup: session %s took no card of event %s within %s; superseding publications held: %s; role holder %d %+v; pending %s",
			p.session, stored.EventID, keyedTakeoverBoot, gate, status, holder, keyedTaskPendingText(p.stored().Pending))
	}
	if card.key == "" || keyedTaskStamped(card.key, stored.DedupeKey) || !strings.Contains(card.key, "agent.takeover.") {
		t.Fatalf("setup: session %s took event %s with dedupe key %q, want the listener's takeover key, not legion-task:%s", p.session, stored.EventID, card.key, stored.DedupeKey)
	}
	if !testwait.Holds(15*time.Second, 50*time.Millisecond, func() bool { return p.runEndedAfter(card.line) }) {
		t.Fatalf("setup: the run of session %s that took takeover card %s did not end", p.session, stored.EventID)
	}
	if !testwait.Holds(10*time.Second, 50*time.Millisecond, func() bool { return gate.held() > 0 }) {
		t.Fatalf("setup: the daemon made no publication of %s at a generation above %d before session %s took takeover card %s; pending %s",
			stored.DeliveryID, before, p.session, stored.EventID, keyedTaskPendingText(p.stored().Pending))
	}
	opened := gate.release()
	status, holder := p.roleHolder()
	p.note("RPC line %d: session %s took the takeover copy of %s: event %s, key %s; its run ended; the listener names holder %s (status %d); %s held before %s",
		card.line, p.session, stored.DeliveryID, stored.EventID, card.key, holder.Holder, status, gate, opened.UTC().Format(time.RFC3339Nano))

	var report *keyedTaskReport
	select {
	case report = <-p.front.held:
	case <-time.After(15 * time.Second):
		t.Fatalf("setup: no turn report of session %s reached the daemon front within 15s of its takeover run", p.session)
	}
	if report.Generation != c.Generation || report.Outcome != "refused" || !report.Unprompted || report.HTTPStatus != 0 {
		t.Fatalf("setup: the plugin of session %s reported outcome %s (unprompted %t, HTTP status %d, generation %d) for card %s, want an unprompted refusal with no status at generation %d",
			p.session, report.Outcome, report.Unprompted, report.HTTPStatus, report.Generation, stored.EventID, c.Generation)
	}
	if n := p.model.turnsHolding(nonce); n != 0 {
		t.Fatalf("setup: %d model requests carried %s; the takeover run must end before its first request", n, stored.DeliveryID)
	}
	p.note("the plugin reported outcome %s, generation %d, sequence %d, carried %q; the store before it: %s",
		report.Outcome, report.Generation, report.Sequence, report.Carried, keyedTaskPendingText(p.stored().Pending))
	report.release <- struct{}{}
	if !testwait.Holds(2*time.Second, 20*time.Millisecond, func() bool { return p.front.forwarded(report) }) {
		t.Fatal("setup: the front did not forward the takeover run's report to the daemon")
	}
	testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool { answer, _ := p.front.answer(report); return answer != 0 })
	answer, answeredAt := p.front.answer(report)
	forwardAt := p.front.forwardedAt(report)

	var kept *supervise.Delivery
	retired := ""
	var reoffer keyedTaskCard
	found := testwait.Holds(keyedTaskRetryWindow, 100*time.Millisecond, func() bool {
		if cards := p.reoffers(stored.DeliveryID, card.line, forwardAt); len(cards) > 0 {
			reoffer = cards[0]
			return true
		}
		switch d := p.stored().Pending; {
		case d == nil || d.ID != stored.DeliveryID:
			if retired == "" {
				retired = keyedTaskPendingText(d)
			}
		case kept == nil && retired == "" && !d.Ran && d.ConfirmedAt.IsZero() && d.ProviderErrorRetries == 1:
			held := *d
			kept = &held
		}
		return false
	})
	if !found || kept == nil || retired != "" {
		p.note("the daemon answered the takeover run's report %d at %s; pending since: %s; kept owed with one charged retry: %t; retired: %q; re-offer reached session %s: %t",
			answer, answeredAt.UTC().Format(time.RFC3339Nano), keyedTaskPendingText(p.stored().Pending), kept != nil, retired, p.session, found)
		p.noteTakeoverRecords(stored.DeliveryID, began)
		p.confirmedFirstControl(3)
		t.Fatalf("FAIL takeover-refusal-not-owed: session %s took the takeover copy of %s (event %s, key %s) and refused it before any model request (carried %q); the daemon answered %d; kept owed with one charged retry: %t; retired: %q; re-offer within %s: %t",
			p.session, stored.DeliveryID, stored.EventID, card.key, report.Carried, answer, kept != nil, retired, keyedTaskRetryWindow, found)
	}
	if report.Carried != stored.EventID {
		t.Fatalf("the refusal names %q, want the actual event %s of the takeover card", report.Carried, stored.EventID)
	}
	if reoffer.At.Before(cooled) {
		t.Fatalf("setup: the re-offer of %s was published at %s, before the route warmed at %s", stored.DeliveryID, reoffer.At.UTC().Format(time.RFC3339Nano), cooled.UTC().Format(time.RFC3339Nano))
	}
	p.note("the store kept %s owed after the refusal: %s; re-offer card %s (key %s) reached session %s at RPC line %d",
		stored.DeliveryID, keyedTaskPendingText(kept), reoffer.EventID, reoffer.DedupeKey, p.session, reoffer.line)
	if !testwait.Holds(keyedTaskDrainWindow, 100*time.Millisecond, func() bool {
		return p.model.turnsHolding(nonce) > 0 && p.stored().Pending == nil && p.runEndedAfter(reoffer.line) &&
			!keyedTaskRunOpen(readMidTurnFrames(t, p.rpcLog))
	}) {
		t.Fatalf("drain: session %s did not answer and retire %s: pending %s, model requests carrying it %d",
			p.session, stored.DeliveryID, keyedTaskPendingText(p.stored().Pending), p.model.turnsHolding(nonce))
	}
	accepted := func() []keyedTaskCard { return p.reoffers(stored.DeliveryID, card.line, time.Time{}) }
	if testwait.Holds(liveSettle, 50*time.Millisecond, func() bool { return len(accepted()) > 1 }) || len(accepted()) != 1 {
		p.noteTakeoverRecords(stored.DeliveryID, began)
		t.Fatalf("drain: %d more cards of %s reached session %s after the takeover, want the one refusal retry", len(accepted()), stored.DeliveryID, p.session)
	}
	p.noteTakeoverRecords(stored.DeliveryID, began)
}

type keyedTakeoverGate struct {
	delivery string
	after    uint64
	open     chan struct{}

	mu       sync.Mutex
	opened   time.Time
	attempts []keyedTakeoverAttempt
}

type keyedTakeoverAttempt struct {
	arrived    time.Time
	generation uint64
	forwarded  time.Time
	abandoned  bool
}

func (g *keyedTakeoverGate) hold(req *http.Request, task rigTask, payload string) bool {
	var named struct {
		Generation uint64 `json:"generation"`
	}
	_ = json.Unmarshal([]byte(payload), &named)
	if task.DeliveryID != g.delivery || named.Generation <= g.after {
		return true
	}
	g.mu.Lock()
	at := len(g.attempts)
	g.attempts = append(g.attempts, keyedTakeoverAttempt{arrived: time.Now(), generation: named.Generation})
	g.mu.Unlock()
	select {
	case <-g.open:
		g.mu.Lock()
		g.attempts[at].forwarded = time.Now()
		g.mu.Unlock()
		return true
	case <-req.Context().Done():
		g.mu.Lock()
		g.attempts[at].abandoned = true
		g.mu.Unlock()
		return false
	}
}

func (g *keyedTakeoverGate) held() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, a := range g.attempts {
		if g.opened.IsZero() || a.arrived.Before(g.opened) {
			n++
		}
	}
	return n
}

func (g *keyedTakeoverGate) release() time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.opened = time.Now()
	close(g.open)
	return g.opened
}

func (g *keyedTakeoverGate) String() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	parts := make([]string, 0, len(g.attempts))
	for _, a := range g.attempts {
		end := "held"
		switch {
		case a.abandoned:
			end = "abandoned by the daemon before any forward"
		case !a.forwarded.IsZero():
			end = "forwarded at " + a.forwarded.UTC().Format(time.RFC3339Nano)
		}
		parts = append(parts, fmt.Sprintf("generation %d arrived %s %s", a.generation, a.arrived.UTC().Format(time.RFC3339Nano), end))
	}
	return fmt.Sprintf("%d superseding publications [%s]", len(g.attempts), strings.Join(parts, "; "))
}

func (p *keyedTaskPane) freezePane() []int {
	p.t.Helper()
	pane := p.rt.current(p.token)
	if pane == nil || !pane.running() {
		p.t.Fatalf("setup: the runtime records no running pane of %s", p.token)
	}
	pids := keyedTakeoverDescendants(pane.pid)
	agent := 0
	for _, pid := range pids {
		if line := keyedTakeoverCmdline(pid); strings.Contains(line, "--extension") && strings.Contains(line, "rpc") {
			agent = pid
		}
	}
	if len(pids) == 0 || agent == 0 {
		p.t.Fatalf("setup: UNKNOWN: the walk of /proc under shim pid %d found %d processes %v and no Oh My Pi process; the pane cannot be frozen", pane.pid, len(pids), pids)
	}
	for _, pid := range pids {
		_ = syscall.Kill(pid, syscall.SIGSTOP)
	}
	if !testwait.Holds(5*time.Second, 20*time.Millisecond, func() bool {
		for _, pid := range pids {
			if state, _, ok := keyedTakeoverStat(pid); ok && state != "T" && state != "t" && state != "Z" {
				return false
			}
		}
		return true
	}) {
		p.t.Fatalf("setup: the processes %v under shim pid %d did not all stop", pids, pane.pid)
	}
	p.note("froze session %s's pane: SIGSTOP to %d processes under shim pid %d, Oh My Pi pid %d (%s); the shim still runs",
		p.session, len(pids), pane.pid, agent, keyedTakeoverCmdline(agent))
	return pids
}

func (p *keyedTaskPane) awaitUnreadPublish(nonce, holder string) paneTask {
	p.t.Helper()
	var task paneTask
	if !testwait.Holds(30*time.Second, 50*time.Millisecond, func() bool {
		for _, sent := range p.envoy.tasksTo(p.token) {
			if strings.Contains(sent.Message, nonce) {
				task = sent
				return true
			}
		}
		return false
	}) {
		p.t.Fatalf("setup: the daemon published no copy of %s to the listener within 30s; pending %s", nonce, keyedTaskPendingText(p.stored().Pending))
	}
	if task.Status != http.StatusOK || task.Holder != holder || task.EventID == "" || task.Duplicate {
		p.t.Fatalf("setup: the listener answered the publish of %s with status %d holder %q event %q duplicate %t, want a new copy stored for frozen session %s",
			task.DeliveryID, task.Status, task.Holder, task.EventID, task.Duplicate, holder)
	}
	if !testwait.Holds(15*time.Second, 50*time.Millisecond, func() bool {
		d := p.stored().Pending
		return d != nil && d.ID == task.DeliveryID && d.EventID == task.EventID && d.ConfirmedAt.IsZero()
	}) {
		p.t.Fatalf("setup: the daemon did not record event %s of %s as its unconfirmed publication: pending %s",
			task.EventID, task.DeliveryID, keyedTaskPendingText(p.stored().Pending))
	}
	return task
}

func (p *keyedTaskPane) cardAfter(line int, eventID string) (keyedTaskCard, bool) {
	p.t.Helper()
	keys := keyedTaskCardKeys(p.t, p.rpcLog)
	for _, f := range readMidTurnFrames(p.t, p.rpcLog) {
		if f.line > line && f.isCard(eventID) {
			card := keyedTaskCard{line: f.line, key: keys[f.line]}
			card.EventID = eventID
			return card, true
		}
	}
	return keyedTaskCard{}, false
}

func (p *keyedTaskPane) reoffers(delivery string, after int, since time.Time) []keyedTaskCard {
	p.t.Helper()
	var found []keyedTaskCard
	for _, c := range p.cards(delivery) {
		if c.line > after && c.At.After(since) {
			found = append(found, c)
		}
	}
	return found
}

func (p *keyedTaskPane) operatorWithin(span time.Duration, verb string, body any) (int, []byte) {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), span)
	defer cancel()
	return p.d.requestUnder(ctx, http.MethodPost, "/legion/v1/operator/claims/"+string(p.token)+"/"+verb, body, true)
}

func (p *keyedTaskPane) writeCool(seq int, until time.Time) {
	p.t.Helper()
	trigger := filepath.Join(p.coolDir, "cool")
	writeProofFile(p.t, trigger+".next", fmt.Sprintf("%d %d\n", seq, until.UnixMilli()))
	if err := os.Rename(trigger+".next", trigger); err != nil {
		p.t.Fatal(err)
	}
}

func (p *keyedTaskPane) cooledFor(seq int) (time.Time, bool) {
	body, err := os.ReadFile(filepath.Join(p.coolDir, "cooled"))
	if err != nil {
		return time.Time{}, false
	}
	fields := strings.Fields(string(body))
	if len(fields) != 2 || fields[0] != strconv.Itoa(seq) {
		return time.Time{}, false
	}
	end, err := strconv.ParseInt(fields[1], 10, 64)
	return time.UnixMilli(end), err == nil
}

func (p *keyedTaskPane) noteTakeoverRecords(delivery string, since time.Time) {
	for _, task := range p.envoy.tasksTo(p.token) {
		if task.DeliveryID == delivery {
			p.note("publish of %s at %s: generation %d key %s status %d holder %q event %q duplicate %t",
				delivery, task.At.UTC().Format(time.RFC3339Nano), task.Generation, task.DedupeKey, task.Status, task.Holder, task.EventID, task.Duplicate)
		}
	}
	records := p.daemon.matching(func(r loggedRecord) bool { return r.Attrs["delivery"] == delivery && !r.at.Before(since) })
	for i, r := range records {
		if i == 40 {
			p.note("daemon: %d more records name %s", len(records)-i, delivery)
			break
		}
		p.note("daemon %s: %s eventID=%v key=%v attempt=%v", r.at.UTC().Format(time.RFC3339Nano), r.Message, r.Attrs["eventID"], r.Attrs["key"], r.Attrs["attempt"])
	}
}

func (f *keyedTaskFront) forwardedAt(report *keyedTaskReport) time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return report.forwardAt
}

func keyedTakeoverLines(t *testing.T, path string) int {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Count(body, []byte{'\n'})
}

func keyedTakeoverDescendants(root int) []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	children := map[int][]int{}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		if state, ppid, ok := keyedTakeoverStat(pid); ok && state != "Z" {
			children[ppid] = append(children[ppid], pid)
		}
	}
	var found []int
	for queue := []int{root}; len(queue) > 0; queue = queue[1:] {
		for _, child := range children[queue[0]] {
			found = append(found, child)
			queue = append(queue, child)
		}
	}
	return found
}

func keyedTakeoverStat(pid int) (string, int, bool) {
	body, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", 0, false
	}
	at := bytes.LastIndexByte(body, ')')
	if at < 0 {
		return "", 0, false
	}
	fields := strings.Fields(string(body[at+1:]))
	if len(fields) < 2 {
		return "", 0, false
	}
	ppid, err := strconv.Atoi(fields[1])
	return fields[0], ppid, err == nil
}

func keyedTakeoverCmdline(pid int) string {
	body, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(bytes.ReplaceAll(body, []byte{0}, []byte{' '})))
}

func keyedTakeoverKill(pids []int) {
	for _, pid := range pids {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

func keyedTakeoverGone(pids []int) bool {
	for _, pid := range pids {
		if state, _, ok := keyedTakeoverStat(pid); ok && state != "Z" {
			return false
		}
	}
	return true
}
