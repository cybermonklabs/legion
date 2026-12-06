//go:build e2e

// The cases of the merge order's live proof (mergeOrderLiveCases in merge_order_live_test.go) that
// hold the window's verdicts under an explicit order: c-explicit-order's (three-pr-cycle,
// two-pr-cycle, chain, unread-predecessor, late-order, board-kept), on the rank the order lends,
// a predecessor whose completion is not read, an order added after its pull request entered the
// queue, and the board's ranks; and c-order-grouping's (shared-head-order, different-orders,
// shared-head-unread, stack-run-order, inside-run, unsatisfiable-head, queued-alias), on pull
// requests that share a head or land in one stack. Each puts on the rig the snapshot of a pure
// row of packages/envoy/internal/dispatch/mergewindow/merge_order_test.go, whose issue keys stand
// for the run's own: each issue at its priority in Dispatch, the first key of the window's
// delivery rank; each conflict a real one, two pull requests writing one path over main, which the
// conflict worker finds in the stand-in's git; a shared head two pull requests opened at one
// commit; a stack layers the stand-in opens on one another and reports as a GitHub stack. A
// predecessor whose merge a case completes is a root seeded in merging (seedMerging), which the
// daemon moves on once its pull request merges; every other predecessor is an issue Legion does
// not run, whose merge stays pending. Each case then reads back the check runs Dispatch posted to
// the stand-in and what the stand-in's queue took, and closes the pull requests it leaves open and
// parks its issues, so the next case's window holds none of them.
package daemon

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// ---- c-explicit-order ----------------------------------------------------------------------------

// threePRCycle is c-explicit-order's three-pull-request cycle (TestMergeOrderThreePRCycle): B at P1
// merges after A at P3; A and C at P2 write one path, so merging A adds a conflict to C, and C and B
// write another, so merging C adds one to B. A takes B's P1 along the order and is free; B is held
// for A, and C, held by B, cannot come before B; the queue refuses B and C. A enters and merges;
// B's check passes within two minutes and B merges. No board rank moves.
// Planted fault: lend no rank along the order (order.go, readOrder: drop the append of each lent
// rank to w.sources): A is held by C, so A, B and C all wait, and the case fails at
// three-pr-cycle.hold at a-free.
func (m *mergeOrderLive) threePRCycle() {
	const name = "three-pr-cycle"
	var a, b, c orderIssue
	var ranks map[string]string
	m.step("start", func() {
		a = m.rankedIssue(name+": A, the predecessor, at P3", 3, true)
		b = m.rankedIssue(name+": B, which merges after A, at P1", 1, false)
		c = m.rankedIssue(name+": C, at P2", 2, false)
		ranks = m.ranks(a.Key, b.Key, c.Key)
		m.writeOrder(b.Key, "merge_after", a.Key)
		x, y := orderPath(name, "x"), orderPath(name, "y")
		a.pull = m.readyPull(a.Key, name+": A's change", map[string]string{x: orderBody(a.Key)})
		m.seedMerging(a)
		b.pull = m.readyPull(b.Key, name+": B's change", map[string]string{y: orderBody(b.Key)})
		c.pull = m.readyPull(c.Key, name+": C's change", map[string]string{x: orderBody(c.Key), y: orderBody(c.Key)})
	})
	m.step("hold", func() {
		m.verdict("b-held", b.pull, "B held for A", heldForOrder(a.Key))
		m.verdict("a-free", a.pull, "A free at B's P1 along the order", all(freeRun, lentBy(b.Key)))
		m.verdict("c-held", c.pull, "C held by B", heldBy(pullName(b.pull)))
		m.refused(b.pull.number)
		m.refused(c.pull.number)
	})
	m.step("release", func() {
		landed := m.land(a.pull.number)
		m.awaitMergeWorkEnded(a.Key)
		m.releasedWithin(m.verdict("b-free", b.pull, "B free once A merged", freeRun), landed, "A's merge")
		m.land(b.pull.number)
	})
	m.step("ranks", func() { m.ranksKept(ranks) })
	m.closePulls(c.pull)
	m.park(a.Key, b.Key, c.Key)
}

// twoPRCycle is c-explicit-order's two-pull-request cycle (TestMergeOrderTwoPRLiveness): B at P1
// merges after A at P3, and the two write one path, so each adds a conflict to the other. A takes
// B's P1 and is free; B is held for A alone, and the queue refuses it. Once A merges, B's check
// no longer holds it for A within two minutes; B, which conflicts with main now, takes main in,
// passes and merges.
// Planted fault: lend no rank along the order (as threePRCycle's): A is held by B, so both wait,
// and the case fails at two-pr-cycle.hold at a-free.
func (m *mergeOrderLive) twoPRCycle() {
	const name = "two-pr-cycle"
	var a, b orderIssue
	x := orderPath(name, "x")
	m.step("start", func() {
		a = m.rankedIssue(name+": A, the predecessor, at P3", 3, true)
		b = m.rankedIssue(name+": B, which merges after A, at P1", 1, false)
		m.writeOrder(b.Key, "merge_after", a.Key)
		a.pull = m.readyPull(a.Key, name+": A's change", map[string]string{x: orderBody(a.Key)})
		m.seedMerging(a)
		b.pull = m.readyPull(b.Key, name+": B's change", map[string]string{x: orderBody(b.Key)})
	})
	m.step("hold", func() {
		m.verdict("b-held", b.pull, "B held for A alone", func(run orderCheckRun) bool {
			return heldForOrder(a.Key)(run) && run.title == "Held by "+a.Key+" (merge order) "+pullName(a.pull)
		})
		m.verdict("a-free", a.pull, "A free at B's P1 along the order", all(freeRun, lentBy(b.Key)))
		m.refused(b.pull.number)
	})
	m.step("release", func() {
		landed := m.land(a.pull.number)
		m.awaitMergeWorkEnded(a.Key)
		m.releasedWithin(m.verdict("b-released", b.pull, "B's check no longer holding it for A", successRun), landed, "A's merge")
		b.pull.head = m.github.push(b.pull.number, m.github.mainHead(), name+": B takes main in", map[string]string{x: orderBody(b.Key)})
		m.github.settle(b.pull.number)
		m.github.approve(b.pull.number)
		m.verdict("b-free", b.pull, "B free once it took main in", freeRun)
		m.land(b.pull.number)
	})
	m.park(a.Key, b.Key)
}

// chain is c-explicit-order's chain of predecessors (TestMergeOrderChainInheritance): ready D at
// P0 merges after B at P2, and B after A at P3; B's approval is of an earlier commit, so B is not
// ready; ready A and C at P1 write one path. A takes D's P0 through B, which lends what it takes,
// and is free; C is held by A; B is held for A, and D for B. A merges, and B is free while D stays
// held for it; B is approved again and merges, and D is free and merges.
// Planted fault: pass no rank along an issue's own links (order.go, receive: drop the pass of
// recv(Y) to each pending X among Y's links and its units' orders): only a ready direct dependent
// lends, A is held by C, and the case fails at chain.hold at a-free.
func (m *mergeOrderLive) chain() {
	const name = "chain"
	var a, b, c, d orderIssue
	m.step("start", func() {
		a = m.rankedIssue(name+": A, the first predecessor, at P3", 3, true)
		b = m.rankedIssue(name+": B, which merges after A, at P2", 2, true)
		c = m.rankedIssue(name+": C, at P1", 1, false)
		d = m.rankedIssue(name+": D, which merges after B, at P0", 0, false)
		m.writeOrder(b.Key, "merge_after", a.Key)
		m.writeOrder(d.Key, "merge_after", b.Key)
		x := orderPath(name, "x")
		a.pull = m.readyPull(a.Key, name+": A's change", map[string]string{x: orderBody(a.Key)})
		b.pull = m.readyPull(b.Key, name+": B's change", map[string]string{orderPath(name, "b"): orderBody(b.Key)})
		b.pull.head = m.github.push(b.pull.number, b.pull.head, name+": B's next commit", map[string]string{orderPath(name, "b"): orderBody(b.Key + " again")})
		m.github.settle(b.pull.number)
		m.note("#%d of %s moved to %s, its approval left at the earlier commit", b.pull.number, b.Key, b.pull.head[:8])
		m.seedMerging(a, b)
		c.pull = m.readyPull(c.Key, name+": C's change", map[string]string{x: orderBody(c.Key)})
		d.pull = m.readyPull(d.Key, name+": D's change", map[string]string{orderPath(name, "d"): orderBody(d.Key)})
	})
	m.step("hold", func() {
		m.verdict("d-held", d.pull, "D held for B", heldForOrder(b.Key))
		m.verdict("b-held", b.pull, "B held for A", heldForOrder(a.Key))
		m.verdict("a-free", a.pull, "A free at D's P0 through B", all(freeRun, lentBy(d.Key)))
		m.verdict("c-held", c.pull, "C held by A", heldBy(pullName(a.pull)))
		m.refused(d.pull.number)
	})
	m.step("first", func() {
		landed := m.land(a.pull.number)
		m.awaitMergeWorkEnded(a.Key)
		m.releasedWithin(m.verdict("b-free", b.pull, "B free once A merged", freeRun), landed, "A's merge")
		m.verdict("d-still-held", d.pull, "D still held for B", heldForOrder(b.Key))
	})
	m.step("last", func() {
		m.github.approve(b.pull.number)
		landed := m.land(b.pull.number)
		m.awaitMergeWorkEnded(b.Key)
		m.releasedWithin(m.verdict("d-free", d.pull, "D free once B merged", freeRun), landed, "B's merge")
		m.land(d.pull.number)
	})
	m.closePulls(c.pull)
	m.park(a.Key, b.Key, c.Key, d.Key)
}

// unreadPredecessor is c-explicit-order's unread predecessor (TestMergeOrderUnreadPredecessor): B
// at P1 merges after A at P3, and A and C at P2 write one path; B is held for A, A is free at B's
// P1, and C is held by A. Then Dispatch's read of A's merge completion fails
// (failCompletionReads). Dispatch's store holds every merge_after target as an issue (issue_links'
// foreign key), which the completion read answers whenever it answers at all, so on a live
// Dispatch the predecessor's merge goes unread when that read fails, and the window takes a failed
// read of the order as the order not read (delivery.LoadWindowSnapshot, "the order relation not
// read" of the pure row): B and C are `Not judged: merge order not read`, A's check fails too, and
// none of the three gets a success while the read fails. Once it answers again, B is held for A
// again and A is free again.
// Planted fault: take a failed read of the order as no order (delivery/window_snapshot.go: drop
// the line setting s.OrderUnread): B is free in the gap, and the case fails at
// unread-predecessor.unread at not-judged.
func (m *mergeOrderLive) unreadPredecessor() {
	const name = "unread-predecessor"
	var a, b, c orderIssue
	m.step("start", func() {
		a = m.rankedIssue(name+": A, the predecessor, at P3", 3, false)
		b = m.rankedIssue(name+": B, which merges after A, at P1", 1, false)
		c = m.rankedIssue(name+": C, at P2", 2, false)
		m.writeOrder(b.Key, "merge_after", a.Key)
		x := orderPath(name, "x")
		a.pull = m.readyPull(a.Key, name+": A's change", map[string]string{x: orderBody(a.Key)})
		b.pull = m.readyPull(b.Key, name+": B's change", map[string]string{orderPath(name, "b"): orderBody(b.Key)})
		c.pull = m.readyPull(c.Key, name+": C's change", map[string]string{x: orderBody(c.Key)})
		m.verdict("b-held", b.pull, "B held for A", heldForOrder(a.Key))
		m.verdict("a-free", a.pull, "A free at B's P1", freeRun)
		m.verdict("c-held", c.pull, "C held by A", heldBy(pullName(a.pull)))
	})
	m.step("unread", func() {
		gap := m.failCompletionReads()
		defer gap.end()
		m.wake(b.Key)
		m.verdict("not-judged", b.pull, "B Not judged while A's completion is not read", notJudged("merge order not read"))
		m.verdict("a-no-success", a.pull, "A, whose rank along the order is not read, with no success", func(run orderCheckRun) bool { return run.conclusion == "failure" })
		m.verdict("c-not-judged", c.pull, "C Not judged", notJudged("merge order not read"))
		m.letPass(30 * time.Second)
		m.noSuccessSince("no-success", gap.since, a.pull, b.pull, c.pull)
		if gap.cancelled.Load() == 0 {
			m.fails("read-failed", "no read of a merge completion failed in the gap")
		}
		m.note("%d reads of a merge completion failed in the gap; no success was posted at #%d, #%d or #%d", gap.cancelled.Load(), a.pull.number, b.pull.number, c.pull.number)
	})
	m.step("read-again", func() {
		m.wake(b.Key)
		m.verdict("held-again", b.pull, "B held for A again", heldForOrder(a.Key))
		m.verdict("a-free-again", a.pull, "A free again", freeRun)
	})
	m.closePulls(a.pull, b.pull, c.pull)
	m.park(a.Key, b.Key, c.Key)
}

// lateOrder is c-explicit-order's order added after B entered
// (TestLateMergeOrderPreservesQueuedAndGroupSuccess): B's pull request is free and enters the
// queue, whose land the stand-in holds; then B gets merge_after [A], A pending. B's second pull
// request is held for A, so the window read the order, while the first keeps its queued success
// and its merge group lands.
// Planted fault: apply the order to queued work (window.go, judgeHead: queuedHere false, and no
// w.queued(i) test in the order loop): the queued pull request's check is held for A, and the case
// fails at late-order.order at queued-kept.
func (m *mergeOrderLive) lateOrder() {
	const name = "late-order"
	var a, b orderIssue
	var second orderPull
	var queuedAt time.Time
	m.step("start", func() {
		a = m.rankedIssue(name+": A, the predecessor, at P3", 3, false)
		b = m.rankedIssue(name+": B, which enters before its order, at P1", 1, false)
		b.pull = m.readyPull(b.Key, name+": B's change", map[string]string{orderPath(name, "b"): orderBody(b.Key)})
		m.verdict("free", b.pull, "B free with no order", freeRun)
		m.github.holdLand(b.pull.number)
		if err := m.github.enqueue(b.pull.number); err != nil {
			m.fails("enqueue", "the queue refused #%d: %v", b.pull.number, err)
		}
		m.verdict("queued", b.pull, "B queued", queuedSuccess(b.pull))
		if !testwait.Holds(mergeOrderWait, mergeOrderStandInPoll, func() bool { return m.github.groupPassedOf(b.pull.number) }) {
			m.fails("group-passed", "the window passed no merge group of #%d within %s", b.pull.number, mergeOrderWait)
		}
		queuedAt = time.Now()
		m.note("#%d is queued, and the window passed its merge group %s, whose land the stand-in holds", b.pull.number, m.github.pullOf(b.pull.number).group[:8])
	})
	m.step("order", func() {
		m.writeOrder(b.Key, "merge_after", a.Key)
		second = m.readyPullOn(b.Key, "second-"+strings.ToLower(b.Key), name+": B's second part", map[string]string{orderPath(name, "b2"): orderBody(b.Key)})
		m.verdict("order-read", second, "B's second pull request held for A", heldForOrder(a.Key))
		m.letPass(20 * time.Second)
		if run, _ := m.github.latestRun(b.pull.head); !queuedSuccess(b.pull)(run) {
			m.fails("queued-kept", "#%d, queued before its order, is %s %q once the order was read", b.pull.number, run.conclusion, run.title)
		}
		m.noFailureSince("queued-kept", queuedAt, b.pull)
		group := m.github.pullOf(b.pull.number).group
		if run, _ := m.github.latestRun(group); run.conclusion != "success" {
			m.fails("group-kept", "#%d's merge group %s is %s %q once the order was read", b.pull.number, group[:8], run.conclusion, run.title)
		}
		m.note("#%d kept its queued success and its merge group its success after the order", b.pull.number)
	})
	m.step("land", func() {
		m.github.releaseLand(b.pull.number)
		m.awaitLanded(b.pull.number)
		m.note("#%d landed as %s", b.pull.number, m.github.pullOf(b.pull.number).merge[:8])
	})
	m.closePulls(second)
	m.park(a.Key, b.Key)
}

// boardKept is c-explicit-order's board kept (TestMergeOrderNoRankFalls): A at P1 is the
// predecessor of D at P3, and A and C at P2 write one path. A keeps its own P1 while D waits for
// it: its line names no lender ranked below it, it is free, and C is held by it; D is held for A.
// No board rank moves while the order lends rank. A merges, and D is free and merges.
// Planted fault: take a lent rank in place of A's own (order.go, readOrder: replace a pull
// request's ranks by its first lent rank): A is held by C, and the case fails at
// board-kept.hold at a-free.
func (m *mergeOrderLive) boardKept() {
	const name = "board-kept"
	var a, c, d orderIssue
	var ranks map[string]string
	m.step("start", func() {
		a = m.rankedIssue(name+": A, the predecessor, at P1", 1, true)
		c = m.rankedIssue(name+": C, at P2", 2, false)
		d = m.rankedIssue(name+": D, which merges after A, at P3", 3, false)
		ranks = m.ranks(a.Key, c.Key, d.Key)
		m.writeOrder(d.Key, "merge_after", a.Key)
		x := orderPath(name, "x")
		a.pull = m.readyPull(a.Key, name+": A's change", map[string]string{x: orderBody(a.Key)})
		m.seedMerging(a)
		c.pull = m.readyPull(c.Key, name+": C's change", map[string]string{x: orderBody(c.Key)})
		d.pull = m.readyPull(d.Key, name+": D's change", map[string]string{orderPath(name, "d"): orderBody(d.Key)})
	})
	m.step("hold", func() {
		m.verdict("d-held", d.pull, "D held for A", heldForOrder(a.Key))
		m.verdict("a-free", a.pull, "A free at its own P1", func(run orderCheckRun) bool {
			return saying(freeRun, fmt.Sprintf("%s (P1, %s; ", pullName(a.pull), a.Key))(run) && !namesKey(run.summary, d.Key)
		})
		m.verdict("c-held", c.pull, "C held by A", heldBy(pullName(a.pull)))
	})
	m.step("ranks", func() { m.ranksKept(ranks) })
	m.step("release", func() {
		landed := m.land(a.pull.number)
		m.awaitMergeWorkEnded(a.Key)
		m.releasedWithin(m.verdict("d-free", d.pull, "D free once A merged", freeRun), landed, "A's merge")
		m.land(d.pull.number)
	})
	m.closePulls(c.pull)
	m.park(a.Key, c.Key, d.Key)
}

// ---- c-order-grouping ----------------------------------------------------------------------------

// sharedHeadOrder is c-order-grouping's shared head with one order (TestMergeOrderSharedHead's
// one_order and lends_combined_rank): P at P1 and Q at P3 share a head, and only Q merges after X
// at P3; X and C at P2 write one path. The shared check is held for X, P's too; X takes P's P1, the
// head's combined ready rank, and is free; C is held by X. X merges, and the head is free.
// Planted fault: lend only the ready members whose own issue names a predecessor (order.go,
// receive: skip a member whose issue's merge_after list is empty), the alias rank in place of the
// combined ready rank: X is held by C, and the case fails at shared-head-order.hold at
// predecessor-free.
func (m *mergeOrderLive) sharedHeadOrder() {
	const name = "shared-head-order"
	var x, c, p, q orderIssue
	m.step("start", func() {
		x = m.rankedIssue(name+": X, the predecessor, at P3", 3, true)
		c = m.rankedIssue(name+": C, at P2", 2, false)
		p = m.rankedIssue(name+": P, at P1, which names no predecessor", 1, false)
		q = m.rankedIssue(name+": Q, at P3, at P's head, which merges after X", 3, false)
		m.writeOrder(q.Key, "merge_after", x.Key)
		path := orderPath(name, "x")
		x.pull = m.readyPull(x.Key, name+": X's change", map[string]string{path: orderBody(x.Key)})
		m.seedMerging(x)
		c.pull = m.readyPull(c.Key, name+": C's change", map[string]string{path: orderBody(c.Key)})
		p.pull = m.readyPull(p.Key, name+": the shared change", map[string]string{orderPath(name, "pq"): orderBody(p.Key)})
		q.pull = m.readyPullAt(q.Key, name+": the shared change, of Q", p.pull)
	})
	m.step("hold", func() {
		m.verdict("head-held", p.pull, "the shared head held for X", heldForOrder(x.Key))
		m.verdict("predecessor-free", x.pull, "X free at P's P1", all(freeRun, lentBy(p.Key)))
		m.verdict("c-held", c.pull, "C held by X", heldBy(pullName(x.pull)))
		m.refused(p.pull.number)
		m.refused(q.pull.number)
	})
	m.step("release", func() {
		landed := m.land(x.pull.number)
		m.awaitMergeWorkEnded(x.Key)
		m.releasedWithin(m.verdict("head-free", p.pull, "the shared head free once X merged", freeRun), landed, "X's merge")
	})
	m.closePulls(c.pull, p.pull, q.pull)
	m.park(x.Key, c.Key, p.Key, q.Key)
}

// differentOrders is c-order-grouping's different orders at one head (TestMergeOrderSharedHead's
// different_orders): P at P1 merges after X, Q at P3 after Y, and P and Q share a head. The shared
// check is held for X and for Y; once X merges it is held for Y alone; once Y merges it is free.
// Planted fault: take a unit's orders from its first member alone (order.go, unit: range over
// u.members[:1]): the head is held for X alone, and the case fails at different-orders.hold at
// both-held.
func (m *mergeOrderLive) differentOrders() {
	const name = "different-orders"
	var x, y, p, q orderIssue
	m.step("start", func() {
		x = m.rankedIssue(name+": X, P's predecessor, at P2", 2, true)
		y = m.rankedIssue(name+": Y, Q's predecessor, at P2", 2, true)
		p = m.rankedIssue(name+": P, at P1, which merges after X", 1, false)
		q = m.rankedIssue(name+": Q, at P3, at P's head, which merges after Y", 3, false)
		m.writeOrder(p.Key, "merge_after", x.Key)
		m.writeOrder(q.Key, "merge_after", y.Key)
		x.pull = m.readyPull(x.Key, name+": X's change", map[string]string{orderPath(name, "x"): orderBody(x.Key)})
		y.pull = m.readyPull(y.Key, name+": Y's change", map[string]string{orderPath(name, "y"): orderBody(y.Key)})
		m.seedMerging(x, y)
		p.pull = m.readyPull(p.Key, name+": the shared change", map[string]string{orderPath(name, "pq"): orderBody(p.Key)})
		q.pull = m.readyPullAt(q.Key, name+": the shared change, of Q", p.pull)
	})
	m.step("hold", func() {
		m.verdict("both-held", p.pull, "the shared head held for X and for Y", heldBy(x.Key+" (merge order)", y.Key+" (merge order)"))
		m.refused(p.pull.number)
	})
	m.step("first", func() {
		m.land(x.pull.number)
		m.awaitMergeWorkEnded(x.Key)
		m.verdict("held-for-y", p.pull, "the shared head held for Y alone once X merged", func(run orderCheckRun) bool {
			return heldForOrder(y.Key)(run) && !namesKey(run.title, x.Key)
		})
	})
	m.step("last", func() {
		landed := m.land(y.pull.number)
		m.awaitMergeWorkEnded(y.Key)
		m.releasedWithin(m.verdict("head-free", p.pull, "the shared head free once X and Y merged", freeRun), landed, "Y's merge")
	})
	m.closePulls(p.pull, q.pull)
	m.park(x.Key, y.Key, p.Key, q.Key)
}

// sharedHeadUnread is c-order-grouping's shared head with an unread predecessor
// (TestMergeOrderSharedHead's unread): P at P1 merges after A, and Q at P3 shares P's head. The
// shared check is held for A; while Dispatch's read of A's merge completion fails
// (failCompletionReads, as unreadPredecessor), it is `Not judged: merge order not read` and gets
// no success; once the read answers again, it is held for A again.
// Planted fault: take a failed read of the order as no order (as unreadPredecessor's): the head is
// free in the gap, and the case fails at shared-head-unread.unread at not-judged.
func (m *mergeOrderLive) sharedHeadUnread() {
	const name = "shared-head-unread"
	var a, p, q orderIssue
	m.step("start", func() {
		a = m.rankedIssue(name+": A, the predecessor, at P3", 3, false)
		p = m.rankedIssue(name+": P, at P1, which merges after A", 1, false)
		q = m.rankedIssue(name+": Q, at P3, at P's head", 3, false)
		m.writeOrder(p.Key, "merge_after", a.Key)
		p.pull = m.readyPull(p.Key, name+": the shared change", map[string]string{orderPath(name, "pq"): orderBody(p.Key)})
		q.pull = m.readyPullAt(q.Key, name+": the shared change, of Q", p.pull)
		m.verdict("held", p.pull, "the shared head held for A", heldForOrder(a.Key))
	})
	m.step("unread", func() {
		gap := m.failCompletionReads()
		defer gap.end()
		m.wake(a.Key)
		m.verdict("not-judged", p.pull, "the shared head Not judged while A's completion is not read", notJudged("merge order not read"))
		m.letPass(30 * time.Second)
		m.noSuccessSince("no-success", gap.since, p.pull)
		if gap.cancelled.Load() == 0 {
			m.fails("read-failed", "no read of a merge completion failed in the gap")
		}
		m.note("%d reads of a merge completion failed in the gap; no success was posted at the shared head", gap.cancelled.Load())
	})
	m.step("read-again", func() {
		m.wake(a.Key)
		m.verdict("held-again", p.pull, "the shared head held for A again", heldForOrder(a.Key))
	})
	m.closePulls(p.pull, q.pull)
	m.park(a.Key, p.Key, q.Key)
}

// stackRunOrder is c-order-grouping's stack run (TestMergeOrderStackRun's lower_layer_order): L1,
// L2 and T are a GitHub stack, bottom first, each of its own issue at P2, and L2 merges after X at
// P2. T's run and L2's run, which land L2, are held for X; L1's run, without L2, keeps its own
// verdict and is free. X merges, and T and L2 are free.
// Planted fault: take a unit's orders from the requests at its head alone (order.go, unit: a
// request's run is the request alone): T is free, and the case fails at stack-run-order.hold at
// top-held.
func (m *mergeOrderLive) stackRunOrder() {
	const name = "stack-run-order"
	var x, s1, s2, s3 orderIssue
	m.step("start", func() {
		x = m.rankedIssue(name+": X, the predecessor, at P2", 2, true)
		s1 = m.rankedIssue(name+": L1, the stack's bottom layer, at P2", 2, false)
		s2 = m.rankedIssue(name+": L2, the middle layer, which merges after X, at P2", 2, false)
		s3 = m.rankedIssue(name+": T, the top layer, at P2", 2, false)
		m.writeOrder(s2.Key, "merge_after", x.Key)
		x.pull = m.readyPull(x.Key, name+": X's change", map[string]string{orderPath(name, "x"): orderBody(x.Key)})
		m.seedMerging(x)
		s1.pull = m.readyPull(s1.Key, name+": L1", map[string]string{orderPath(name, "l1"): orderBody(s1.Key)})
		s2.pull = m.readyLayer(s2.Key, name+": L2", s1.pull, map[string]string{orderPath(name, "l2"): orderBody(s2.Key)})
		s3.pull = m.readyLayer(s3.Key, name+": T", s2.pull, map[string]string{orderPath(name, "t"): orderBody(s3.Key)})
		m.github.stack(7, s1.pull.number, s2.pull.number, s3.pull.number)
		m.note("#%d, #%d and #%d are GitHub stack 7 on main, bottom first", s1.pull.number, s2.pull.number, s3.pull.number)
	})
	m.step("hold", func() {
		m.verdict("top-held", s3.pull, "T's run held for X", heldForOrder(x.Key))
		m.verdict("layer-held", s2.pull, "L2's run held for X", heldForOrder(x.Key))
		m.verdict("shorter-free", s1.pull, "L1's run, without L2, free", freeRun)
	})
	m.step("release", func() {
		landed := m.land(x.pull.number)
		m.awaitMergeWorkEnded(x.Key)
		m.releasedWithin(m.verdict("top-free", s3.pull, "T's run free once X merged", freeRun), landed, "X's merge")
		m.verdict("layer-free", s2.pull, "L2's run free once X merged", freeRun)
	})
	m.closePulls(s3.pull, s2.pull, s1.pull)
	m.park(x.Key, s1.Key, s2.Key, s3.Key)
}

// insideRun is c-order-grouping's predecessor inside a longer run (TestMergeOrderStackRun's
// inside_run): T, a stack's top layer, merges after L, the layer below it, both at P2. T is held
// for L, which must enter the queue and merge on its own first (separate_entry), and the queue
// refuses T; L's own run is free. L enters alone and merges, GitHub bases T on main, and T is free
// and merges.
// Planted fault: drop the lower-layer test (order.go, holdReason): the reason is order_pending,
// and the case fails at inside-run.hold at separate-entry.
func (m *mergeOrderLive) insideRun() {
	const name = "inside-run"
	var l, t orderIssue
	m.step("start", func() {
		l = m.rankedIssue(name+": L, the lower layer, at P2", 2, true)
		t = m.rankedIssue(name+": T, the top layer, which merges after L, at P2", 2, false)
		m.writeOrder(t.Key, "merge_after", l.Key)
		l.pull = m.readyPull(l.Key, name+": L", map[string]string{orderPath(name, "l"): orderBody(l.Key)})
		m.seedMerging(l)
		t.pull = m.readyLayer(t.Key, name+": T", l.pull, map[string]string{orderPath(name, "t"): orderBody(t.Key)})
		m.github.stack(8, l.pull.number, t.pull.number)
		m.note("#%d and #%d are GitHub stack 8 on main, bottom first", l.pull.number, t.pull.number)
	})
	m.step("hold", func() {
		m.verdict("held", t.pull, "T held for L", heldForOrder(l.Key))
		m.verdict("separate-entry", t.pull, "T held for L, a lower layer of its run, to merge on its own first",
			saying(heldForOrder(l.Key), "it is a lower layer of the stack this head lands: it enters the merge queue and merges on its own first"))
		m.verdict("bottom-free", l.pull, "L's own run free", freeRun)
		m.refused(t.pull.number)
	})
	m.step("separately", func() {
		m.land(l.pull.number)
		m.awaitMergeWorkEnded(l.Key)
		m.github.retarget(t.pull.number, "main")
		m.verdict("top-free", t.pull, "T free once L merged on its own", freeRun)
		m.land(t.pull.number)
	})
	m.park(l.Key, t.Key)
}

// unsatisfiableHead is c-order-grouping's shared head that cannot satisfy its order
// (TestMergeOrderSharedHead's unsatisfiable): P at P1 merges after A at P3, and A's pull request
// is at P's head, so one entry lands both. The shared check is held for A, its summary says the
// two cannot enter the merge queue apart, so the order cannot be met at the head, and no success is
// posted there; the queue refuses both.
// Planted fault: drop the same-head test (order.go, holdReason): the reason is separate_entry, and
// the case fails at unsatisfiable-head.hold at unenforceable.
func (m *mergeOrderLive) unsatisfiableHead() {
	const name = "unsatisfiable-head"
	var a, p orderIssue
	m.step("start", func() {
		a = m.rankedIssue(name+": A, the predecessor, at P3", 3, false)
		p = m.rankedIssue(name+": P, at P1, which merges after A, at A's head", 1, false)
		m.writeOrder(p.Key, "merge_after", a.Key)
		a.pull = m.readyPull(a.Key, name+": the shared change", map[string]string{orderPath(name, "ap"): orderBody(a.Key)})
		p.pull = m.readyPullAt(p.Key, name+": the shared change, of P", a.pull)
	})
	m.step("hold", func() {
		held := m.verdict("held", p.pull, "the shared head held for A", heldForOrder(a.Key))
		m.verdict("unenforceable", p.pull, "the shared head held for A, at the head, as an order it cannot meet",
			saying(heldForOrder(a.Key), "it shares this head, so the two cannot enter the merge queue apart: the order cannot be met at this head"))
		m.refused(a.pull.number)
		m.refused(p.pull.number)
		m.letPass(20 * time.Second)
		m.noSuccessSince("no-success", held.postedAt, p.pull)
	})
	m.closePulls(a.pull, p.pull)
	m.park(a.Key, p.Key)
}

// queuedAlias is c-order-grouping's alias already queued (TestMergeOrderQueuedAlias): Q, whose
// issue names no predecessor, is free and enters the queue, whose land the stand-in holds; then P,
// whose issue merges after X, pending, opens at Q's head. The shared check stays the queued
// success, and P's line names X and says the check cannot enforce the order while Q is queued. Q
// then lands.
// Planted fault: apply the order hold at a head a queued request stays at (order.go,
// orderHold.apply: drop the queuedHere branch): P is held for X with nothing unenforced, and the
// case fails at queued-alias.alias at unenforced.
func (m *mergeOrderLive) queuedAlias() {
	const name = "queued-alias"
	var x, y, z orderIssue
	var queuedAt time.Time
	m.step("start", func() {
		x = m.rankedIssue(name+": X, the predecessor, at P3", 3, false)
		y = m.rankedIssue(name+": Y, Q's issue, at P2", 2, false)
		z = m.rankedIssue(name+": Z, P's issue, which merges after X, at P1", 1, false)
		m.writeOrder(z.Key, "merge_after", x.Key)
		y.pull = m.readyPull(y.Key, name+": the shared change", map[string]string{orderPath(name, "qp"): orderBody(y.Key)})
		m.verdict("alias-free", y.pull, "Q free", freeRun)
		m.github.holdLand(y.pull.number)
		if err := m.github.enqueue(y.pull.number); err != nil {
			m.fails("enqueue", "the queue refused #%d: %v", y.pull.number, err)
		}
		m.verdict("queued", y.pull, "Q queued", queuedSuccess(y.pull))
		queuedAt = time.Now()
	})
	m.step("alias", func() {
		z.pull = m.readyPullAt(z.Key, name+": the shared change, of P", y.pull)
		m.verdict("unenforced", z.pull, "the shared check kept the queued success, P's line naming X as not enforced",
			saying(queuedSuccess(y.pull), fmt.Sprintf("The merge order puts %s first, and this check cannot enforce it while %s is queued at this head.", x.Key, pullName(y.pull))))
		m.noFailureSince("success-kept", queuedAt, y.pull)
	})
	m.step("land", func() {
		m.github.releaseLand(y.pull.number)
		m.awaitLanded(y.pull.number)
	})
	m.closePulls(z.pull)
	m.park(x.Key, y.Key, z.Key)
}

// ---- what the root's cases share -----------------------------------------------------------------

// orderPath is a path of case name's own, so its pull requests that write one conflict with one
// another and with no other case's.
func orderPath(name, part string) string { return "src/" + name + "/" + part + ".go" }

// orderBody is a file written by who: two pull requests that write one path over main with their
// own issues' bodies conflict there.
func orderBody(who string) string {
	return "package widgets\n\n// Who wrote this file.\nconst Who = \"" + who + "\"\n"
}

// pullName is pull as a check run's text names it.
func pullName(pull orderPull) string { return fmt.Sprintf("#%d", pull.number) }

// readyPullAt is the run's next pull request of issue at at's head, from the daemon's branch of the
// issue (claim.IssueBranch), readied there: two pull requests at one head, which share one check.
func (m *mergeOrderLive) readyPullAt(issue, title string, at orderPull) orderPull {
	m.t.Helper()
	pull := m.readied(orderOpening{branch: claim.IssueBranch(issue), title: title, head: at.head})
	m.note("#%d of %s at #%d's head %s: CI passed, approved there", pull.number, issue, at.number, pull.head[:8])
	return pull
}

// readyLayer is the run's next pull request of issue as a stack's layer over below, readied: its
// head a commit of files over below's head, from the daemon's branch of the issue, based on below's
// branch.
func (m *mergeOrderLive) readyLayer(issue, title string, below orderPull, files map[string]string) orderPull {
	m.t.Helper()
	pull := m.readied(orderOpening{branch: claim.IssueBranch(issue), title: title, base: below.branch, parent: below.head, files: files})
	m.note("#%d of %s on #%d (%s) at %s: CI passed, approved at its head", pull.number, issue, below.number, below.branch, pull.head[:8])
	return pull
}

// verdict waits for the newest merge-window run at pull's head to be one hold holds for, and
// answers it; the wait fails at assertion, naming what it waited for and the run it last read.
func (m *mergeOrderLive) verdict(assertion string, pull orderPull, what string, hold func(orderCheckRun) bool) orderCheckRun {
	m.t.Helper()
	var last orderCheckRun
	var found bool
	if !testwait.Holds(mergeOrderWait, mergeOrderStandInPoll, func() bool {
		last, found = m.github.latestRun(pull.head)
		return found && hold(last)
	}) {
		m.fails(assertion, "no %s within %s: #%d's newest merge-window run is %s %q (found %v), its summary:\n%s",
			what, mergeOrderWait, pull.number, last.conclusion, last.title, found, last.summary)
	}
	m.note("%s: #%d's run %d, %s %q", what, pull.number, last.id, last.conclusion, last.title)
	return last
}

// releasedWithin holds that run, a release, was posted within mergeOrderRelease of landed, the
// merge of what released it.
func (m *mergeOrderLive) releasedWithin(run orderCheckRun, landed time.Time, what string) {
	m.t.Helper()
	after := run.postedAt.Sub(landed)
	if after > mergeOrderRelease {
		m.fails("release-time", "run %d %q was posted %s after %s, over the %s bound", run.id, run.title, after.Round(time.Second), what, mergeOrderRelease)
	}
	m.note("run %d was posted %s after %s", run.id, after.Round(time.Second), what)
}

// noSuccessSince holds that no merge-window run posted at the head of any of pulls since since is a
// success.
func (m *mergeOrderLive) noSuccessSince(assertion string, since time.Time, pulls ...orderPull) {
	m.t.Helper()
	m.noneSince(assertion, since, "success", pulls...)
}

// noFailureSince holds that no merge-window run posted at the head of any of pulls since since is a
// failure.
func (m *mergeOrderLive) noFailureSince(assertion string, since time.Time, pulls ...orderPull) {
	m.t.Helper()
	m.noneSince(assertion, since, "failure", pulls...)
}

// noneSince holds that no merge-window run posted at the head of any of pulls since since concludes
// conclusion.
func (m *mergeOrderLive) noneSince(assertion string, since time.Time, conclusion string, pulls ...orderPull) {
	m.t.Helper()
	for _, pull := range pulls {
		for _, run := range m.github.runsAt(pull.head) {
			if !run.postedAt.Before(since) && run.conclusion == conclusion {
				m.fails(assertion, "run %d at #%d's head, posted %s, is a %s: %q", run.id, pull.number, clockAt(run.postedAt), conclusion, run.title)
			}
		}
	}
}

// wake comments on issue, one Legion does not run, in Dispatch: an event commit, which wakes the
// merge window's evaluator for a pass (api.EventsChannel) and changes nothing the window reads. A
// second approval at a head would wake it too, but GitHub's review event counts for nothing until
// the writers-only read that it asks for returns it, and meanwhile the pull request is no subject
// of the window.
func (m *mergeOrderLive) wake(issue string) {
	m.t.Helper()
	m.person(http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "The merge window judges this issue's pull requests again."}, http.StatusCreated, nil)
}

// closePulls closes each of pulls a case leaves open, so the next case's window holds none of them.
func (m *mergeOrderLive) closePulls(pulls ...orderPull) {
	m.t.Helper()
	for _, pull := range pulls {
		if pull.number > 0 {
			m.github.close(pull.number)
		}
	}
}

// freeRun is a run that passes its head, no ready pull request of a higher delivery rank
// conflicting with it.
func freeRun(run orderCheckRun) bool {
	return run.conclusion == "success" && strings.HasPrefix(run.title, "No ready pull request of higher delivery rank conflicts with #")
}

// successRun is a run that passes its head, whatever its title says.
func successRun(run orderCheckRun) bool { return run.conclusion == "success" }

// queuedSuccess is a run that keeps the queued success of pull, which stays in the queue.
func queuedSuccess(pull orderPull) func(orderCheckRun) bool {
	return func(run orderCheckRun) bool {
		return run.conclusion == "success" && run.title == fmt.Sprintf("In the merge queue: #%d lands", pull.number)
	}
}

// heldForOrder is a run that holds its head for predecessor's merge, the predecessor first in its
// title.
func heldForOrder(predecessor string) func(orderCheckRun) bool {
	return func(run orderCheckRun) bool {
		return run.conclusion == "failure" && strings.HasPrefix(run.title, "Held by "+predecessor+" (merge order)")
	}
}

// heldBy is a run that holds its head for each of holders, as its title names them: `#<n>` for a
// pull request, `<KEY> (merge order)` for a predecessor.
func heldBy(holders ...string) func(orderCheckRun) bool {
	return func(run orderCheckRun) bool {
		named, ok := strings.CutPrefix(run.title, "Held by ")
		if run.conclusion != "failure" || !ok {
			return false
		}
		names := strings.Split(named, ", ")
		for _, holder := range holders {
			if !slices.ContainsFunc(names, func(name string) bool { return name == holder || strings.HasPrefix(name, holder+" ") }) {
				return false
			}
		}
		return true
	}
}

// notJudged is a run that fails its head for fact, which the window could not read.
func notJudged(fact string) func(orderCheckRun) bool {
	return func(run orderCheckRun) bool { return run.conclusion == "failure" && run.title == "Not judged: "+fact }
}

// saying is hold, with the run's summary saying each of says.
func saying(hold func(orderCheckRun) bool, says ...string) func(orderCheckRun) bool {
	return func(run orderCheckRun) bool {
		if !hold(run) {
			return false
		}
		for _, text := range says {
			if !strings.Contains(run.summary, text) {
				return false
			}
		}
		return true
	}
}

// all is a run each of holds holds for.
func all(holds ...func(orderCheckRun) bool) func(orderCheckRun) bool {
	return func(run orderCheckRun) bool {
		for _, hold := range holds {
			if !hold(run) {
				return false
			}
		}
		return true
	}
}

// lentBy is a run whose summary says a pull request at its head counts at the rank of lender along
// the merge order (`at the rank of <KEY>[ and <KEY>...], which wait[s] for it`).
func lentBy(lender string) func(orderCheckRun) bool {
	lent := regexp.MustCompile(`at the rank of [^;]*\b` + regexp.QuoteMeta(lender) + `\b[^;]*, which waits? for it`)
	return func(run orderCheckRun) bool { return lent.MatchString(run.summary) }
}

// namesKey is whether text names key whole, not as the start of a longer key.
func namesKey(text, key string) bool {
	return regexp.MustCompile(`\b` + regexp.QuoteMeta(key) + `\b`).MatchString(text)
}

// orderReadGap is a failure of Dispatch's read of each predecessor's merge completion, the second
// statement of delivery.LoadMergeOrderInputs (mergeCompletionQuery), for as long as it lasts: the
// driver holds an ACCESS EXCLUSIVE lock on the scratch Dispatch database's legion_settings, which
// that read names and no other read of the window does, and cancels each such read waiting on the
// lock, so the database refuses it (57014), as it refuses a read it cannot serve. since is when the
// gap began, cancelled how many reads it refused.
type orderReadGap struct {
	since     time.Time
	cancelled atomic.Int64
	locker    *pgx.Conn
	lock      pgx.Tx
	stop      chan struct{}
	done      chan struct{}
	once      sync.Once
}

// orderCompletionCancel cancels each read of a merge completion that waits on legion_settings and
// answers how many: the read is the one statement with an ungranted pg_locks request on
// legion_settings that opens with mergeCompletionQuery's words (its subjects, then
// refs.IssueRepoTerms' repo_chain), which pg_stat_activity keeps the first kilobyte of;
// legionfacts' read of repositories opens with the same words, and names no legion_settings. The
// wait is read from pg_locks, never from wait_event_type (docs/testing.md, "A test reads a lock
// wait from pg_locks").
const orderCompletionCancel = `
	select count(*) filter (where pg_cancel_backend(a.pid))
	from pg_stat_activity a
	where a.datname = current_database() and a.pid <> pg_backend_pid()
		and a.query like '%select unnest($1::text[]) as key), repo_chain as (%'
		and exists (select 1 from pg_locks l where l.pid = a.pid and not l.granted and l.relation = 'legion_settings'::regclass)`

// failCompletionReads begins an orderReadGap, which end ends. The lock holds every other reader of
// legion_settings back as well (Dispatch's reads of a daemon's state and of an issue's Legion
// state), so the case reads only the stand-in while the gap lasts.
func (m *mergeOrderLive) failCompletionReads() *orderReadGap {
	m.t.Helper()
	ctx := context.Background()
	locker, err := pgx.Connect(ctx, m.scratch.database)
	if err != nil {
		m.fails("read-gap", "connect to the scratch Dispatch's database: %v", err)
	}
	lock, err := locker.Begin(ctx)
	if err == nil {
		_, err = lock.Exec(ctx, "set local lock_timeout = '30s'")
	}
	if err == nil {
		_, err = lock.Exec(ctx, "lock table legion_settings in access exclusive mode")
	}
	if err != nil {
		_ = locker.Close(ctx)
		m.fails("read-gap", "lock legion_settings in the scratch Dispatch's database: %v", err)
	}
	canceller, err := pgx.Connect(ctx, m.scratch.database)
	if err != nil {
		_ = lock.Rollback(ctx)
		_ = locker.Close(ctx)
		m.fails("read-gap", "connect to the scratch Dispatch's database: %v", err)
	}
	g := &orderReadGap{since: time.Now(), locker: locker, lock: lock, stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(g.done)
		defer func() { _ = canceller.Close(context.Background()) }()
		tick := time.NewTicker(200 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-g.stop:
				return
			case <-tick.C:
			}
			var cancelled int64
			if err := canceller.QueryRow(ctx, orderCompletionCancel).Scan(&cancelled); err == nil {
				g.cancelled.Add(cancelled)
			}
		}
	}()
	m.note("Dispatch's reads of a merge completion fail from %s: legion_settings is locked, and each read waiting on it is cancelled", clockAt(g.since))
	return g
}

// end ends the gap: no read is cancelled more, and the lock goes, so the reads answer again.
func (g *orderReadGap) end() {
	g.once.Do(func() {
		close(g.stop)
		<-g.done
		ctx := context.Background()
		_ = g.lock.Rollback(ctx)
		_ = g.locker.Close(ctx)
	})
}
