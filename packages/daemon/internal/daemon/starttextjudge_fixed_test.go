package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// runs runs the queued rows of the kinds, one time each, as events.
func (o *sjtOrders) runsKinds(kinds ...record.OutboxKind) {
	o.t.Helper()
	for _, kind := range kinds {
		for _, row := range o.queued() {
			if _, _, held := rowUnder(o.t, o.pool, row.id); held && row.kind == kind {
				o.event(func() bool { return o.runOne(row) })
			}
		}
	}
}

func (o *sjtOrders) messageOf(a *sjtAgent) (sjtStored, bool) {
	o.t.Helper()
	for _, row := range o.stored() {
		if row.agent == a.token {
			return row, true
		}
	}
	return sjtStored{}, false
}

func (o *sjtOrders) took(of sjtRecord) int {
	took, _ := o.toldOf(of.issue, of.audience).Took(record.DesignStepSpec)
	return took
}

// TestSJTACrashAtEachPoint is point 3: the daemon ends at each point of a message's run, something changes, and the next
// daemon goes on.
func TestSJTACrashAtEachPoint(t *testing.T) {
	t.Parallel()
	if !sjtHead {
		t.Skip("the base has no message that names its start")
	}
	worlds := []struct {
		name   string
		change func(o *sjtOrders)
	}{
		{"nothing changes", func(*sjtOrders) {}},
		{"a newer version is approved", func(o *sjtOrders) { o.propose(); o.approveLatest() }},
		{"the gate closes", func(o *sjtOrders) { o.asksForChanges() }},
		{"the gate closes and opens at the same version", func(o *sjtOrders) { o.asksForChanges(); o.approveLatest() }},
		{"a person stops the agent and starts it again", func(o *sjtOrders) { o.personStops(o.agents[0]); o.personRetries(o.agents[0]) }},
		{"the agent has another process", func(o *sjtOrders) { o.processEnds(o.agents[0], false) }},
		{"the launches of the agent run out", func(o *sjtOrders) { o.processEnds(o.agents[0], true) }},
		{"the agent has a newer start", func(o *sjtOrders) { o.architectStarts() }},
	}
	totals := &sjtTotals{}
	t.Cleanup(func() { totals.print(t) })
	for _, says := range []string{"own words", "news", "own words and news"} {
		for point, at := range sjtPoints {
			for _, world := range worlds {
				t.Run(fmt.Sprintf("%s, %s, %s", says, at, world.name), func(t *testing.T) {
					t.Parallel()
					o := sjtNew(t, 1, sjtOptions{worker: claim.RoleTester})
					o.begins()
					architect, of := o.agents[0], sjtRecord{pathRoot, record.AudienceArchitect}
					if says != "own words" {
						o.event(func() bool { o.propose(); o.approveLatest(); return false })
					}
					if says != "news" {
						o.event(func() bool { o.architectStarts(); return false })
					}
					o.runsKinds(record.OutboxKindDesignChanges, record.OutboxKindSupervise)
					message, waits := o.messageOf(architect)
					if !waits || message.written {
						t.Fatalf("UNKNOWN: the message of the architect waits=%t, written=%t\n%s", waits, message.written, strings.Join(o.order, "\n"))
					}
					var row pathRow
					for _, queued := range o.queued() {
						if queued.id == message.id {
							row = queued
						}
					}
					was := o.took(of)
					reached := false
					o.event(func() bool { reached = o.diesAt(row, point); return false })
					if !reached {
						t.Fatalf("UNKNOWN: the point was not reached\n%s\n%s", strings.Join(o.order, "\n"), o.logs.String())
					}
					after, waits := o.messageOf(architect)
					if !waits || after.id != message.id || after.written != (point >= 2) {
						o.bad("after the end of the daemon %s the message waits=%t and is written=%t", at, waits, after.written)
					}
					if took := o.took(of); point < 2 && took != was || point >= 2 && says != "own words" && took != o.approved {
						o.bad("after the end of the daemon %s the architect counts as told of version %d, before it of %d", at, took, was)
					}
					o.event(func() bool { world.change(o); return true })
					o.event(func() bool { o.restart(); return true })
					o.report()
					o.drain()
					o.atRest()
					if x := o.texts[after.key]; point >= 2 && says != "own words" && (x == nil || x.sends < 2 || x.heard == 0) {
						o.bad("the text that was written before the end of the daemon was not sent again: %+v", x)
					}
					o.report()
					totals.add(o)
				})
			}
		}
	}
}

// enters is a start of the worker's next entry for a named agent.
func (o *sjtOrders) enters(entry int64, agent stepplan.AgentID) {
	a := o.agents[1]
	a.entry = entry
	a.task = fmt.Sprintf("Work on %s, entry %d.", pathRoot, entry)
	o.inTx(func(tx pgx.Tx) error {
		_, err := recordtest.SeedEntry(o.ctx, tx, o.records, pathRoot, a.role, record.RunEntry{Entry: a.entry, Task: a.task}, time.Time{})
		return err
	})
	id := enqueueID(o.t, o.pool, o.records, mustOutboxRow(o.t, pathRoot, record.SuperviseRequest{Op: "start", Tree: pathRoot, Role: a.role,
		Generation: 1, Phase: a.at, Entry: a.entry, Task: a.task, Agent: agent}, time.Now()))
	o.note("start %d of the %s at entry %d for the agent %q is queued", id, a.name, a.entry, agent)
}

// settlesAlone runs all rows and lets each agent answer and take its typed tasks. It asks for no look at the news.
func (o *sjtOrders) settlesAlone() {
	o.t.Helper()
	for range 25 {
		moved := false
		for _, a := range o.agents {
			moved = o.answers(a) || moved
			for range 4 {
				c, _, found := o.claimOf(a)
				if !found || !o.untaken(c) && c.State != supervise.StateWorking {
					break
				}
				moved = o.turns(a) || moved
			}
		}
		for _, row := range o.queued() {
			if _, _, held := rowUnder(o.t, o.pool, row.id); held {
				o.note("runs %s", o.named(row))
				o.runID(row.id)
				moved = true
			}
		}
		if !moved {
			return
		}
	}
	o.note("after 25 rounds %d rows are left", len(o.queued()))
}

// TestSJTAStartThatEndsTheLastProcessByCommand: the implementer left the setting and its process still runs by command.
// A version is approved. The start of its next entry is for another agent, so it ends that process, and the next
// process is typed. That start has to carry the news, because the look left the news to it.
func TestSJTAStartThatEndsTheLastProcessByCommand(t *testing.T) {
	t.Parallel()
	for _, leaves := range []bool{false, true} {
		for _, other := range []bool{false, true} {
			t.Run(fmt.Sprintf("the role leaves the setting=%t, the start is for another agent=%t", leaves, other), func(t *testing.T) {
				t.Parallel()
				o := sjtNew(t, 1, sjtOptions{worker: claim.RoleImplementer})
				o.silent = true
				o.settings[claim.RoleArchitect], o.settings[claim.RoleImplementer] = true, true
				o.architectStarts()
				o.enters(1, "agent-one")
				o.settlesAlone()
				worker, of := o.agents[1], sjtRecord{pathRoot, record.AudienceHolder}
				c, machine, found := o.claimOf(worker)
				if !found || !supervise.SaidReady(c.State) || !machine.TakesTasksByCommand() || c.SessionAgent != "agent-one" {
					t.Fatalf("UNKNOWN: the implementer is found=%t, %s, of agent %q\n%s\n%s", found, c.State, c.SessionAgent, strings.Join(o.order, "\n"), o.logs.String())
				}
				if leaves {
					o.sets(claim.RoleImplementer, false)
				}
				o.restart()
				o.settlesAlone()
				if _, machine, _ := o.claimOf(worker); !machine.TakesTasksByCommand() {
					t.Fatalf("UNKNOWN: the process that was started by command is typed after the restart\n%s", strings.Join(o.order, "\n"))
				}
				next := stepplan.AgentID("agent-one")
				if other {
					next = "agent-two"
				}
				o.enters(2, next)
				o.propose()
				o.approveLatest()
				for _, row := range o.queued() {
					if row.kind == record.OutboxKindDesignChanges {
						o.note("runs %s", o.named(row))
						o.runID(row.id)
					}
				}
				o.settlesAlone()
				c, machine, _ = o.claimOf(worker)
				told := o.toldOf(of.issue, of.audience)
				took, _ := told.Took(record.DesignStepSpec)
				heard := slices.ContainsFunc(o.heard, func(x *sjtText) bool { return x.agent == worker && x.news[of] == 5 })
				t.Logf("OBSERVED head=%t: the implementer is %s of agent %q, by command=%t; told of version %d, opening owed=%t, heard version 5=%t, %d rows wait\n%s",
					sjtHead, c.State, c.SessionAgent, machine.TakesTasksByCommand(), took, told.OpeningOwed, heard, len(o.queued()), strings.Join(o.order, "\n"))
				if !supervise.SaidReady(c.State) {
					t.Fatalf("UNKNOWN: the implementer is %s\n%s", c.State, o.logs.String())
				}
				if took != 5 || told.OpeningOwed || !heard {
					t.Errorf("the implementer was given entry 2 and runs, no row waits, and it was not told of version 5\n%s", o.logs.String())
				}
			})
		}
	}
}

// TestSJTARoleThatLeavesWhileAMessageWaits: the message with news waits unwritten, the role leaves the setting, and the
// agent's next process is typed. The news comes once, or twice as the limit L10 says: where the typed task reached the
// session before the message and is taken after it.
func TestSJTARoleThatLeavesWhileAMessageWaits(t *testing.T) {
	t.Parallel()
	for _, taken := range []bool{false, true} {
		t.Run(fmt.Sprintf("the typed task is taken before the message runs=%t", taken), func(t *testing.T) {
			t.Parallel()
			o := sjtNew(t, 1, sjtOptions{worker: claim.RoleTester, toggles: true})
			o.settings[claim.RoleArchitect], o.settings[claim.RoleTester] = true, true
			o.silent = true
			o.begins()
			architect, of := o.agents[0], sjtRecord{pathRoot, record.AudienceArchitect}
			o.propose()
			o.approveLatest()
			o.runsKinds(record.OutboxKindDesignChanges, record.OutboxKindSupervise)
			if message, waits := o.messageOf(architect); sjtHead && (!waits || message.written) {
				t.Fatalf("UNKNOWN: the message waits=%t, written=%t", waits, message.written)
			}
			o.personStops(architect)
			o.sets(claim.RoleArchitect, false)
			o.restart()
			o.personRetries(architect)
			o.answers(architect)
			if _, machine, _ := o.claimOf(architect); machine.TakesTasksByCommand() {
				t.Fatal("UNKNOWN: the new process of the architect is by command")
			}
			o.runsKinds(record.OutboxKindDesignChanges, record.OutboxKindSupervise)
			if c, _, _ := o.claimOf(architect); taken && o.untaken(c) {
				o.turns(architect)
			}
			o.runsKinds(record.OutboxKindAgentMessage)
			o.settlesAlone()
			var said []string
			for _, x := range o.heard {
				if x.agent == architect && x.news[of] == 5 {
					said = append(said, x.key)
				}
			}
			t.Logf("OBSERVED head=%t: the architect heard version 5 by %q; %d rows wait\n%s", sjtHead, said, len(o.queued()), strings.Join(o.order, "\n"))
			switch {
			case len(said) == 1:
			case len(said) == 2 && sjtHead && !taken && strings.HasPrefix(said[1], "typed"):
				t.Logf("OBSERVED L10: the typed task that the session had already repeats the news of the message")
			default:
				t.Errorf("the architect heard version 5 %d times, by %q, want once", len(said), said)
			}
		})
	}
}

// TestSJTAnOwnersRetroBesideAChildsNews: the message of the architect's own retro waits, and the look leaves all news of
// the architect to it. The architect also holds a child in accepting, whose news that message does not say.
func TestSJTAnOwnersRetroBesideAChildsNews(t *testing.T) {
	t.Parallel()
	if !sjtHead {
		t.Skip("the base has no message that names its start")
	}
	o := sjtNew(t, 1, sjtOptions{worker: claim.RoleTester, child: true})
	o.silent = true
	o.begins()
	id := o.ownersRetro()
	o.propose()
	o.approveLatest()
	o.runsKinds(record.OutboxKindDesignChanges, record.OutboxKindSupervise)
	o.runsKinds(record.OutboxKindAgentMessage)
	o.settlesAlone()
	_, _, held := rowUnder(t, o.pool, id)
	t.Logf("OBSERVED: the architect was told of version %d for the tree and of version %d for the child it holds; the message waits=%t, %d rows wait\n%s",
		o.took(o.agents[0].told[0]), o.took(o.agents[0].told[1]), held, len(o.queued()), strings.Join(o.order, "\n"))
	if got := o.took(o.agents[0].told[1]); got != 5 {
		t.Errorf("the news of the child stays at version %d and no row waits", got)
	}
}

// TestSJTThePhaseMovesBeforeTheTextIsSent: the news of the tester is written or stored and Envoy does not take it. The
// tester completes its phase. It only observes whether the reviewer's start says that news, for the head and for the base.
func TestSJTThePhaseMovesBeforeTheTextIsSent(t *testing.T) {
	t.Parallel()
	o := sjtNew(t, 1, sjtOptions{worker: claim.RoleTester})
	o.settings[claim.RoleReviewer] = true
	o.silent = true
	o.begins()
	tester, of := o.agents[1], sjtRecord{pathRoot, record.AudienceHolder}
	o.propose()
	o.approveLatest()
	o.runsKinds(record.OutboxKindDesignChanges, record.OutboxKindSupervise)
	for _, row := range o.queued() {
		if row.kind == record.OutboxKindAgentMessage && o.tokenOf(row) == tester.token {
			o.mode = sjtNoAnswer
			o.note("runs %s", o.named(row))
			o.runID(row.id)
		}
	}
	if o.count["sends that did not reach Envoy"] != 1 {
		t.Fatalf("UNKNOWN: %d sends to the tester failed, want one\n%s", o.count["sends that did not reach Envoy"], strings.Join(o.order, "\n"))
	}
	before := o.took(of)
	o.complete(pathRoot)
	o.agents = append(o.agents, &sjtAgent{name: "reviewer", role: claim.RoleReviewer, at: phase.Reviewing, token: mustClaimToken(t, pathRoot, claim.RoleReviewer), entry: 1, told: []sjtRecord{of}})
	o.settlesAlone()
	heard := map[string]bool{}
	for _, x := range o.heard {
		if x.news[of] == 5 {
			heard[x.agent.name] = true
		}
	}
	c, _, found := o.claimOf(o.agents[2])
	t.Logf("OBSERVED head=%t: when the tester's text had not reached Envoy the holder counted as told of version %d; the reviewer is found=%t, %s; who heard version 5 as the holder: %v; %d rows wait\n%s",
		sjtHead, before, found, c.State, heard, len(o.queued()), strings.Join(o.order, "\n"))
}

// ownWords are the numbers of the architect's own words, in the order in which it hears them.
func (o *sjtOrders) ownWords() (numbers []int) {
	for _, x := range o.heard {
		for _, own := range sjtWords.FindAllStringSubmatch(x.text, -1) {
			if x.agent == o.agents[0] {
				numbers = append(numbers, sjtNumber(own[1]))
			}
		}
	}
	return numbers
}

// TestSJTAnOlderStartRunsAgainAfterANewer: the daemon ends before the end of a start is written, a newer start runs first,
// and then the older one runs again. It observes what the architect hears, for the head and for the base.
func TestSJTAnOlderStartRunsAgainAfterANewer(t *testing.T) {
	t.Parallel()
	for _, typed := range []bool{false, true} {
		t.Run(fmt.Sprintf("typed=%t", typed), func(t *testing.T) {
			t.Parallel()
			o := sjtNew(t, 1, sjtOptions{worker: claim.RoleTester})
			o.settings[claim.RoleArchitect], o.settings[claim.RoleTester] = !typed, !typed
			o.silent = true
			o.begins()
			o.architectStarts()
			older := o.own[1].start
			o.diesAt(o.rowOf(older), 3)
			o.restart()
			o.architectStarts()
			newer := o.own[2].start
			o.note("runs start %d", newer)
			o.runID(newer)
			for range 3 {
				o.turns(o.agents[0])
			}
			o.runsKinds(record.OutboxKindAgentMessage)
			o.note("runs start %d again", older)
			o.runID(older)
			o.settlesAlone()
			t.Logf("OBSERVED head=%t typed=%t: the architect hears its own words %v; %d rows wait\n%s", sjtHead, typed, o.ownWords(), len(o.queued()), strings.Join(o.order, "\n"))
			if !slices.Contains(o.ownWords(), 3) {
				t.Errorf("the architect never heard its newest words, only %v", o.ownWords())
			}
		})
	}
}

// TestSJTARoleThatLeavesBeforeTheEndOfAStart: a start with words of its own ran by command, the daemon ended before the
// end of that row, and the role leaves the setting before the row runs again. No person stops the agent.
func TestSJTARoleThatLeavesBeforeTheEndOfAStart(t *testing.T) {
	t.Parallel()
	for _, leaves := range []bool{false, true} {
		t.Run(fmt.Sprintf("the role leaves=%t", leaves), func(t *testing.T) {
			t.Parallel()
			o := sjtNew(t, 1, sjtOptions{worker: claim.RoleTester, toggles: true})
			o.settings[claim.RoleArchitect], o.settings[claim.RoleTester] = true, true
			o.silent = true
			o.begins()
			architect := o.agents[0]
			o.architectStarts()
			start := o.own[1].start
			o.diesAt(o.rowOf(start), 3)
			if leaves {
				o.sets(claim.RoleArchitect, false)
			}
			o.restart()
			o.processEnds(architect, false)
			o.note("runs start %d again", start)
			o.runID(start)
			o.settlesAlone()
			_, machine, _ := o.claimOf(architect)
			t.Logf("OBSERVED head=%t, the role leaves=%t: the architect is by command=%t and hears its own words %v; %d rows wait\n%s",
				sjtHead, leaves, machine.TakesTasksByCommand(), o.ownWords(), len(o.queued()), strings.Join(o.order, "\n"))
			if !leaves && !slices.Contains(o.ownWords(), 2) {
				t.Errorf("the architect never heard its own words 2, only %v", o.ownWords())
			}
		})
	}
}

func (o *sjtOrders) rowOf(id int64) pathRow {
	o.t.Helper()
	for _, row := range o.queued() {
		if row.id == id {
			return row
		}
	}
	o.t.Fatalf("UNKNOWN: row %d does not wait\n%s", id, strings.Join(o.order, "\n"))
	return pathRow{}
}

// TestSJTAStartOfNewsWithoutAClaim: a start of news runs for a role of the setting, and no claim holds the role.
func TestSJTAStartOfNewsWithoutAClaim(t *testing.T) {
	t.Parallel()
	o := sjtNew(t, 1, sjtOptions{worker: claim.RoleImplementer})
	id := enqueueID(t, o.pool, o.records, mustOutboxRow(t, pathRoot, record.SuperviseRequest{Op: "start", Tree: pathRoot, Role: claim.RoleImplementer,
		Generation: 1, Phase: o.agents[1].at, News: true}, time.Now()))
	func() {
		defer func() {
			if failure := recover(); failure != nil {
				t.Errorf("head=%t: the daemon panics: %v", sjtHead, failure)
			}
		}()
		o.later(10 * time.Minute)
		runLeased(t, o.runner, id)
	}()
	_, why, held := rowUnder(t, o.pool, id)
	t.Logf("OBSERVED head=%t: the start of news waits=%t (%s)", sjtHead, held, why)
}

// TestSJTAnOlderDaemonKeepsTheMessage is point 6. It runs on the base: a message that a newer daemon stored, not written,
// written, and written with no text. The rows beside it go on. With SJT_OLDER_CONTROL set it runs on the head too, as a
// control that has to go red there, because the newer daemon writes, sends and ends the message.
func TestSJTAnOlderDaemonKeepsTheMessage(t *testing.T) {
	t.Parallel()
	if sjtHead && os.Getenv("SJT_OLDER_CONTROL") == "" {
		t.Skip("only the base is the older daemon")
	}
	for _, first := range []string{"", `{"message":"Own words 7.","payload":"null","dedupe_key":"key-of-the-newer-daemon"}`, `{"message":"","payload":"null","dedupe_key":"key-of-the-newer-daemon"}`} {
		t.Run(fmt.Sprintf("written=%q", first), func(t *testing.T) {
			t.Parallel()
			o := sjtNew(t, 1, sjtOptions{worker: claim.RoleTester})
			o.silent = true
			o.begins()
			architect := o.agents[0]
			heard := len(o.heard)
			request := fmt.Sprintf(`{"op":"start","tree":%q,"role":"architect","generation":1,"entry":7,"task":"Own words 7."}`, pathRoot)
			payload := fmt.Sprintf(`{"role":"architect","session":"","start":true,"text":"","of":{"agent":%q,"news":true,"request":%s}}`, architect.token, request)
			now := time.Now().UTC()
			id := enqueueID(t, o.pool, o.records, record.OutboxRow{Kind: record.OutboxKindAgentMessage, Issue: pathRoot, Payload: json.RawMessage(payload), NextAt: now, CreatedAt: now})
			if first != "" {
				if _, err := o.pool.Exec(o.ctx, `update outbox set first_publish = $2::jsonb where id = $1`, id, first); err != nil {
					t.Fatal(err)
				}
			}
			written := func() (text string) {
				if err := o.pool.QueryRow(o.ctx, `select coalesce(first_publish::text, '') from outbox where id = $1`, id).Scan(&text); err != nil && !errors.Is(err, pgx.ErrNoRows) {
					t.Fatal(err)
				}
				return text
			}
			before, _, _ := rowUnder(t, o.pool, id)
			writtenBefore := written()
			if (first == "") != (writtenBefore == "") {
				t.Fatalf("UNKNOWN: the stored text is %q, want %q", writtenBefore, first)
			}
			rows := func() (ids []int64) {
				list, err := o.pool.Query(o.ctx, `select id from outbox where kind in ('design_changes', 'supervise', 'agent_message') order by id`)
				if err != nil {
					t.Fatal(err)
				}
				if ids, err = pgx.CollectRows(list, pgx.RowTo[int64]); err != nil {
					t.Fatal(err)
				}
				return ids
			}
			run := func() {
				for _, next := range rows() {
					o.runID(next)
				}
			}
			run()
			run()
			o.latest++
			o.dispatchEvent(intake.DispatchArtifactVersion, o.latest)
			o.dispatchEvent(intake.DispatchArtifactApproved, o.latest)
			o.approved = o.latest
			o.openings++
			run()
			o.restart()
			for range 6 {
				run()
			}
			after, why, held := rowUnder(t, o.pool, id)
			writtenAfter := written()
			var attempts int
			if err := o.pool.QueryRow(o.ctx, `select attempts from outbox where id = $1`, id).Scan(&attempts); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				t.Fatal(err)
			}
			left := rows()
			var said []string
			for _, x := range o.heard[heard:] {
				said = append(said, fmt.Sprintf("row %d to the %s: %.120q", x.row, x.agent.name, x.text))
			}
			t.Logf("OBSERVED on the base: the message waits=%t after %d tries (%s); written text %q; rows left %v; the architect counts as told of version %d; the agents heard %d texts:\n%s",
				held, attempts, why, writtenAfter, left, o.took(architect.told[0]), len(said), strings.Join(said, "\n"))
			if !held || string(after.Payload) != string(before.Payload) || attempts < 3 || first == "" && !strings.Contains(why, "unknown field") {
				t.Errorf("the older daemon did not keep the message as it was: held=%t, %d tries, %s", held, attempts, after.Payload)
			}
			if writtenAfter != writtenBefore {
				t.Errorf("the older daemon changed the written text from %q to %q", writtenBefore, writtenAfter)
			}
			if len(left) != 1 || left[0] != id {
				t.Errorf("rows %v are left, want the message %d alone", left, id)
			}
			if slices.ContainsFunc(o.heard, func(x *sjtText) bool { return x.row == id }) {
				t.Error("the older daemon sent something for the message")
			}
			if o.took(architect.told[0]) != 5 {
				t.Errorf("the architect counts as told of version %d, want 5 from the rows beside the message", o.took(architect.told[0]))
			}
		})
	}
}

// --- point 2: many executors at the same time

type sjtCrowdText struct {
	*sjtText
	openings map[string]int
}

type sjtCrowd struct {
	o       *sjtOrders
	mu      sync.Mutex
	rnd     *rand.Rand
	written map[string]record.FirstPublish
	texts   map[string]*sjtCrowdText
	order   []*sjtCrowdText
	active  map[int64]int
	ofAgent map[string]int
	count   map[string]int
	wrong   []string
}

func (c *sjtCrowd) bad(format string, args ...any) {
	c.wrong = append(c.wrong, fmt.Sprintf(format, args...))
}

func (c *sjtCrowd) pause(most int) {
	c.mu.Lock()
	wait := 0
	if c.rnd.IntN(3) == 0 {
		wait = c.rnd.IntN(most * 1000)
	}
	c.mu.Unlock()
	time.Sleep(time.Duration(wait) * time.Microsecond)
}

type sjtSlowRecords struct {
	record.Store
	c *sjtCrowd
}

func (s sjtSlowRecords) Issue(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	s.c.pause(4)
	return s.Store.Issue(ctx, tx, key)
}

func (s sjtSlowRecords) KeepFirstPublish(ctx context.Context, tx pgx.Tx, id int64, lease string, first record.FirstPublish, withholding *record.Withholding) (record.FirstPublish, error) {
	s.c.pause(8)
	kept, err := s.Store.KeepFirstPublish(ctx, tx, id, lease, first, withholding)
	s.c.mu.Lock()
	if err == nil {
		s.c.written[kept.DedupeKey] = kept
		s.c.count["texts written, with those rolled back"]++
	} else {
		s.c.count["writes refused, because another executor has the row"]++
	}
	s.c.mu.Unlock()
	s.c.pause(8)
	return kept, err
}

func (c *sjtCrowd) send(_ context.Context, msg notify.Message) error {
	c.pause(6)
	var to *sjtAgent
	for _, a := range c.o.agents {
		if machine, found := c.o.sup.Machine(a.token); found && machine.Published().Session == msg.Target {
			to = a
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.count["sends"]++
	kept, known := c.written[msg.IdempotencyKey]
	if to == nil || !known || kept.Message != msg.Text {
		c.bad("%q goes to %q under the key %s, whose text is written=%t as %q", msg.Text, msg.Target, msg.IdempotencyKey, known, kept.Message)
		return nil
	}
	if c.rnd.IntN(12) == 0 {
		c.count["sends that did not reach Envoy"]++
		return errors.New("envoy does not answer")
	}
	x := c.texts[msg.IdempotencyKey]
	switch {
	case x == nil:
		x = &sjtCrowdText{sjtText: sjtParse(0, msg.IdempotencyKey, msg.Text, to), openings: map[string]int{}}
		if kept.Payload != "null" {
			var news record.DeliveryNews
			if err := json.Unmarshal([]byte(kept.Payload), &news); err != nil {
				c.bad("the news of %s is %q: %v", msg.IdempotencyKey, kept.Payload, err)
			}
			for _, opening := range news.Openings {
				x.openings[fmt.Sprintf("%s %s", opening.Issue, opening.Audience)] = opening.Seq
			}
		}
		c.texts[msg.IdempotencyKey] = x
		c.order = append(c.order, x)
	case x.text != msg.Text || x.agent != to:
		c.bad("under the key %s went %q and now goes %q", msg.IdempotencyKey, x.text, msg.Text)
	default:
		c.count["texts sent again"]++
	}
	if c.rnd.IntN(8) == 0 {
		c.count["answers lost"]++
		return errors.New("the answer of Envoy was lost")
	}
	return nil
}

// executes is one executor: it takes any row that is due, runs it, and ends it, also when its lease has ended meanwhile.
func (c *sjtCrowd) executes(ctx context.Context, stop <-chan struct{}) {
	runner := c.o.runner
	for {
		select {
		case <-stop:
			return
		default:
		}
		var row record.OutboxRow
		var claimed bool
		rows, err := c.o.pool.Query(ctx, `select id from outbox where kind in ('design_changes', 'supervise', 'agent_message')`)
		if err != nil {
			continue
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil || len(ids) == 0 {
			time.Sleep(2 * time.Millisecond)
			continue
		}
		c.mu.Lock()
		id := ids[c.rnd.IntN(len(ids))]
		c.mu.Unlock()
		if err := store.Transact(ctx, c.o.pool, func(ctx context.Context, tx pgx.Tx) (err error) {
			row, claimed, err = runner.records.ClaimRow(ctx, tx, id, runner.now().UTC(), outboxLease)
			return err
		}); err != nil || !claimed {
			time.Sleep(time.Millisecond)
			continue
		}
		var of struct {
			Of *struct {
				Agent string `json:"agent"`
			} `json:"of"`
		}
		_ = json.Unmarshal(row.Payload, &of)
		agent := ""
		if of.Of != nil {
			agent = of.Of.Agent
		}
		c.mu.Lock()
		c.count["runs"]++
		if c.active[id]++; c.active[id] > 1 {
			c.count["runs of a row that another executor still ran"]++
		}
		if agent != "" {
			if c.ofAgent[agent]++; c.ofAgent[agent] > 1 {
				c.count["runs of a message beside another run of the same agent's messages"]++
			}
		}
		c.mu.Unlock()
		c.pause(5)
		err = runner.execute(ctx, row)
		c.pause(5)
		runner.settle(ctx, row, err)
		c.mu.Lock()
		c.active[id]--
		if agent != "" {
			c.ofAgent[agent]--
		}
		c.mu.Unlock()
	}
}

// watches looks all the time for two written messages of one agent.
func (c *sjtCrowd) watches(ctx context.Context, stop <-chan struct{}) {
	for {
		select {
		case <-stop:
			return
		case <-time.After(2 * time.Millisecond):
		}
		var written, twice int
		if err := c.o.pool.QueryRow(ctx, `select coalesce(sum(n), 0), count(*) filter (where n > 1) from (select count(*) n from outbox
			where kind = 'agent_message' and first_publish is not null and payload ? 'of' group by payload->'of'->>'agent') agents`).Scan(&written, &twice); err != nil {
			continue
		}
		c.mu.Lock()
		if written > 0 {
			c.count["looks that found a written message"]++
		}
		if twice > 0 && !slices.Contains(c.wrong, "two messages of one agent are written and wait at one time") {
			c.bad("two messages of one agent are written and wait at one time")
		}
		c.mu.Unlock()
	}
}

func sjtCrowded(t *testing.T, seed uint64, totals *sjtTotals) {
	o := sjtNew(t, seed, sjtOptions{worker: sjtWorkers[seed%3], child: seed%4 == 0})
	o.begins()
	o.report()
	began := len(o.heard)
	c := &sjtCrowd{o: o, rnd: rand.New(rand.NewPCG(seed, 2)), written: map[string]record.FirstPublish{}, texts: map[string]*sjtCrowdText{},
		active: map[int64]int{}, ofAgent: map[string]int{}, count: map[string]int{}}
	o.runner.records = sjtSlowRecords{Store: o.records, c: c}
	o.runner.reportSender = c.send
	o.silent = true
	ctx, cancel := context.WithCancel(o.ctx)
	defer cancel()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() { c.executes(ctx, stop) })
	}
	wg.Go(func() { c.watches(ctx, stop) })
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(25 * time.Millisecond):
				o.later(outboxLease + time.Second)
			}
		}
	})
	stops := seed%2 == 1
	for range 14 {
		switch pick := o.rnd.IntN(12); {
		case pick < 5:
			o.propose()
			o.approveLatest()
		case pick < 7:
			o.asksForChanges()
			o.approveLatest()
		case pick < 9 && !stops:
			o.architectStarts()
		case pick < 10:
			a := o.agents[o.rnd.IntN(2)]
			o.processEnds(a, false)
			o.answers(a)
		case stops:
			a := o.agents[o.rnd.IntN(2)]
			o.personStops(a)
			o.personRetries(a)
			o.answers(a)
		}
		time.Sleep(time.Duration(10+o.rnd.IntN(50)) * time.Millisecond)
	}
	close(stop)
	wg.Wait()
	for range 3 {
		o.later(10 * time.Minute)
		o.rests()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if left := o.queued(); len(left) > 0 {
		for _, row := range left {
			_, why, _ := rowUnder(t, o.pool, row.id)
			c.bad("at rest %s waits: %s", o.named(row), why)
		}
	}
	for _, a := range o.agents {
		last, again := "", map[string]bool{"Own words 1.": true}
		opening := map[string]int{}
		news := map[sjtRecord]int{}
		for _, x := range c.order {
			if x.agent != a {
				continue
			}
			for of, version := range x.news {
				if version <= news[of] {
					c.bad("the %s hears version %d for %v after version %d", a.name, version, of, news[of])
				}
				news[of] = version
			}
			for of, seq := range x.openings {
				if seq <= opening[of] {
					c.bad("the %s hears the opening %d of %s after the opening %d", a.name, seq, of, opening[of])
				}
				opening[of] = seq
			}
			if (len(x.openings) > 0) != (x.opened > 0) {
				c.bad("the text %q has the openings %v", x.text, x.openings)
			}
			for _, own := range sjtWords.FindAllString(x.text, -1) {
				if again[own] {
					c.bad("the %s hears %q again", a.name, own)
				}
				last, again[own] = own, true
			}
		}
		for _, of := range a.told {
			told := o.toldOf(of.issue, of.audience)
			took, _ := told.Took(record.DesignStepSpec)
			if took != o.approved || told.OpeningOwed || o.approved > 4 && news[of] != o.approved {
				c.bad("the %s counts as told of version %d for %v (opening owed=%t) and heard version %d; version %d is approved", a.name, took, of, told.OpeningOwed, news[of], o.approved)
			}
		}
		if n := len(o.own); a.role == claim.RoleArchitect && n > 1 && last != o.own[n-1].words {
			c.bad("the architect heard %q last, want %q", last, o.own[n-1].words)
		}
	}
	if len(c.wrong) > 0 {
		var said strings.Builder
		for _, x := range c.order {
			fmt.Fprintf(&said, "\n  %s to the %s: %v openings %v: %.200q", x.key, x.agent.name, x.news, x.openings, x.text)
		}
		logs := strings.Split(o.logs.String(), "\n")
		t.Fatalf("CROWD SEED %d: %s\norder:\n  %s\nheard after the first %d:%s\nlog:\n%s", seed, strings.Join(c.wrong, "\n"), strings.Join(o.order, "\n  "), began, said.String(),
			strings.Join(logs[max(0, len(logs)-60):], "\n"))
	}
	if c.count["runs of a row that another executor still ran"] == 0 || len(c.order) == 0 {
		t.Fatalf("UNKNOWN: seed %d: no two executors ran one row, or nobody heard a text: %v", seed, c.count)
	}
	for what, n := range c.count {
		o.count["crowd: "+what] += n
	}
	totals.add(o)
	totals.mu.Lock()
	totals.count["crowd: texts heard"] += len(c.order)
	totals.mu.Unlock()
}

// TestSJTManyExecutors is point 2: five executors run the rows of the same agents, and leases end while they run.
func TestSJTManyExecutors(t *testing.T) {
	t.Parallel()
	if !sjtHead {
		t.Skip("the base has no message that names its start")
	}
	totals := &sjtTotals{}
	t.Cleanup(func() { totals.print(t) })
	first, n := sjtSeeds(t, 80)
	for i := range n {
		seed := 700000 + uint64(first+i)
		t.Run(fmt.Sprintf("seed_%d", seed), func(t *testing.T) {
			t.Parallel()
			sjtCrowded(t, seed, totals)
		})
	}
}
