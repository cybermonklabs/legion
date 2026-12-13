//go:build e2e

// The delivery-rank proof's check and step of the three lines the daemon writes for the rank state
// of its project: admit.RankStartLine at each start, admit.RankUnreadLine at each write of the
// state unread and for each answer it sets aside, and admit.RankTakenLine for each decision it
// takes. It holds the check TestDeliveryRankLive runs after every step (checkRankLines) over every
// project and proxy the step made, and the step c-decision-lines (rankDecisionLines), which boots,
// takes decisions, holds and refuses reads, closes a decision and restarts the daemon. Both read
// the lines and hold them to the store and the proxy through the reader of
// delivery_rank_lines_reader_live_test.go (rankLineRegistry, rankRead). Every expected value comes
// from the store (the boots it records, the rank state it holds, the history of every write of
// that state and the processed-event mark of every read of Dispatch the daemon applied, which
// triggers the proof installs keep), from the proxy's record of each rank exchange (the ask the
// daemon sent, Dispatch's answer, and the moments the request reached the proxy and its answer
// left it), from the line the daemon writes as it starts to serve, or from the moments the proof
// drove and read at, and never from the line under test, but for its own moment, which is bounded
// rather than named.
package daemon

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// checkRankLines is the check TestDeliveryRankLive runs after each step: it holds the delivery-rank
// lines of every project the step made to its store and its proxy (rankRead.hold), once they
// settle, and prints each line it read. The boots of the archived base daemon, whose log the check
// cannot read, are named and left out, and so is a project only that daemon ran.
func (p *deliveryRankProof) checkRankLines() {
	t := p.t
	t.Helper()
	projects, proxies := p.rankLines.registered()
	if len(projects) == 0 {
		p.note("the step made no project of its own, so no daemon of it wrote a rank line")
		return
	}
	for _, r := range projects {
		read, held := p.rankLines.settled(r, rankProxyOf(r, proxies), "the rank lines of "+r.cfg.Project, nil)
		if held.skipped != "" {
			p.note("%s: %s", r.cfg.Project, held.skipped)
			continue
		}
		for _, note := range held.notes {
			p.note("%s", note)
		}
		for _, line := range read.lines {
			if line.msg != daemonStartedLine {
				p.note("read back: %s", line.shown())
			}
		}
	}
}

// noRouteLines holds the reads a Dispatch with no delivery-rank route answered to their lines, once
// the state shows the unread state those reads leave: each RankUnreadLine that sets an answer aside
// names record.RankReasonNoRoute and the since the store holds, word for word, and the daemon took
// no decision.
func (p *deliveryRankProof) noRouteLines(a *rankProject) {
	t := p.t
	t.Helper()
	read, held := p.rankLines.settled(a, nil, "the lines of the reads old Dispatch answered with no route", func(read rankRead, _ rankHeld) bool {
		return len(read.answered()) > 0
	})
	stored := read.state
	if stored.Unread == nil || stored.Unread.Reason != record.RankReasonNoRoute {
		t.Fatalf("the store holds the rank state %s, want the unread state %q", compactValue(stored), record.RankReasonNoRoute)
	}
	for _, line := range read.answered() {
		if !rankSetAside(line) {
			t.Fatalf("the daemon took a decision from a Dispatch with no delivery-rank route: %s", line.shown())
		}
		want := maps.Clone(held.want[line.at])
		want["reason"], want["since"] = record.RankReasonNoRoute, stored.Unread.Since
		p.wantKeys("the set-aside line of a read old Dispatch answered with no delivery-rank route", line, want)
	}
}

// rankLineStep is the step c-decision-lines over its one project, r, whose daemon reads Dispatch
// through proxy. seen keeps, for each decision a read of the state by the step showed current, the
// moment that read first answered; waited is each decision the step waited for, by its read_at.
type rankLineStep struct {
	*deliveryRankProof
	r      *rankProject
	proxy  *rankProxy
	seen   []rankSeen
	waited []time.Time
}

// rankSeen is the moment at which a read of the state first showed the decision read at readAt
// current.
type rankSeen struct{ readAt, at time.Time }

// rankDecisionLines is the step c-decision-lines. One project with one slot reads Dispatch through
// a proxy. It boots on a fresh database with its first read held (firstBoot), takes decisions for
// a line of a holder and two waiting starts, holds a read and moves a waiting issue meanwhile
// (setAside), refuses reads (refused), takes a decision again and moves a waiting issue of that
// decision's read set with the next read held (closing), restarts the daemon (restart), and then
// holds every read the step made to its line (everyDecision).
func (p *deliveryRankProof) rankDecisionLines() {
	t := p.t
	board := p.board()
	a := board.project("A", rankBoard, 1)
	proxy := newRankProxy(t, board.server.base, nil)
	a.cfg.DispatchURL = proxy.url
	s := &rankLineStep{deliveryRankProof: p, r: a, proxy: proxy}

	first := proxy.hold(t)
	beforeBoot := time.Now()
	a.boot()
	booted := time.Now()
	p.snapshot(first)
	s.firstBoot(beforeBoot, booted)
	first.open()
	s.current("the first decision, of the empty line")

	holder := a.putHolder("Decision line occupant")
	n1, n2 := a.file("Earliest waiting entry", 2, nil), a.file("Following waiting entry", 2, nil)
	a.todo(n1, n2)
	s.current("the decision of a line with a holder and two waiting starts", n1.Key, n2.Key)

	held := p.holdAfterFree(a, proxy, holder, n1.Key, n2.Key)
	moved := a.before(n2.Key, n1.Key)
	a.waitIssueApplied(moved)
	before := s.storedNow()
	reread := proxy.hold(t)
	released := time.Now()
	held.open()
	p.note("released the answer held over the move of %s at %s", n2.Key, released.Format(time.RFC3339Nano))
	p.snapshot(reread, n2.Key, n1.Key)
	s.setAside(released, before)
	reread.open()
	a.newWinner(n2)
	s.current("the decision once "+n2.Key+" holds the slot", n1.Key)

	proxy.refusing(true)
	p.note("the proxy refuses the reads of %s", a.cfg.Project)
	n3 := a.file("Latest waiting entry", 2, nil)
	a.todo(n3)
	s.refused()
	proxy.refusing(false)
	p.note("the proxy stopped refusing the reads of %s", a.cfg.Project)
	shown := s.current("the decision read once the proxy stopped refusing", n1.Key, n3.Key)

	reread = proxy.hold(t)
	published := time.Now()
	moved = a.before(n3.Key, n1.Key)
	p.note("moved %s, which waits for a slot, before %s at sequence %d", n3.Key, n1.Key, moved.LastSeq)
	p.snapshot(reread, n3.Key, n1.Key)
	s.closing(*shown.Admission.Rank.ReadAt, n3.Key, published)

	s.restart()
	s.current("the decision the restarted daemon takes", n3.Key, n1.Key)
	s.everyDecision()
}

// settled is the step's read of its project's lines once they settle (rankLineRegistry.settled).
func (s *rankLineStep) settled(what string, want func(rankRead, rankHeld) bool) (rankRead, rankHeld) {
	s.t.Helper()
	return s.rankLines.settled(s.r, s.proxy, what, want)
}

// storedNow is the rank state the store holds now.
func (s *rankLineStep) storedNow() record.RankState {
	t := s.t
	t.Helper()
	project := s.r.cfg.Project
	state, err := store.ReadOnly(t.Context(), s.r.pool, "read the rank state of "+project, func(ctx context.Context, tx pgx.Tx) (record.RankState, error) {
		return record.NewStore().RankState(ctx, tx, project)
	})
	if err != nil {
		t.Fatal(err)
	}
	return state
}

// saw keeps the moment state, a read of the state that has just answered, showed its decision
// current, where no earlier read of the step showed that decision.
func (s *rankLineStep) saw(state api.State) {
	at := time.Now()
	rank := state.Admission.Rank
	if rank == nil || rank.ReadAt == nil || rank.Unread != nil {
		return
	}
	if !slices.ContainsFunc(s.seen, func(seen rankSeen) bool { return seen.readAt.Equal(*rank.ReadAt) }) {
		s.seen = append(s.seen, rankSeen{readAt: *rank.ReadAt, at: at})
	}
}

// rankShown polls GET /legion/v1/state as rankProject.wait does until want holds of it, keeping
// each decision it shows current (saw), and answers that state.
func (s *rankLineStep) rankShown(what string, want func(api.State) bool) api.State {
	s.t.Helper()
	return s.r.wait(what, func(state api.State) bool {
		s.saw(state)
		return want(state)
	})
}

// current waits until the state shows a current decision of the step's setting that orders the
// line as order (rankCurrent), keeps that decision as one the step waited for, and answers that
// state.
func (s *rankLineStep) current(what string, order ...string) api.State {
	s.t.Helper()
	state := s.rankShown(what, func(state api.State) bool { return rankCurrent(state, rankBoard, order...) })
	s.waited = append(s.waited, *state.Admission.Rank.ReadAt)
	return state
}

// wantUnread holds line, a RankUnreadLine, to want and to stored, the rank state the store held
// as the step read the line: the line names stored's unread reason and since word for word, which
// GET /legion/v1/state's admission.rank.unread shows too.
func (s *rankLineStep) wantUnread(what string, line decisionLine, stored record.RankState, want map[string]any) {
	t := s.t
	t.Helper()
	if stored.Unread == nil {
		t.Fatalf("%s: the store holds the rank state %s, with no unread state", what, compactValue(stored))
	}
	shown := s.r.d.state().Admission.Rank
	if shown == nil || shown.Unread == nil || shown.Unread.Reason != stored.Unread.Reason || !shown.Unread.Since.Equal(stored.Unread.Since) {
		t.Fatalf("%s: GET /legion/v1/state shows the rank %+v, and the store holds the unread state %+v", what, shown, *stored.Unread)
	}
	want["reason"], want["since"] = stored.Unread.Reason, stored.Unread.Since
	s.wantKeys(what, line, want)
}

// firstBoot holds the lines of the first boot, on a fresh database, while the proxy holds the
// boot's first read, so the boot's unread state stands: one RankStartLine, written between the
// moment the proof booted the daemon and the moment the daemon served, naming the state none and
// no decision, deadline or unread state; and after it one RankUnreadLine, the boot's write, which
// concerns no ask and names the unread state the store holds.
func (s *rankLineStep) firstBoot(beforeBoot, booted time.Time) {
	t := s.t
	t.Helper()
	read, _ := s.settled("the lines of the first boot", func(read rankRead, _ rankHeld) bool {
		return len(withMessage(read.lines, admit.RankStartLine)) == 1 && len(withMessage(read.lines, admit.RankUnreadLine)) == 1
	})
	stored := read.state
	if stored.Decision != nil || stored.Unread == nil || stored.Unread.Reason != record.RankReasonBoot {
		t.Fatalf("the store holds the rank state %s while the boot's first read is held, want the boot's unread state alone", compactValue(stored))
	}
	start := withMessage(read.lines, admit.RankStartLine)[0]
	at := start.instant(t, "at")
	if at.Before(beforeBoot) || at.After(booted) {
		t.Fatalf("the start line %s names a moment outside the boot, from %s to %s", start.shown(), beforeBoot.Format(time.RFC3339Nano), booted.Format(time.RFC3339Nano))
	}
	s.wantKeys("the start line of the first boot, on a fresh database", start, map[string]any{"project": s.r.cfg.Project, "at": at, "state": "none"})
	unread := withMessage(read.lines, admit.RankUnreadLine)[0]
	if unread.at < start.at {
		t.Fatalf("the boot's unread line %s was written before its start line %s", unread.shown(), start.shown())
	}
	s.wantUnread("the boot's unread line", unread, stored, map[string]any{"project": s.r.cfg.Project, "at": unread.instant(t, "at"), "setAside": false, "written": true})
}

// setAside holds the line of the read the proxy held while a waiting issue moved, released at
// released, while the proxy holds the read after it, so the state that read set aside stands: the
// one line that answers a read after the release, which sets the answer aside, written after the
// release, naming the ask of the read the store records it answers (rankHeld.asks) and the unread
// state the store holds. It wrote that state where the state before the release, before, held
// another reason.
func (s *rankLineStep) setAside(released time.Time, before record.RankState) {
	t := s.t
	t.Helper()
	read, held := s.settled("the line of the held read", func(read rankRead, _ rankHeld) bool {
		return len(linesAfter(read.answered(), released)) > 0
	})
	answers := linesAfter(read.answered(), released)
	if len(answers) != 1 || !rankSetAside(answers[0]) {
		t.Fatalf("the daemon answered the read the proxy held with %s, want one line that sets it aside", shownAll(answers))
	}
	line := answers[0]
	at := line.instant(t, "at")
	if !at.After(released) {
		t.Fatalf("the line %s names a moment before the release at %s", line.shown(), released.Format(time.RFC3339Nano))
	}
	stored := read.state
	if stored.Unread == nil {
		t.Fatalf("the store holds the rank state %s once the held read was set aside", compactValue(stored))
	}
	wrote := before.Unread == nil || before.Unread.Reason != stored.Unread.Reason
	s.wantUnread("the line of the held read, set aside", line, stored, map[string]any{"project": s.r.cfg.Project, "askId": held.asks[line.at], "at": at, "setAside": true, "written": wrote})
}

// refused holds the lines of the reads the proxy refused, once the state shows the unread state
// they leave: each refused read has the next line that answers a read after its refusal, which
// sets it aside and names the ask of the read the store records it answers (rankHeld.asks) and the
// unread state the store holds word for word, with a since before its own moment: the moment the
// wait began, at the change that made the daemon read, and not the line's own. A refused read
// wrote that state where the state before it held another reason, as the first did, and found it
// standing otherwise.
func (s *rankLineStep) refused() {
	t := s.t
	t.Helper()
	s.rankShown("the unread state of the refused read", func(state api.State) bool {
		rank := state.Admission.Rank
		return rank != nil && rank.Unread != nil && strings.Contains(rank.Unread.Reason, "RANK_FIXTURE")
	})
	read, held := s.settled("the lines of the refused reads", func(read rankRead, _ rankHeld) bool {
		return slices.ContainsFunc(read.asked, func(asked rankAsked) bool { return asked.refused })
	})
	stored := read.state
	answers := read.answered()
	for _, asked := range read.asked {
		if !asked.refused {
			continue
		}
		i := slices.IndexFunc(answers, func(line decisionLine) bool { return line.time.After(asked.left) })
		if i < 0 {
			t.Fatalf("the daemon wrote no line for the read the proxy refused at %s", asked.left.Format(time.RFC3339Nano))
		}
		line := answers[i]
		at := line.instant(t, "at")
		if stored.Unread == nil || !stored.Unread.Since.Before(at) {
			t.Fatalf("the line %s of a refused read: the store holds the rank state %s, want an unread state whose wait began before the line", line.shown(), compactValue(stored))
		}
		before := storedBefore(read, held, line)
		s.wantUnread(fmt.Sprintf("the line of the read the proxy refused at %s", asked.left.Format(time.RFC3339Nano)), line, stored,
			map[string]any{"project": s.r.cfg.Project, "askId": held.asks[line.at], "at": at, "setAside": true,
				"written": before.Unread == nil || before.Unread.Reason != stored.Unread.Reason})
	}
}

// closing holds the line that closes the decision read at readAt, while the proxy holds the read
// the close asked for, so the unread state it wrote stands: that decision's read set names key,
// whose move the proof published at published; and the one RankUnreadLine written after that is
// the close, which sets no answer aside, names the ask of the read the store records that
// decision's RankTakenLine answers (rankHeld.asks) and the unread state the store holds, and names
// a moment after the move was published.
func (s *rankLineStep) closing(readAt time.Time, key string, published time.Time) {
	t := s.t
	t.Helper()
	read, held := s.settled("the line that closes the decision read at "+readAt.Format(time.RFC3339Nano), func(read rankRead, _ rankHeld) bool {
		return len(withMessage(linesAfter(read.lines, published), admit.RankUnreadLine)) > 0
	})
	i := slices.IndexFunc(read.lines, func(line decisionLine) bool {
		decision := held.stored[line.at].Decision
		return line.msg == admit.RankTakenLine && decision != nil && decision.ReadAt.Equal(readAt)
	})
	if i < 0 {
		t.Fatalf("no line took the decision read at %s: %s", readAt.Format(time.RFC3339Nano), shownAll(read.lines))
	}
	taken := read.lines[i]
	if _, named := held.stored[taken.at].Decision.ReadSet.Issues[key]; !named {
		t.Fatalf("the decision read at %s does not name %s in its read set: %s", readAt.Format(time.RFC3339Nano), key, taken.shown())
	}
	closedAsk := held.asks[taken.at]
	closes := withMessage(linesAfter(read.lines, published), admit.RankUnreadLine)
	if len(closes) != 1 || rankSetAside(closes[0]) {
		t.Fatalf("the daemon wrote %s after the move of %s, want one line that closes the decision of ask %d", shownAll(closes), key, closedAsk)
	}
	line := closes[0]
	at := line.instant(t, "at")
	if !at.After(published) {
		t.Fatalf("the line %s names a moment before the move of %s was published at %s", line.shown(), key, published.Format(time.RFC3339Nano))
	}
	s.wantUnread(fmt.Sprintf("the line that closes the decision of ask %d at the move of %s", closedAsk, key), line, read.state,
		map[string]any{"project": s.r.cfg.Project, "askId": closedAsk, "at": at, "setAside": false, "written": true})
}

// restart stops the daemon while the proxy holds a read, reads the rank state the stopped daemon
// left in the store, an unread state that keeps its decision, and boots the daemon again on the
// same store, as personHandoverRig.restart does. The new boot's RankStartLine, written between the
// moment the proof booted it and the moment it served, names that state: unread, the decision with
// every key of record.RankDecision, no deadline (the decision has no hidden inputs) and the unread
// reason and since. The boot's unread line after it concerns no ask, names the boot's reason, and
// keeps the moment the stopped daemon's wait began.
func (s *rankLineStep) restart() {
	t := s.t
	t.Helper()
	r := s.r
	r.d.stop()
	left := s.storedNow()
	if left.Decision == nil || left.Unread == nil || left.Decision.HiddenInputs {
		t.Fatalf("the stopped daemon left the rank state %s, want an unread state that keeps a decision with no hidden inputs", compactValue(left))
	}
	s.note("the stopped daemon left the rank state %s", compactValue(left))
	rebindHeldPorts(t, &r.cfg)
	booting := time.Now()
	r.boot()
	settled(t, r.d, "answer its state after the restart", func(api.State) bool { return true })
	booted := time.Now()
	read, held := s.settled("the lines of the restart", func(read rankRead, _ rankHeld) bool {
		starts := withMessage(read.lines, admit.RankStartLine)
		return len(starts) == 2 && len(withMessage(read.lines[starts[1].at+1:], admit.RankUnreadLine)) > 0
	})
	start := withMessage(read.lines, admit.RankStartLine)[1]
	at := start.instant(t, "at")
	if at.Before(booting) || at.After(booted) {
		t.Fatalf("the start line %s names a moment outside the restart, from %s to %s", start.shown(), booting.Format(time.RFC3339Nano), booted.Format(time.RFC3339Nano))
	}
	s.wantKeys("the start line of the restart, naming the state the stopped daemon left", start, map[string]any{"project": r.cfg.Project, "at": at,
		"state": "unread", "decision": rankDecisionKeys(*left.Decision), "unread": map[string]any{"reason": left.Unread.Reason, "since": left.Unread.Since}})
	boot := withMessage(read.lines[start.at+1:], admit.RankUnreadLine)[0]
	s.wantKeys("the restart's unread line", boot, map[string]any{"project": r.cfg.Project, "at": held.want[boot.at]["at"],
		"reason": record.RankReasonBoot, "since": left.Unread.Since, "setAside": false, "written": true})
}

// everyDecision holds every read of the step to its line, once the restarted daemon's decision
// stands. The store records two boots, each with its start line (rankRead.hold). Each answer that
// left the proxy has one line that answers it, in the order of the exchanges: a RankTakenLine of
// that very answer, or a RankUnreadLine that sets it aside, as the step's refused reads and its held
// read are. Each RankTakenLine carries Dispatch's answer as served and the ask of the read the
// store records it answers (wantTaken), and the store holds one decision taken for each.
func (s *rankLineStep) everyDecision() {
	t := s.t
	t.Helper()
	read, held := s.settled("every read of the step", nil)
	if len(read.boots) != 2 {
		t.Fatalf("the store records the boots %v of %s's daemon, want 2", read.boots, read.project)
	}
	var answered []rankAsked
	for _, asked := range read.asked {
		if !asked.left.IsZero() {
			answered = append(answered, asked)
		}
	}
	answers := read.answered()
	if len(answered) != len(answers) {
		t.Fatalf("%d answer(s) left the proxy and the daemon wrote %d line(s) that answer a read, want one for each: %s", len(answered), len(answers), shownAll(answers))
	}
	var took, setAside int
	for i, asked := range answered {
		line := answers[i]
		served, decided := rankServed(asked)
		if line.msg != admit.RankTakenLine {
			setAside++
			continue
		}
		if asked.refused {
			t.Fatalf("the line %s takes the answer of a read the proxy refused", line.shown())
		}
		decision := held.stored[line.at].Decision
		if !decided || decision == nil || !served.ReadAt.Equal(decision.ReadAt) {
			t.Fatalf("the line %s answers the exchange %d, which carries the answer %s", line.shown(), i+1, asked.answer.body)
		}
		floor := s.rankLines.started
		if i > 0 {
			floor = answered[i-1].left
		}
		s.wantTaken(line, held.asks[line.at], asked, served, *decision, floor)
		took++
	}
	takes := len(slices.DeleteFunc(slices.Clone(read.writes), func(state record.RankState) bool { return state.Unread != nil }))
	if takes != took {
		t.Fatalf("the store records %d decision(s) taken and the daemon wrote %d line(s) %q, want one for each", takes, took, admit.RankTakenLine)
	}
	for _, readAt := range s.waited {
		if !slices.ContainsFunc(answers, func(line decisionLine) bool {
			decision := held.stored[line.at].Decision
			return line.msg == admit.RankTakenLine && decision != nil && decision.ReadAt.Equal(readAt)
		}) {
			t.Fatalf("no line took the decision read at %s, which the step waited for", readAt.Format(time.RFC3339Nano))
		}
	}
	s.note("read back: %d answer(s) left the proxy, each with its line: %d decision(s) taken, which the store holds, and %d answer(s) set aside", len(answered), took, setAside)
}

// wantTaken holds line, the RankTakenLine of the answer asked carried, which Dispatch served as
// served, to that answer and to ask, the ask of the read the store records the line answers
// (rankHeld.asks): its decision is served's, with the waiting and returned issues of the ask the
// daemon sent, not the answer's order, and the requested_at the store holds (decision), which lies
// after floor, the end of the exchange before it or the step's start, and before the request
// reached the proxy. No answer of the step has hidden inputs, so it names no deadline. Its takenAt
// lies after the answer left the proxy and, where a read of the state by the step showed the
// decision current, no later than the moment that read first answered.
func (s *rankLineStep) wantTaken(line decisionLine, ask uint64, asked rankAsked, served record.RankDecision, decision record.RankDecision, floor time.Time) {
	t := s.t
	t.Helper()
	if served.HiddenInputs {
		t.Fatalf("Dispatch answered %s with hidden inputs, which this step reads none of", asked.answer.body)
	}
	if asked.askErr != nil {
		t.Fatalf("the request of the answer %s carries no ask the proof can read: %v: %s", asked.answer.body, asked.askErr, asked.body)
	}
	if !decision.RequestedAt.After(floor) || !decision.RequestedAt.Before(asked.reached) {
		t.Fatalf("the line %s names a request made at %s, want one after %s and before %s, when it reached the proxy", line.shown(),
			decision.RequestedAt.Format(time.RFC3339Nano), floor.Format(time.RFC3339Nano), asked.reached.Format(time.RFC3339Nano))
	}
	takenAt := line.instant(t, "takenAt")
	if !takenAt.After(asked.left) {
		t.Fatalf("the line %s names a moment of taking before %s, when the answer left the proxy", line.shown(), asked.left.Format(time.RFC3339Nano))
	}
	shown := "no read of the state by the step showed it current"
	if i := slices.IndexFunc(s.seen, func(seen rankSeen) bool { return seen.readAt.Equal(served.ReadAt) }); i >= 0 {
		if takenAt.After(s.seen[i].at) {
			t.Fatalf("the line %s names a moment of taking after %s, when a read of the state first showed the decision", line.shown(), s.seen[i].at.Format(time.RFC3339Nano))
		}
		shown = "a read of the state first showed it current at " + s.seen[i].at.Format(time.RFC3339Nano)
	}
	taken := served
	taken.Waiting, taken.Returned, taken.RequestedAt = asked.ask.Waiting, asked.ask.Returned, decision.RequestedAt
	s.wantKeys(fmt.Sprintf("the taken line of ask %d, for the ask %s, its request reaching the proxy at %s and its answer leaving it at %s; %s", ask, asked.body,
		asked.reached.Format(time.RFC3339Nano), asked.left.Format(time.RFC3339Nano), shown), line,
		map[string]any{"project": s.r.cfg.Project, "askId": ask, "takenAt": takenAt, "decision": rankDecisionKeys(taken)})
}
