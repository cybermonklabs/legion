//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"time"

	"github.com/sjawhar/envoy/dispatchwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (f *taskFront) listing(w http.ResponseWriter, req *http.Request) bool {
	f.mu.Lock()
	stale := maps.Clone(f.staleRows)
	f.mu.Unlock()
	if len(stale) == 0 {
		return false
	}
	recorder := httptest.NewRecorder()
	f.r.board.ServeHTTP(recorder, req)
	var page dispatchwire.Page[map[string]any]
	if err := json.Unmarshal(recorder.Body.Bytes(), &page); err != nil || recorder.Code != http.StatusOK {
		f.r.t.Errorf("read the board's listing = %d %s (%v)", recorder.Code, recorder.Body.Bytes(), err)
		answerRefusal(w, http.StatusServiceUnavailable, "LISTING_UNAVAILABLE", "the stand-in could not read its board's listing")
		return true
	}
	for i, row := range page.Items {
		if key, _ := row["key"].(string); stale[key] != nil {
			page.Items[i] = stale[key]
		}
	}
	f.answer(w, req, page)
	return true
}

func (f *taskFront) hold(keys ...string) {
	f.pubMu.Lock()
	defer f.pubMu.Unlock()
	for _, key := range keys {
		f.holding[key] = true
	}
}

func (f *taskFront) unhold(keys ...string) {
	f.pubMu.Lock()
	defer f.pubMu.Unlock()
	for _, key := range keys {
		delete(f.holding, key)
	}
}

func (f *taskFront) takeHeld(match func(heldPublish) bool, fate string) []heldPublish {
	f.pubMu.Lock()
	defer f.pubMu.Unlock()
	var taken, kept []heldPublish
	for _, held := range f.queued {
		if match(held) {
			taken = append(taken, held)
			f.fates = append(f.fates, heldFate{key: held.key, fate: fate, id: held.id})
		} else {
			kept = append(kept, held)
		}
	}
	f.queued = kept
	return taken
}

func (f *taskFront) sendHeld(match func(heldPublish) bool) {
	for _, held := range f.takeHeld(match, "sent") {
		f.send(held.key, held.kind, held.id, held.raw)
	}
}

func (f *taskFront) dropHeld(match func(heldPublish) bool) {
	f.takeHeld(match, "discarded")
}

func heldOf(key string, kinds ...string) func(heldPublish) bool {
	return func(held heldPublish) bool {
		return held.key == key && (len(kinds) == 0 || slices.Contains(kinds, held.kind))
	}
}

func (f *taskFront) fatesOf(key string) map[string][]int64 {
	f.pubMu.Lock()
	defer f.pubMu.Unlock()
	fates := map[string][]int64{}
	for _, held := range f.fates {
		if held.key == key {
			fates[held.fate] = append(fates[held.fate], held.id)
		}
	}
	for _, held := range f.queued {
		if held.key == key {
			fates["still held"] = append(fates["still held"], held.id)
		}
	}
	return fates
}

func (f *taskFront) relayed(events []int64) []int64 {
	f.pubMu.Lock()
	defer f.pubMu.Unlock()
	parents := make([]int64, 0, len(events))
	for _, event := range events {
		parents = append(parents, f.relays[event])
	}
	return parents
}

func (f *taskFront) staleRow(key string) {
	b := f.r.board
	b.mu.Lock()
	row := b.issueBody(key)
	b.mu.Unlock()
	f.mu.Lock()
	f.staleRows[key] = row
	f.mu.Unlock()
	f.r.note("prepared the listing row of %s before its close: %s at %v", key, row["status"], row["last_seq"])
}

type closeRoute int

const (
	echoThenClose closeRoute = iota
	closeThenEcho
	streamWhileDown
	historyOnly
	afterTheBoot
)

type closeOrder struct {
	row   int
	route closeRoute
	moves []string
	shown string
	stale bool
}

func (o closeOrder) reopens() bool { return len(o.moves) > 0 }

type orderTree struct {
	order       closeOrder
	root, child string
	architect   busArchitect
	childOwn    busArchitect
	preceding   string
	refused     treeClose
	echo        int64
	moved       int64
	heldParent  bool
	echoEvent   int64
	closeEvent  int64
	moveEvents  []int64
}

func (o *orderTree) heldEvents() []int64 {
	return append([]int64{o.echoEvent, o.closeEvent}, o.moveEvents...)
}

type controlTree struct {
	root, child string
}

func (p *parentWaitsTree) treesFor(orders []closeOrder) (controlTree, []*orderTree) {
	p.t.Helper()
	p.cfg.AdmissionCap = 2*len(orders) + 4
	control := controlTree{root: p.key(1), child: p.key(2)}
	p.seedTaskRoot(control.root, treePlan(control.root, "default", 1, treeWork("independent", "implementer")))
	p.seedChild(control.child, control.root, false, dispatch.WorkflowPlan{})
	p.board.place(control.child, "in_progress", control.root, false)
	trees := make([]*orderTree, 0, len(orders))
	for i, order := range orders {
		tree := &orderTree{order: order, root: p.key(10 + 2*i), child: p.key(11 + 2*i)}
		p.seedTaskRoot(tree.root, treePlan(tree.root, "default", 1,
			treeWork("preceding", "implementer"), treeDelegated("delegated", tree.child), treeWork("waiting", "tester", "delegated")))
		p.seedChild(tree.child, tree.root, true, treePlan(tree.child, "owner", 1, treeWork("original", "implementer")))
		p.architectClaim(tree.root)
		trees = append(trees, tree)
	}
	return control, trees
}

func (p *parentWaitsTree) childRunning(trees []*orderTree, control controlTree) {
	p.t.Helper()
	p.waitSpawn(control.root, claim.RoleImplementer)
	for _, tree := range trees {
		p.waitSpawn(tree.root, claim.RoleImplementer)
		tree.architect = p.registerArchitect(tree.root)
		tree.preceding = p.front.attempt(tree.root, "preceding")
		p.front.move(tree.child, "todo", map[string]any{"kind": "session", "id": tree.architect.session}, true)
	}
	for _, tree := range trees {
		testwait.Eventually(p.t, tree.child+" admitted into a slot", func() bool { return p.slotted(tree.child) })
		p.waitSpawn(tree.child, claim.RoleImplementer)
		if tree.order.shown != "" {
			tree.childOwn = p.registerArchitect(tree.child)
		}
		p.takenOnlyWhenReady(tree.root, "waiting")
		if tree.preceding == "" || len(p.front.takesOf(tree.root, "waiting")) != 0 {
			p.t.Fatalf("row %d: preceding attempt %q, takes of waiting %+v; want the preceding task taken and the declared consumer of %s not",
				tree.order.row, tree.preceding, p.front.takesOf(tree.root, "waiting"), tree.child)
		}
		p.closeRoot(tree.architect, "the remaining work is moot")
		tree.refused = p.waitClose(tree.root, "CLOSE_CHILD_OPEN")
		if !slices.Equal(tree.refused.Children, []string{tree.child}) || p.board.statusOf(tree.root) == record.DoneStatus {
			p.t.Fatalf("row %d: Dispatch's answer %+v and %s stands %s, want the premature close refused naming %s",
				tree.order.row, tree.refused, tree.root, p.board.statusOf(tree.root), tree.child)
		}
		p.noBlanketWait(tree.root)
	}
	p.note("read back: each child started its original task, each parent kept its slot and preceding attempt, its declared consumer was not taken, and Dispatch refused each premature close")
}

func (p *parentWaitsTree) closeChild(tree *orderTree, holdParent bool) {
	p.t.Helper()
	keys := []string{tree.child}
	if holdParent {
		keys = append(keys, tree.root)
	}
	tree.heldParent = holdParent
	p.front.hold(keys...)
	earlier := map[string]any{"kind": "session", "id": dispatch.DaemonSession(tree.child)}
	echo := p.front.move(tree.child, "testing", earlier, true)
	tree.echo, tree.echoEvent = echo.Seq, echo.ID
	p.note("row %d: an earlier release's own testing write of %s sits in its log at %d, event %d", tree.order.row, tree.child, tree.echo, tree.echoEvent)
	if tree.order.stale {
		p.front.staleRow(tree.child)
	}
	if tree.order.reopens() {
		p.front.mu.Lock()
		p.front.afterClose[tree.child] = func() {
			if err := p.st.Pool().QueryRow(context.Background(), "select coalesce(max(id), 0) from outbox_written").Scan(&tree.moved); err != nil {
				p.t.Errorf("row %d: mark the outbox before the person's move of %s: %v", tree.order.row, tree.child, err)
			}
			for _, status := range tree.order.moves {
				tree.moveEvents = append(tree.moveEvents, p.front.move(tree.child, status, busPerson, true).ID)
			}
			if tree.order.shown != "" {
				architect := map[string]any{"kind": "session", "id": tree.childOwn.session}
				tree.moveEvents = append(tree.moveEvents, p.front.move(tree.child, tree.order.shown, architect, true).ID)
			}
		}
		p.front.mu.Unlock()
	}
	p.front.pass(tree.child, "original")
	closed := p.waitClose(tree.child, "")
	if !settledClose(closed) || closed.Expected <= tree.echo {
		p.t.Fatalf("row %d: the close of %s = %+v, want the daemon's own close after the earlier echo at %d", tree.order.row, tree.child, closed, tree.echo)
	}
	tree.closeEvent = closed.Event
	events, parents := tree.heldEvents(), p.front.relayed(tree.heldEvents())
	p.heldAs(tree, "when Dispatch recorded the close", map[string][]int64{"queued": events, "still held": events},
		map[string][]int64{"queued": parents, "still held": parents})
}

func (p *parentWaitsTree) heldAs(tree *orderTree, when string, child, parent map[string][]int64) {
	p.t.Helper()
	want := map[string]map[string][]int64{tree.child: child, tree.root: {}}
	if tree.heldParent {
		want[tree.root] = parent
	}
	for _, key := range []string{tree.child, tree.root} {
		if got := p.front.fatesOf(key); !maps.EqualFunc(got, want[key], slices.Equal[[]int64]) {
			p.t.Fatalf("row %d: %s, the stand-in's held events of %s were %v, want %v (echo %d, close %d, moves after the close %v)",
				tree.order.row, when, key, got, want[key], tree.echoEvent, tree.closeEvent, tree.moveEvents)
		}
	}
}

func (p *parentWaitsTree) routed(trees []*orderTree) {
	p.t.Helper()
	for _, tree := range trees {
		events, parents := tree.heldEvents(), p.front.relayed(tree.heldEvents())
		child := map[string][]int64{"queued": events, "sent": events}
		switch tree.order.route {
		case closeThenEcho:
			child["sent"] = append([]int64{tree.closeEvent, tree.echoEvent}, tree.moveEvents...)
		case historyOnly:
			child = map[string][]int64{"queued": events, "discarded": events}
		}
		p.heldAs(tree, "after its events took their route", child, map[string][]int64{"queued": parents, "sent": parents})
	}
	p.note("read back: the stand-in held each row's echo, close and moves of the person, and sent them in the row's order or discarded them, and holds none")
}

func (p *parentWaitsTree) deliver(tree *orderTree) {
	switch tree.order.route {
	case echoThenClose:
		p.front.sendHeld(heldOf(tree.child))
	case closeThenEcho:
		p.front.sendHeld(heldOf(tree.child, "issue.closed"))
		p.front.sendHeld(heldOf(tree.child))
	}
	p.front.unhold(tree.child, tree.root)
}

func (p *parentWaitsTree) restartAcross(trees []*orderTree, between func(), tune ...func(*overrides)) {
	p.t.Helper()
	p.d.stop()
	p.note("stopped the daemon")
	between()
	for _, tree := range trees {
		p.front.unhold(tree.child, tree.root)
	}
	rebindHeldPorts(p.t, &p.cfg)
	p.built = &built{}
	p.boot(tune...)
	p.note("booted the daemon again on the same store, broker and Dispatch board")
}

func (p *parentWaitsTree) launched(issue string, role claim.Role) []fake.Call {
	return slices.DeleteFunc(p.rt.Calls(), func(call fake.Call) bool {
		return call.Method != "Spawn" || call.Spec.Issue != issue || call.Spec.Role != role
	})
}

func (p *parentWaitsTree) finish(trees []*orderTree, control controlTree, restarted bool) {
	p.t.Helper()
	for _, tree := range trees {
		if tree.order.reopens() {
			p.closedAgain(tree)
		}
		testwait.Eventually(p.t, fmt.Sprintf("row %d: the declared consumer of %s started", tree.order.row, tree.child), func() bool {
			return len(p.launched(tree.root, claim.RoleTester)) > 0
		})
		p.takenOnlyWhenReady(tree.root, "waiting")
		p.front.pass(tree.root, "waiting")
		p.front.pass(tree.root, "preceding")
		closed := p.waitClose(tree.root, "")
		if !settledClose(closed) || closed.Expected <= tree.refused.Expected || len(closed.Children) != 0 {
			p.t.Fatalf("row %d: the close of %s = %+v, want the daemon's own close at a later revision than the refused %+v", tree.order.row, tree.root, closed, tree.refused)
		}
	}
	p.noBlanketWait(control.root)
	p.front.pass(control.root, "independent")
	if refused := p.waitClose(control.root, "CLOSE_CHILD_OPEN"); !settledClose(refused) || !slices.Equal(refused.Children, []string{control.child}) {
		p.t.Fatalf("the control parent's close = %+v, want its own close refused over its open child %s, which no task binds", refused, control.child)
	}
	p.noBlanketWait(control.root)
	p.front.move(control.child, record.DoneStatus, busPerson, false)
	if closed := p.waitClose(control.root, ""); !settledClose(closed) {
		p.t.Fatalf("the control parent's close after its child's = %+v, want its own close accepted", closed)
	}
	var broken string
	if testwait.Holds(time.Second, 100*time.Millisecond, func() bool {
		for _, tree := range trees {
			takes, childTakes := p.front.takesOf(tree.root, "waiting"), p.front.takesOf(tree.child, "original")
			childCloses := slices.DeleteFunc(p.front.closesOf(tree.child), func(asked treeClose) bool { return asked.Code != "" })
			rootCloses := slices.DeleteFunc(p.front.closesOf(tree.root), func(asked treeClose) bool { return asked.Code != "" })
			rootRefusals := slices.DeleteFunc(p.front.closesOf(tree.root), func(asked treeClose) bool { return asked.Code != "CLOSE_CHILD_OPEN" })
			closes := 1
			if tree.order.reopens() {
				closes = 2
			}
			switch {
			case len(takes) != 1 || !takes[0].Ready:
				broken = fmt.Sprintf("row %d: the declared consumer of %s was taken %+v, want once while ready", tree.order.row, tree.child, takes)
			case p.front.attempt(tree.root, "preceding") != tree.preceding:
				broken = fmt.Sprintf("row %d: the preceding attempt of %s is %s, want %s kept", tree.order.row, tree.root, p.front.attempt(tree.root, "preceding"), tree.preceding)
			case len(childTakes) != 1 || len(childCloses) != closes:
				broken = fmt.Sprintf("row %d: %s's original task was taken %d times and Dispatch closed it %d times, want once and %d",
					tree.order.row, tree.child, len(childTakes), len(childCloses), closes)
			case len(rootCloses) != 1 || len(rootRefusals) != 1:
				broken = fmt.Sprintf("row %d: Dispatch closed %s %d times and refused its close %d times, want once each", tree.order.row, tree.root, len(rootCloses), len(rootRefusals))
			case len(p.launched(tree.root, claim.RoleTester)) != 1 || !restarted && len(p.launched(tree.child, claim.RoleImplementer)) != 1:
				broken = fmt.Sprintf("row %d: %s's implementer started %d times and %s's tester %d times, want the tester once, and the implementer once where no restart relaunched its claim",
					tree.order.row, tree.child, len(p.launched(tree.child, claim.RoleImplementer)), tree.root, len(p.launched(tree.root, claim.RoleTester)))
			}
			if broken != "" {
				return true
			}
		}
		return false
	}) {
		p.t.Fatal(broken)
	}
	for _, tree := range trees {
		p.noDuplicateEffects(tree.moved, tree.root, tree.child)
	}
	p.noDuplicateEffects(0, control.root)
	p.note("read back over 1s: each declared consumer taken once while ready, each preceding attempt kept, each child's task taken once and closed once a revision, each parent closed once, and no notice published twice for one input")
}

func (p *parentWaitsTree) closedAgain(tree *orderTree) {
	p.t.Helper()
	var closes []treeClose
	testwait.Eventually(p.t, fmt.Sprintf("row %d: the daemon's close of %s again after the person's %v and the architect's %q", tree.order.row, tree.child, tree.order.moves, tree.order.shown), func() bool {
		closes = slices.DeleteFunc(p.front.closesOf(tree.child), func(asked treeClose) bool { return asked.Code != "" })
		return len(closes) == 2
	})
	if closes[1].Expected <= closes[0].Expected {
		p.t.Fatalf("row %d: the closes of %s = %+v, want the second at a later revision than the first", tree.order.row, tree.child, closes)
	}
	p.noBlanketWait(tree.root)
	p.note("read back: row %d's person moved %s to %v after its close and its own architect showed %q; its task stands passed, so the daemon asked Dispatch to close it again at revision %d, and %s kept its slot",
		tree.order.row, tree.child, tree.order.moves, tree.order.shown, closes[1].Expected, tree.root)
}
