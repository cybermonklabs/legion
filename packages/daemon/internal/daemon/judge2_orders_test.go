package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// j2Agent is an agent that takes its tasks by command: the root's architect or its tester.
type j2Agent struct {
	name  string
	role  claim.Role
	token claim.Token
	told  []j2Told
	entry int64
	task  string
}

// j2Told names a record of what an agent was told: of its own as the root's architect, or as the holder of an issue.
type j2Told struct {
	issue    string
	audience record.DesignAudience
}

// j2News is what a message tells: for each record the version, and for each the number of the opening.
type j2News map[string]int

func (n j2News) of(kind string, told j2Told) int {
	return n[kind+" of "+told.issue+"'s "+string(told.audience)]
}

func (n j2News) add(kind, issue string, audience record.DesignAudience, number int) {
	n[kind+" of "+issue+"'s "+string(audience)] = number
}

type j2Heard struct {
	row       int64
	key       string
	agent     *j2Agent
	text      string
	news      j2News
	lost      bool
	confirmed bool
}

type j2Tried struct{ text, key string }

type j2Own struct {
	agent   *j2Agent
	words   string
	entry   int64
	start   int64
	refused bool
}

type j2Begun struct {
	row  record.OutboxRow
	err  error
	sent bool
}

type j2Orders struct {
	*newsPathRig
	seed     uint64
	rnd      *rand.Rand
	agents   []*j2Agent
	order    []string
	wrong    []string
	heard    []*j2Heard
	own      []*j2Own
	begun    []j2Begun
	news     map[claim.Token][]byte
	running  int64
	lose     int
	refuse   error
	noLook   map[*j2Agent]bool
	half     map[int64]bool // starts that ran and whose end was never written
	tried    map[int64][]j2Tried
	opened   int               // how many messages were heard before the gate last opened
	losing   bool              // the first answer to each text is lost
	byRole   map[*j2Agent]bool // whom the workflow told of the last opening itself, in a message to the role
	reopens  bool              // after an end that is not written, the gate closes and opens again at the same version
	again    int64             // the row whose end was just not written
	failing  map[string]bool   // not nil: the first end after each text is not written; the texts whose end was
	approved int
	latest   int
	words    int
	logs     *syncBuffer
	gateMove bool
}

func j2New(t *testing.T, seed uint64, withChild bool) *j2Orders {
	t.Helper()
	members := []pathMember{{key: pathRoot, at: phase.Implementing}}
	if withChild {
		members = append(members, pathMember{key: pathChild, parent: pathRoot, at: phase.Reviewing})
	}
	r := newNewsPathRig(t, 4, members...)
	o := &j2Orders{newsPathRig: r, seed: seed, rnd: rand.New(rand.NewPCG(seed, 8609)), news: map[claim.Token][]byte{},
		noLook: map[*j2Agent]bool{}, half: map[int64]bool{}, tried: map[int64][]j2Tried{}, approved: 4, latest: 4, logs: &syncBuffer{}}
	r.runner.log = slog.New(slog.NewTextHandler(o.logs, nil))
	r.told(pathRoot, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 4)
	st := r.sup.deps.Store.(*store.Store)
	checks := &workflowRuntime{pool: r.pool, records: r.records, engine: r.engine, dispatchProject: "LEGION", gatedSteps: r.runner.gatedSteps, log: quietLogger()}
	r.sup.deps.TaskByCommand = func(c supervise.Claim) bool { return supervise.TaskByCommand(c, true, true) }
	r.sup.deps.StopRow, r.sup.deps.LiftStop = outboxStopRow(st), st.LiftClaimStop
	r.sup.deps.LookHolds, r.sup.deps.WaitTaskCurrent = checks.lookHolds, checks.waitTaskCurrent
	r.sup.deps.RetroWakeHolds, r.sup.deps.RetroAfterCloseHolds = checks.retroWakeHolds, checks.retroAfterCloseHolds
	render := r.sup.deps.DesignNews
	r.sup.deps.DesignNews = func(ctx context.Context, c supervise.Claim, d supervise.Delivery) (string, []byte, error) {
		task, news, err := render(ctx, c, d)
		o.news[c.Token] = news
		return task, news, err
	}
	r.runner.reportSender = o.send
	architect := &j2Agent{name: "architect", role: claim.RoleArchitect, token: mustClaimToken(t, pathRoot, claim.RoleArchitect), told: []j2Told{{pathRoot, record.AudienceArchitect}}}
	tester := &j2Agent{name: "tester", role: claim.RoleTester, token: mustClaimToken(t, pathRoot, claim.RoleTester), told: []j2Told{{pathRoot, record.AudienceHolder}}, entry: 1}
	if withChild {
		r.told(pathChild, record.AudienceHolder, 4)
		r.complete(pathChild)
		if at := readIssue(t, r.pool, pathChild).Phase; at != phase.Accepting {
			t.Fatalf("UNKNOWN: the child stands in %s, want accepting", at)
		}
		architect.told = append(architect.told, j2Told{pathChild, record.AudienceHolder})
	}
	o.agents = []*j2Agent{architect, tester}
	return o
}

func (o *j2Orders) note(format string, args ...any) {
	o.order = append(o.order, fmt.Sprintf(format, args...))
}

func (o *j2Orders) bad(format string, args ...any) {
	o.wrong = append(o.wrong, fmt.Sprintf(format, args...)+fmt.Sprintf(" [after event %d]", len(o.order)))
}

func (o *j2Orders) report() {
	o.t.Helper()
	if len(o.wrong) == 0 {
		return
	}
	var said strings.Builder
	for _, h := range o.heard {
		fmt.Fprintf(&said, "\n  row %d key %s to %s: %v lost=%t confirmed=%t: %.160q", h.row, h.key, h.agent.name, h.news, h.lost, h.confirmed, h.text)
	}
	logs := strings.Split(o.logs.String(), "\n")
	if len(logs) > 60 {
		logs = logs[len(logs)-60:]
	}
	o.t.Fatalf("seed %d: %s\norder:\n  %s\nheard:%s\nlog:\n%s", o.seed, strings.Join(o.wrong, "\n"), strings.Join(o.order, "\n  "), said.String(), strings.Join(logs, "\n"))
}

func (o *j2Orders) facts() (facts record.NewsFacts) {
	o.t.Helper()
	o.inTx(func(tx pgx.Tx) (err error) {
		facts, err = record.TreeNewsFacts(o.ctx, o.records, tx, o.runner.gatedSteps, pathRoot)
		return err
	})
	return facts
}

func (o *j2Orders) send(_ context.Context, msg notify.Message) error {
	var to *j2Agent
	for _, a := range o.agents {
		if machine, found := o.sup.Machine(a.token); found && machine.Published().Session == msg.Target {
			to = a
		}
	}
	if to == nil {
		o.bad("a message went to the session %q of no agent", msg.Target)
		return nil
	}
	if tried := o.tried[o.running]; len(tried) > 0 {
		last := tried[len(tried)-1]
		if last.text == msg.Text && last.key != msg.IdempotencyKey {
			o.bad("row %d sends the same text under another key, %s after %s: %q", o.running, msg.IdempotencyKey, last.key, msg.Text)
		}
		if last.text != msg.Text && slices.ContainsFunc(tried, func(before j2Tried) bool { return before.key == msg.IdempotencyKey }) {
			o.bad("row %d sends other words under the key %s of a text before: %q", o.running, msg.IdempotencyKey, msg.Text)
		}
	}
	o.tried[o.running] = append(o.tried[o.running], j2Tried{msg.Text, msg.IdempotencyKey})
	if o.refuse != nil {
		err := o.refuse
		o.refuse = nil
		if refused := (notify.ErrMessageRefused{}); errors.As(err, &refused) {
			if slices.ContainsFunc(o.heard, func(h *j2Heard) bool { return h.row == o.running }) {
				o.note("    Envoy does not refuse the message of row %d, which it took before", o.running)
				return errors.New("envoy does not answer")
			}
			o.note("    Envoy refuses the message of row %d for good", o.running)
			for _, own := range o.own {
				if own.agent == to && strings.Contains(msg.Text, own.words) {
					own.refused = true
				}
			}
			o.noLook[to] = o.messageOfNewsAlone(o.running)
			return err
		}
		o.note("    Envoy does not answer for row %d", o.running)
		return err
	}
	h := &j2Heard{row: o.running, key: msg.IdempotencyKey, agent: to, text: msg.Text, news: j2News{}}
	var carried record.DeliveryNews
	if news := o.news[to.token]; len(news) > 0 {
		if err := json.Unmarshal(news, &carried); err != nil {
			o.bad("the news of a send is %s: %v", news, err)
		}
	}
	facts := o.facts()
	gate := facts.Gates[record.DesignStepSpec]
	open := (record.TreeGate{Steps: facts.Steps, Rows: facts.Gates}).Open()
	for _, item := range carried.Items {
		h.news.add("version", item.Issue, item.Audience, item.To)
		if gate.ApprovedVersion == nil || *gate.ApprovedVersion != item.To {
			o.bad("row %d tells %s of version %d while %v is approved", o.running, to.name, item.To, gate.ApprovedVersion)
		}
		if !strings.Contains(msg.Text, fmt.Sprintf("version %d", item.To)) {
			o.bad("row %d records version %d as told and says %q", o.running, item.To, msg.Text)
		}
	}
	for _, opening := range carried.Openings {
		h.news.add("opening", opening.Issue, opening.Audience, opening.Seq)
		if opening.Closed {
			h.news.add("closing after opening", opening.Issue, opening.Audience, opening.Seq)
		}
		if !opening.Closed && !strings.Contains(msg.Text, "The design gate of LEGION-800 opened") {
			o.bad("row %d records opening %d as told and says %q", o.running, opening.Seq, msg.Text)
		}
	}
	if strings.Contains(msg.Text, "The design gate of LEGION-800 opened") && !open || strings.Contains(msg.Text, "The design gate of LEGION-800 closed") && open {
		o.bad("row %d says %q while the gate stands open=%t", o.running, msg.Text, open)
	}
	if i := slices.IndexFunc(o.heard, func(before *j2Heard) bool { return before.key == h.key }); i >= 0 {
		h = o.heard[i]
		h.lost = false
		o.note("    Envoy has the key of row %d and drops the repeat", o.running)
		if h.text != msg.Text || h.agent != to {
			o.bad("Envoy drops %q for the %s, which the %s never read: under that key it read %q", msg.Text, to.name, h.agent.name, h.text)
		}
	} else {
		o.heard = append(o.heard, h)
		o.note("    the %s hears row %d: %v", to.name, o.running, h.news)
		for _, owed := range j2OwedVersion.FindAllStringSubmatch(j2Tree(msg.Text), -1) {
			if gate.ApprovedVersion == nil || owed[1] != strconv.Itoa(*gate.ApprovedVersion) {
				o.bad("row %d says of an issue that it is %q while %v is approved: %q", o.running, owed[0], gate.ApprovedVersion, j2Tree(msg.Text))
			}
		}
		if o.losing && o.lose == 0 {
			o.lose = 1
		}
	}
	if o.lose > 0 {
		o.lose--
		h.lost = true
		o.note("    and the answer of Envoy is lost")
		return errors.New("the answer of Envoy was lost")
	}
	return nil
}

func (o *j2Orders) messageOfNewsAlone(id int64) bool {
	for _, row := range o.observe() {
		if message, ok := row.payload.(record.AgentMessage); ok && row.id == id {
			return message.Holds != nil && message.Holds.NewsOnly
		}
	}
	return false
}

func (o *j2Orders) tokenOf(row pathRow) claim.Token {
	var role claim.Role
	var named claim.Token
	switch payload := row.payload.(type) {
	case record.AgentMessage:
		role, named = payload.Role, payload.Claim
	case record.SuperviseRequest:
		role, named = payload.Role, payload.Claim
	default:
		return ""
	}
	token, _, err := claim.ResolveSlot("legion", row.issue, role, named)
	if err != nil {
		o.t.Fatal(err)
	}
	return token
}

func (o *j2Orders) queued() (rows []pathRow) {
	for _, row := range o.observe() {
		switch row.kind {
		case record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage:
			rows = append(rows, row)
		}
	}
	return rows
}

func (o *j2Orders) named(row pathRow) string {
	switch payload := row.payload.(type) {
	case record.AgentMessage:
		return fmt.Sprintf("message %d to %s (news %t, alone %t)", row.id, o.tokenOf(row), payload.Holds != nil && len(payload.Holds.News) > 0, payload.Holds != nil && payload.Holds.NewsOnly)
	case record.SuperviseRequest:
		return fmt.Sprintf("%s %d of %s (news alone %t, entry %d)", payload.Op, row.id, o.tokenOf(row), payload.News, payload.Entry)
	}
	return fmt.Sprintf("look %d", row.id)
}

func (o *j2Orders) settled() {
	for _, a := range o.agents {
		if machine, found := o.sup.Machine(a.token); found {
			testwait.Returns(o.t, "the machine's decisions in flight to end", machine.Wait)
		}
	}
	holdWorkerLaunches(o.t, o.ctx, o.pool, nil)
}

func (o *j2Orders) confirm(id int64) {
	if _, _, held := rowUnder(o.t, o.pool, id); held {
		return
	}
	for _, h := range slices.Backward(o.heard) {
		if h.row == id {
			h.confirmed = !h.lost
			return
		}
	}
}

func (o *j2Orders) runID(id int64) {
	o.t.Helper()
	was, wasNews := o.running, o.news
	o.running, o.news = id, map[claim.Token][]byte{}
	o.later(10 * time.Minute)
	tries := len(o.tried[id])
	runLeased(o.t, o.runner, id)
	o.settled()
	if len(o.tried[id]) > tries {
		o.confirm(id)
	}
	o.running, o.news = was, wasNews
}

func (o *j2Orders) begin(id int64) {
	o.t.Helper()
	o.running, o.news = id, map[claim.Token][]byte{}
	o.later(10 * time.Minute)
	row := claimedRow(o.t, o.runner, id)
	tries := len(o.tried[id])
	err := o.runner.execute(o.ctx, row)
	o.settled()
	o.begun = append(o.begun, j2Begun{row, err, len(o.tried[id]) > tries})
}

func (o *j2Orders) end(i int) {
	o.t.Helper()
	begun := o.begun[i]
	o.begun = slices.Delete(o.begun, i, i+1)
	_, _, held := rowUnder(o.t, o.pool, begun.row.ID)
	o.running = begun.row.ID
	o.runner.settle(o.ctx, begun.row, begun.err)
	if held && begun.sent {
		o.confirm(begun.row.ID)
	}
}

func (o *j2Orders) claimOf(a *j2Agent) (supervise.Claim, *supervise.Machine, bool) {
	machine, found := o.sup.Machine(a.token)
	if !found {
		return supervise.Claim{}, nil, false
	}
	return machine.Claim(), machine, true
}

func (o *j2Orders) propose() {
	o.latest++
	o.note("version %d of the design is written: the gate closes", o.latest)
	o.dispatchEvent(intake.DispatchArtifactVersion, o.latest)
	o.gateMove = true
}

func (o *j2Orders) approveLatest() {
	o.note("a person approves version %d: the gate opens", o.latest)
	before := map[int64]bool{}
	for _, row := range o.observe() {
		before[row.id] = true
	}
	o.dispatchEvent(intake.DispatchArtifactApproved, o.latest)
	o.byRole = map[*j2Agent]bool{}
	for _, row := range o.observe() {
		message, ok := row.payload.(record.RoleMessage)
		if !ok || before[row.id] || !strings.Contains(message.Body, "The design gate of LEGION-800 opened") {
			continue
		}
		for _, a := range o.agents {
			if message.Role == string(a.token) {
				o.byRole[a] = true
				o.note("    the workflow tells the %s of it in the role message %d", a.name, row.id)
			}
		}
	}
	if !o.gateOpen() {
		o.bad("UNKNOWN: version %d is approved and the gate is closed", o.latest)
	}
	o.approved, o.gateMove, o.opened = o.latest, true, len(o.heard)
	clear(o.noLook)
}

func (o *j2Orders) asksForChanges() {
	o.note("a person asks for changes of version %d: the gate closes", o.latest)
	o.dispatchEvent(intake.DispatchArtifactChangesRequested, o.latest)
	o.gateMove = true
}

func (o *j2Orders) gateOpen() bool {
	facts := o.facts()
	return record.TreeGate{Steps: facts.Steps, Rows: facts.Gates}.Open()
}

func (o *j2Orders) designEvent() {
	switch {
	case !o.gateOpen():
		if o.rnd.IntN(4) == 0 {
			o.propose()
			return
		}
		o.approveLatest()
	case o.rnd.IntN(3) == 0:
		o.asksForChanges()
		if o.rnd.IntN(3) > 0 {
			o.approveLatest()
		}
	default:
		o.propose()
		if o.rnd.IntN(3) > 0 {
			o.approveLatest()
		}
	}
}

func (o *j2Orders) personStops(a *j2Agent) {
	c, machine, found := o.claimOf(a)
	if !found {
		return
	}
	o.note("a person stops the %s, which is %s", a.name, c.State)
	for _, own := range o.own {
		if _, _, queued := rowUnder(o.t, o.pool, own.start); own.agent == a && o.half[own.start] && queued {
			o.note("    the claim counts as given entry %d, and the stop drops the start that still has to store its words", own.entry)
			own.refused = true
		}
	}
	if err := machine.Handle(o.ctx, supervise.RequestStop{Claim: a.token, By: supervise.AskedByOperator, Asked: true}); err != nil {
		o.note("    the stop is refused: %v", err)
	}
	o.settled()
}

func (o *j2Orders) personRetries(a *j2Agent) {
	c, machine, found := o.claimOf(a)
	if !found || !(c.StopHolds() && c.State == supervise.StateQueued || c.State == supervise.StateFailed) {
		return
	}
	o.note("a person starts the %s again, which is %s", a.name, c.State)
	o.sup.deps.Clock.(*hourClock).pass(2 * time.Hour)
	if err := machine.Handle(o.ctx, supervise.RequestAskedRetry{Claim: a.token, By: supervise.AskedByOperator}); err != nil {
		o.note("    the start is refused: %v", err)
	}
	o.settled()
}

func (o *j2Orders) answers(a *j2Agent) bool {
	c, machine, found := o.claimOf(a)
	if !found || c.Locator == nil || c.State == supervise.StateQueued || c.State == supervise.StateFailed || supervise.SaidReady(c.State) {
		return false
	}
	o.note("the process of the %s answers", a.name)
	conn := fake.NewConn()
	o.conns.Register(a.token, conn)
	session := "ses-" + a.name
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: a.token, Generation: c.Generation},
		supervise.RequestRegister{Claim: a.token, Generation: c.Generation, Session: session, SessionFile: "/tmp/" + session + ".jsonl",
			CapabilityHash: []byte("capability-of-" + session)},
		supervise.RequestReady{Claim: a.token, Generation: c.Generation, Session: session},
	} {
		if err := machine.Handle(o.ctx, ev); err != nil {
			o.t.Fatalf("seed %d: handle %T of %s: %v\n%s", o.seed, ev, a.token, err, strings.Join(o.order, "\n"))
		}
	}
	o.settled()
	if a.role == claim.RoleArchitect {
		applyFact(o.t, o.pool, "supervise", fmt.Sprintf("supervise:%s:%d:ready", a.token, c.Generation),
			intake.ClaimReady{Issue: pathRoot, Role: a.role, Launch: c.Generation}, o.engine, o.admission)
	}
	return true
}

func (o *j2Orders) turns(a *j2Agent) {
	c, machine, found := o.claimOf(a)
	if !found {
		return
	}
	var err error
	switch c.State {
	case supervise.StateReady, supervise.StateIdle:
		o.note("the %s begins a turn", a.name)
		err = machine.Handle(o.ctx, supervise.StreamTurnStart{Claim: a.token})
	case supervise.StateWorking:
		o.note("the %s ends its turn", a.name)
		err = machine.Handle(o.ctx, supervise.StreamTurnEnd{Claim: a.token})
	}
	if err != nil {
		o.note("    refused: %v", err)
	}
	o.settled()
}

func (o *j2Orders) processEnds(a *j2Agent, relaunchFails bool) {
	c, machine, found := o.claimOf(a)
	if !found || c.Locator == nil || !supervise.SaidReady(c.State) {
		return
	}
	o.note("the process of the %s ends, and its relaunch fails=%t", a.name, relaunchFails)
	if relaunchFails {
		o.rt.ScriptResume(fake.SpawnResult{Err: errors.New("the pod did not start")})
	}
	_ = machine.Handle(o.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *c.Locator, Kind: runtime.Gone, At: time.Now()}})
	o.settled()
	after, _, _ := o.claimOf(a)
	o.note("    it is %s", after.State)
}

func (o *j2Orders) restart() {
	o.note("the daemon starts anew, and looks at the owed news")
	o.begun = nil
	o.lose, o.refuse, o.runner.failFinish = 0, nil, nil
	o.restartDaemon()
	o.failsEachEnd()
	for _, a := range o.agents {
		c, machine, found := o.claimOf(a)
		if !found || c.Locator == nil {
			continue
		}
		conn := fake.NewConn()
		o.conns.Register(a.token, conn)
		if supervise.SaidReady(c.State) {
			if err := machine.Handle(o.ctx, supervise.StreamHello{Claim: a.token, Generation: c.Generation}); err != nil {
				o.note("    hello of the %s: %v", a.name, err)
			}
		}
	}
	o.settled()
	o.looksAtBoot()
}

func (o *j2Orders) looksAtBoot() {
	o.sweepNews()
	clear(o.noLook)
}

func (o *j2Orders) architectStarts() {
	a := o.agents[0]
	a.entry++
	o.words++
	words := fmt.Sprintf("Own words %d.", o.words)
	a.task = words
	o.architectRow(a.entry, words)
	id := enqueueID(o.t, o.pool, o.records, mustOutboxRow(o.t, pathRoot, record.SuperviseRequest{Op: "start", Tree: pathRoot, Role: a.role,
		Generation: 1, Entry: a.entry, Task: words}, time.Now()))
	o.own = append(o.own, &j2Own{agent: a, words: words, entry: a.entry, start: id})
	o.note("start %d of the architect at entry %d is queued with %q", id, a.entry, words)
}

func (o *j2Orders) testerEntersAgain() {
	a := o.agents[1]
	a.entry++
	task := fmt.Sprintf("Test %s again.", pathRoot)
	a.task = task
	o.inTx(func(tx pgx.Tx) error {
		_, err := recordtest.SeedEntry(o.ctx, tx, o.records, pathRoot, a.role, record.RunEntry{Entry: a.entry, Task: task}, time.Time{})
		return err
	})
	id := enqueueID(o.t, o.pool, o.records, mustOutboxRow(o.t, pathRoot, record.SuperviseRequest{Op: "start", Tree: pathRoot, Role: a.role,
		Generation: 1, Phase: phase.Testing, Entry: a.entry, Task: task}, time.Now()))
	o.note("start %d of the tester at entry %d is queued", id, a.entry)
}

func (o *j2Orders) ownersRetro() {
	a := o.agents[0]
	payload := record.SuperviseRequest{Op: "start", Tree: pathRoot, Role: claim.RoleImplementer, Claim: a.token, Generation: 1,
		Phase: phase.Retro, Entry: 1, Task: "Write the retro."}
	id := enqueueID(o.t, o.pool, o.records, mustOutboxRow(o.t, pathRoot, payload, time.Now()))
	o.later(10 * time.Minute)
	words, err := o.runner.newsForStart(o.ctx, *readIssue(o.t, o.pool, pathRoot), payload, a.token)
	if err != nil {
		o.t.Fatal(err)
	}
	row := claimedRow(o.t, o.runner, id)
	o.note("the start %d of the architect's own retro stores its words", id)
	o.runner.settle(o.ctx, row, o.runner.queueStartWords(row, payload, &supervise.RequestDeliver{Generation: 1, Entry: 1}, words))
}

func (o *j2Orders) breaksTheNextFinish() {
	fails, moves := o.rnd.IntN(2) == 0, o.rnd.IntN(2) == 0
	if !fails && !moves {
		fails = true
	}
	stops := moves && o.rnd.IntN(3) == 0
	target := o.agents[o.rnd.IntN(2)]
	o.note("the next end of a row fails=%t, with a design event before it=%t, a stop before it=%t", fails, moves, stops)
	o.runner.failFinish = func(row record.OutboxRow) error {
		switch row.Kind {
		case record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage:
		default:
			return nil
		}
		o.runner.failFinish = nil
		o.note("    the end of row %d is reached", row.ID)
		if moves {
			o.designEvent()
			for _, look := range o.queued() {
				if look.kind == record.OutboxKindDesignChanges && look.id != row.ID && row.Kind != record.OutboxKindSupervise {
					o.note("    look %d runs before that end", look.id)
					o.runID(look.id)
				}
			}
		}
		if stops {
			o.personStops(target)
		}
		if fails {
			o.half[row.ID] = row.Kind == record.OutboxKindSupervise
			return errors.New("the daemon ended before the end was written")
		}
		return nil
	}
}

type j2Before struct {
	stopped bool
	told    map[j2Told]record.DesignTold
}

// failsEachEnd makes the first end after each sent text fail, as if the daemon ended between the send and its record.
func (o *j2Orders) failsEachEnd() {
	if o.failing == nil {
		return
	}
	o.runner.failFinish = func(row record.OutboxRow) error {
		if row.Kind != record.OutboxKindAgentMessage {
			return nil
		}
		for _, h := range slices.Backward(o.heard) {
			if h.row != row.ID {
				continue
			}
			if o.failing[h.key] {
				return nil
			}
			o.failing[h.key] = true
			o.note("    the end of row %d is not written", row.ID)
			if o.reopens && len(h.news) > 0 {
				o.again = row.ID
			}
			return errors.New("the daemon ended before the end was written")
		}
		return nil
	}
}

func (o *j2Orders) before(a *j2Agent) j2Before {
	c, _, found := o.claimOf(a)
	told := map[j2Told]record.DesignTold{}
	for _, of := range a.told {
		told[of] = o.toldOf(of.issue, of.audience)
	}
	return j2Before{stopped: found && c.StopHolds() && c.State == supervise.StateQueued, told: told}
}

// owesEntry is workflow.OwedEntry: a stop ended the start of the newest entry unrun. After an asked retry the daemon
// owes the agent that entry's start again, and that start carries the news.
func (o *j2Orders) owesEntry(a *j2Agent, c supervise.Claim) bool {
	return c.GivenEntryOf(a.role) < a.entry
}

func (o *j2Orders) owedStartsComeAgain() (queued bool) {
	o.t.Helper()
	for _, a := range o.agents {
		c, _, found := o.claimOf(a)
		waits := slices.ContainsFunc(o.queued(), func(row pathRow) bool {
			request, start := row.payload.(record.SuperviseRequest)
			return start && request.Op == "start" && request.Entry >= a.entry && o.tokenOf(row) == a.token
		})
		if !found || c.StopHolds() || !o.owesEntry(a, c) || waits {
			continue
		}
		request := record.SuperviseRequest{Op: "start", Tree: pathRoot, Role: a.role, Generation: 1, Entry: a.entry, Task: a.task}
		if a.role != claim.RoleArchitect {
			request.Phase = phase.Testing
		}
		id := enqueueID(o.t, o.pool, o.records, mustOutboxRow(o.t, pathRoot, request, time.Now()))
		o.note("start %d of the %s at entry %d is queued again, because it was never given", id, a.name, a.entry)
		queued = true
	}
	return queued
}

// check is what has to hold after each event.
func (o *j2Orders) check(before map[*j2Agent]j2Before, mayStart bool) {
	o.t.Helper()
	rows := o.queued()
	facts := o.facts()
	owedNews := record.OwedNews(facts)
	looks := 0
	for _, row := range rows {
		if row.kind == record.OutboxKindDesignChanges {
			looks++
		}
	}
	for _, a := range o.agents {
		c, _, found := o.claimOf(a)
		var waiting, starts []string
		for _, row := range rows {
			if o.tokenOf(row) != a.token {
				continue
			}
			switch payload := row.payload.(type) {
			case record.AgentMessage:
				if payload.Holds != nil && len(payload.Holds.News) > 0 {
					waiting = append(waiting, o.named(row))
				}
			case record.SuperviseRequest:
				if payload.Op == "start" && startCarriesNews(payload) {
					starts = append(starts, o.named(row))
				}
			}
		}
		switch {
		case len(waiting) > 0:
			delete(o.noLook, a)
		case found && c.State == supervise.StateFailed:
			o.noLook[a] = true
		}
		if len(waiting) > 1 {
			o.bad("%d messages with news wait for the %s: %v", len(waiting), a.name, waiting)
		}
		was := before[a]
		if was.stopped && !mayStart && found && (!c.StopHolds() || c.State != supervise.StateQueued) {
			o.bad("the %s that a person stopped is %s, and its stop holds=%t", a.name, c.State, c.StopHolds())
		}
		for _, of := range a.told {
			told, before := o.toldOf(of.issue, of.audience), was.told[of]
			took, _ := told.Took(record.DesignStepSpec)
			took0, _ := before.Took(record.DesignStepSpec)
			heard := func(kind string, number int) bool {
				return slices.ContainsFunc(o.heard, func(h *j2Heard) bool { return h.agent == a && h.news.of(kind, of) == number })
			}
			if took > took0 && !heard("version", took) {
				o.bad("the %s counts as told of version %d for %v, and no message said it", a.name, took, of)
			}
			if before.OpeningOwed && !told.OpeningOwed && !o.gateMove && !heard("opening", before.Opening) {
				o.bad("the %s counts as told of opening %d for %v, and no message said it", a.name, before.Opening, of)
			}
			owed := owedNews.ArchitectOwed()
			if of.audience == record.AudienceHolder {
				_, owed = owedNews.Member(of.issue)
			}
			if owed && found && looks == 0 && len(waiting) == 0 && len(starts) == 0 && !o.noLook[a] && !o.owesEntry(a, c) {
				o.bad("the %s, which is %s, is owed news for %v (told of version %d of %d, opening owed %t), and no row will look again", a.name, c.State, of, took, o.approved, told.OpeningOwed)
			}
		}
	}
	if len(rows) > 14 {
		names := make([]string, len(rows))
		for i, row := range rows {
			names[i] = o.named(row)
		}
		o.bad("%d rows wait: %v", len(rows), names)
	}
}

func (o *j2Orders) event(act func() (mayStart bool)) {
	o.t.Helper()
	before := map[*j2Agent]j2Before{}
	for _, a := range o.agents {
		before[a] = o.before(a)
	}
	o.gateMove = false
	mayStart := act()
	if o.again != 0 && o.gateOpen() {
		o.asksForChanges()
		o.approveLatest()
		row := o.again
		o.again = 0
		if _, _, held := rowUnder(o.t, o.pool, row); held && o.rnd.IntN(2) == 0 {
			o.note("runs row %d again at once", row)
			o.runID(row)
		}
	}
	o.again = 0
	o.check(before, mayStart)
}

func (o *j2Orders) runOne(row pathRow) (mayStart bool) {
	request, start := row.payload.(record.SuperviseRequest)
	o.note("runs %s", o.named(row))
	o.runID(row.id)
	return start && !request.News
}

// step is one event; the numbers are the weights of the events.
func (o *j2Orders) step(deaths bool) {
	o.t.Helper()
	a := o.agents[o.rnd.IntN(2)]
	o.event(func() bool {
		switch pick := o.rnd.IntN(100); {
		case pick < 42:
			rows := o.queued()
			begun := map[int64]bool{}
			for _, b := range o.begun {
				begun[b.row.ID] = true
			}
			if len(rows) == 0 {
				o.designEvent()
				return false
			}
			row := rows[o.rnd.IntN(len(rows))]
			if begun[row.id] {
				o.note("the lease of row %d ran out, and the row is taken again", row.id)
			}
			return o.runOne(row)
		case pick < 54:
			o.designEvent()
		case pick < 62:
			return o.answers(a)
		case pick < 67:
			o.personStops(a)
		case pick < 73:
			o.personRetries(a)
			return true
		case pick < 77:
			o.lose++
			o.note("the next answer of Envoy will be lost")
		case pick < 79:
			o.refuse = errors.New("envoy does not answer")
		case pick < 81:
			o.refuse = notify.ErrMessageRefused{Status: http.StatusRequestEntityTooLarge}
		case pick < 86:
			if o.failing != nil {
				o.designEvent()
				return false
			}
			o.breaksTheNextFinish()
		case pick < 89:
			rows := o.queued()
			if len(rows) == 0 || len(o.begun) > 2 {
				return false
			}
			row := rows[o.rnd.IntN(len(rows))]
			if row.kind == record.OutboxKindSupervise {
				return o.runOne(row)
			}
			o.note("begins %s and does not end it yet", o.named(row))
			o.begin(row.id)
		case pick < 92:
			if len(o.begun) == 0 {
				return false
			}
			i := o.rnd.IntN(len(o.begun))
			o.note("ends row %d, which it began before", o.begun[i].row.ID)
			o.end(i)
		case pick < 94:
			o.restart()
		case pick < 96:
			o.architectStarts()
		case pick < 97:
			o.testerEntersAgain()
		case pick < 98:
			o.ownersRetro()
		default:
			if deaths {
				o.processEnds(a, o.rnd.IntN(2) == 0)
				return false
			}
			o.turns(a)
		}
		return false
	})
}

// drain lets everything come to rest: nothing fails any more, and each agent runs and answers.
func (o *j2Orders) drain() {
	o.t.Helper()
	o.note("-- everything comes to rest")
	o.runner.failFinish, o.lose, o.refuse, o.losing, o.reopens = nil, 0, nil, false, false
	o.failsEachEnd()
	for len(o.begun) > 0 {
		o.note("ends row %d, which it began before", o.begun[0].row.ID)
		o.end(0)
	}
	if !o.gateOpen() {
		o.approveLatest()
	}
	o.rests()
	for _, waitsForTheBoot := range o.noLook {
		if waitsForTheBoot {
			o.note("the next boot looks at the owed news")
			o.looksAtBoot()
			o.rests()
			break
		}
	}
}

func (o *j2Orders) rests() {
	o.t.Helper()
	for range 30 {
		moved := false
		for _, a := range o.agents {
			if c, _, found := o.claimOf(a); found && (c.StopHolds() || c.State == supervise.StateFailed) {
				o.event(func() bool { o.personRetries(a); return true })
				moved = true
			}
			if c, _, found := o.claimOf(a); found && c.Locator == nil && c.State != supervise.StateQueued && c.State != supervise.StateFailed {
				o.note("the %s is %s and has no process", a.name, c.State)
				o.event(func() bool { o.personStops(a); o.personRetries(a); return true })
				moved = true
			}
			o.event(func() bool { moved = o.answers(a) || moved; return true })
		}
		o.event(func() bool { moved = o.owedStartsComeAgain() || moved; return true })
		for _, row := range o.queued() {
			if _, _, held := rowUnder(o.t, o.pool, row.id); held {
				o.event(func() bool { return o.runOne(row) })
				moved = true
			}
		}
		if !moved {
			return
		}
	}
	var left []string
	for _, row := range o.queued() {
		left = append(left, o.named(row))
	}
	o.bad("after 30 rounds with everything running, these rows are left: %v", left)
}

func (o *j2Orders) atRest() {
	o.t.Helper()
	facts := o.facts()
	if gate := facts.Gates[record.DesignStepSpec]; gate.ApprovedVersion == nil || *gate.ApprovedVersion != o.approved {
		o.bad("UNKNOWN: the record's approved version is %v, the test's is %d", gate.ApprovedVersion, o.approved)
	}
	for _, a := range o.agents {
		var heard []*j2Heard
		for _, h := range o.heard {
			if h.agent == a {
				heard = append(heard, h)
			}
		}
		for _, of := range a.told {
			told := o.toldOf(of.issue, of.audience)
			if took, _ := told.Took(record.DesignStepSpec); took != o.approved || told.OpeningOwed {
				o.bad("at rest the %s was told of version %d for %v and is owed an opening=%t; version %d is approved", a.name, took, of, told.OpeningOwed, o.approved)
			}
			if o.approved > 4 && !slices.ContainsFunc(heard, func(h *j2Heard) bool { return h.news.of("version", of) == o.approved }) {
				o.bad("the %s never heard of version %d for %v", a.name, o.approved, of)
			}
		}
		if o.opened > 0 && !o.byRole[a] && !slices.ContainsFunc(o.heard[o.opened:], func(h *j2Heard) bool {
			return h.agent == a && strings.Contains(h.text, "The design gate of LEGION-800 opened")
		}) {
			o.bad("the %s heard %d messages, and none says that the gate opened for the last time", a.name, len(heard))
		}
		for i, first := range heard {
			for _, next := range heard[i+1:] {
				if first.text == next.text && !o.readBetween(first, next) && !o.openedAgain(first, next, a) {
					o.bad("the %s reads one text twice, under the keys %s and %s, and the gate did not open in between: %q", a.name, first.key, next.key, next.text)
				}
				if first.row == next.row && first.text != next.text && maps.Equal(first.news, next.news) && j2WithoutTree(first.text) == j2WithoutTree(next.text) {
					o.bad("the %s reads the text of row %d twice, under the keys %s and %s, and only the list of the tree's issues differs: %q and %q", a.name, first.row, first.key, next.key, first.text, next.text)
				}
				if !first.confirmed {
					continue
				}
				for what, number := range next.news {
					if number <= first.news[what] {
						o.bad("the %s hears %s %d under the key %s after %d was confirmed under %s", a.name, what, number, next.key, first.news[what], first.key)
					}
				}
			}
		}
	}
	last := int64(0)
	for _, own := range o.own {
		last = max(last, own.entry)
	}
	for _, own := range o.own {
		var says []*j2Heard
		for _, h := range o.heard {
			if strings.Contains(h.text, own.words) {
				says = append(says, h)
			}
		}
		if len(says) == 0 && own.entry == last && !own.refused {
			o.bad("the architect never heard %q of its last start", own.words)
		}
		for i, first := range says {
			for _, next := range says[i+1:] {
				if first.confirmed && first.key != next.key || first.key != next.key && maps.Equal(first.news, next.news) && j2WithoutTree(first.text) == j2WithoutTree(next.text) {
					o.bad("the architect hears %q under the keys %s (confirmed %t) and %s", own.words, first.key, first.confirmed, next.key)
				}
			}
		}
	}
}

var j2OwedVersion = regexp.MustCompile(`owed version (\d+)`)

// j2Tree is the list of the tree's issues in a text.
func j2Tree(text string) string {
	_, list, _ := strings.Cut(text, "Each issue of the tree of ")
	list, _, _ = strings.Cut(list, "\n\n")
	return list
}

// j2WithoutTree is a text without what it says of the tree's other issues: their list, and the paragraph of the changed
// versions, which also names the pairs of those issues and appears when the daemon has read what changed.
func j2WithoutTree(text string) string {
	var kept []string
	for _, paragraph := range strings.Split(text, "\n\n") {
		if strings.HasPrefix(paragraph, "Each issue of the tree of ") || strings.HasPrefix(paragraph, "A person approved a new version of the design of ") ||
			strings.HasPrefix(paragraph, "A new version of the design of ") {
			continue
		}
		kept = append(kept, paragraph)
	}
	return strings.Join(kept, "\n\n")
}

// readBetween reports whether the row of first tried another text between first and next, which are of one row.
func (o *j2Orders) readBetween(first, next *j2Heard) bool {
	return first.row == next.row && slices.ContainsFunc(o.tried[first.row], func(tried j2Tried) bool { return tried.text != first.text })
}

func (o *j2Orders) openedAgain(first, next *j2Heard, a *j2Agent) bool {
	return slices.ContainsFunc(a.told, func(of j2Told) bool { return next.news.of("opening", of) > first.news.of("opening", of) })
}

func (o *j2Orders) sets() {
	o.t.Helper()
	o.architectStarts()
	o.complete(pathRoot)
	for range 12 {
		moved := false
		for _, a := range o.agents {
			moved = o.answers(a) || moved
		}
		for _, row := range o.queued() {
			o.runID(row.id)
			moved = true
		}
		if !moved {
			break
		}
	}
	for _, a := range o.agents {
		if c, _, found := o.claimOf(a); !found || !supervise.SaidReady(c.State) {
			o.t.Fatalf("UNKNOWN: before the random events the %s is found=%t, %s; want it ready\n%s", a.name, found, c.State, o.logs.String())
		}
	}
	if len(o.queued()) != 0 || len(o.wrong) != 0 {
		o.t.Fatalf("UNKNOWN: before the random events %v wait and %v is wrong\n%s", o.queued(), o.wrong, o.logs.String())
	}
	o.note("-- both agents run and have heard their starts")
}

func j2Seeds(t *testing.T, fallback int) int {
	t.Helper()
	if asked := os.Getenv("JUDGE_SEEDS"); asked != "" {
		n, err := strconv.Atoi(asked)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	return fallback
}

func j2Run(t *testing.T, seed uint64, events int, deaths bool) {
	o := j2New(t, seed, seed%3 == 0)
	o.sets()
	switch seed % 5 {
	case 1:
		o.losing = true
		o.note("-- the first answer of Envoy to each text is lost")
	case 2:
		o.failing = map[string]bool{}
		o.failsEachEnd()
		o.note("-- the first end after each text is not written")
	case 3:
		o.failing, o.reopens = map[string]bool{}, true
		o.failsEachEnd()
		o.note("-- the first end after each text is not written, and after news the gate closes and opens again at the same version")
	}
	for range events {
		o.step(deaths)
		o.report()
	}
	o.drain()
	o.report()
	o.atRest()
	o.report()
	heard, news := len(o.heard), 0
	for _, h := range o.heard {
		if len(h.news) > 0 {
			news++
		}
	}
	t.Logf("seed %d: %d events, %d messages heard, %d of them with news, versions 5 to %d", seed, len(o.order), heard, news, o.approved)
	if heard == 0 {
		t.Fatalf("UNKNOWN: seed %d heard nothing", seed)
	}
}

func TestJudge2RandomOrders(t *testing.T) {
	t.Parallel()
	for seed := range j2Seeds(t, 200) {
		t.Run(fmt.Sprintf("seed_%d", seed+1), func(t *testing.T) {
			t.Parallel()
			j2Run(t, uint64(seed+1), 60, false)
		})
	}
}

func TestJudge2RandomOrdersWithDeaths(t *testing.T) {
	t.Parallel()
	for seed := range j2Seeds(t, 100) {
		t.Run(fmt.Sprintf("seed_%d", seed+1), func(t *testing.T) {
			t.Parallel()
			j2Run(t, uint64(seed+100001), 60, true)
		})
	}
}

// TestJudge2AFailedArchitectsNewsIsNotLost: news waits for a running architect, its launches run out, a newer
// version is approved, the message ends unsent, and a person starts the architect again.
func TestJudge2AFailedArchitectsNewsIsNotLost(t *testing.T) {
	t.Parallel()
	for _, replaced := range []bool{false, true} {
		t.Run(fmt.Sprintf("a newer version while it is failed=%t", replaced), func(t *testing.T) {
			t.Parallel()
			o := j2New(t, 1, false)
			o.sets()
			architect := o.agents[0]
			o.propose()
			o.approveLatest()
			rows := func(kind record.OutboxKind) {
				for _, row := range o.queued() {
					if row.kind == kind {
						o.note("runs %s", o.named(row))
						o.runID(row.id)
					}
				}
			}
			rows(record.OutboxKindDesignChanges)
			rows(record.OutboxKindSupervise)
			o.processEnds(architect, true)
			c, _, _ := o.claimOf(architect)
			if c.State != supervise.StateFailed {
				t.Fatalf("UNKNOWN: the architect is %s, want failed: %+v", c.State, c)
			}
			if replaced {
				o.propose()
				o.approveLatest()
			}
			for range 3 {
				rows(record.OutboxKindDesignChanges)
				rows(record.OutboxKindSupervise)
				rows(record.OutboxKindAgentMessage)
			}
			o.personRetries(architect)
			o.answers(architect)
			for range 4 {
				rows(record.OutboxKindSupervise)
				rows(record.OutboxKindDesignChanges)
				rows(record.OutboxKindAgentMessage)
			}
			told := o.toldOf(pathRoot, record.AudienceArchitect)
			if took, _ := told.Took(record.DesignStepSpec); took != o.approved || told.OpeningOwed {
				o.bad("the architect runs again and was told of version %d, owed an opening=%t, want version %d; %d rows wait", took, told.OpeningOwed, o.approved, len(o.queued()))
			}
			o.report()
		})
	}
}
