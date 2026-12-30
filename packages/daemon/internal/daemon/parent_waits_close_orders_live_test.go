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
	"testing"
	"time"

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
	var rows []map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &rows); err != nil || recorder.Code != http.StatusOK {
		f.r.t.Errorf("read the board's listing = %d %s (%v)", recorder.Code, recorder.Body.Bytes(), err)
		answerRefusal(w, http.StatusServiceUnavailable, "LISTING_UNAVAILABLE", "the stand-in could not read its board's listing")
		return true
	}
	for i, row := range rows {
		if key, _ := row["key"].(string); stale[key] != nil {
			rows[i] = stale[key]
		}
	}
	f.answer(w, req, rows)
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

func (o closeOrder) todoReopen() bool { return o.reopens() && o.moves[len(o.moves)-1] == "todo" }

type orderTree struct {
	order       closeOrder
	root, child string
	architect   busArchitect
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
				architect := map[string]any{"kind": "session", "id": tree.architect.session}
				tree.moveEvents = append(tree.moveEvents, p.front.move(tree.child, tree.order.shown, architect, true).ID)
			}
		}
		p.front.mu.Unlock()
	}
	if tree.order.todoReopen() {
		p.board.verifyCloses(tree.child)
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
		switch {
		case tree.order.todoReopen():
			p.requestedWork(tree)
		case tree.order.reopens():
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
			requestedTakes := p.front.takesOf(tree.child, "requested")
			childCloses := slices.DeleteFunc(p.front.closesOf(tree.child), func(asked treeClose) bool { return asked.Code != "" })
			rootCloses := slices.DeleteFunc(p.front.closesOf(tree.root), func(asked treeClose) bool { return asked.Code != "" })
			rootRefusals := slices.DeleteFunc(p.front.closesOf(tree.root), func(asked treeClose) bool { return asked.Code != "CLOSE_CHILD_OPEN" })
			closes, requested := 1, 0
			if tree.order.reopens() {
				closes = 2
			}
			if tree.order.todoReopen() {
				requested = 1
			}
			switch {
			case len(takes) != 1 || !takes[0].Ready:
				broken = fmt.Sprintf("row %d: the declared consumer of %s was taken %+v, want once while ready", tree.order.row, tree.child, takes)
			case p.front.attempt(tree.root, "preceding") != tree.preceding:
				broken = fmt.Sprintf("row %d: the preceding attempt of %s is %s, want %s kept", tree.order.row, tree.root, p.front.attempt(tree.root, "preceding"), tree.preceding)
			case len(childTakes) != 1 || len(requestedTakes) != requested || len(childCloses) != closes:
				broken = fmt.Sprintf("row %d: %s's original task was taken %d times, its requested task %d times, and Dispatch closed it %d times, want once, %d and %d",
					tree.order.row, tree.child, len(childTakes), len(requestedTakes), len(childCloses), requested, closes)
			case len(rootCloses) != 1 || len(rootRefusals) != 1:
				broken = fmt.Sprintf("row %d: Dispatch closed %s %d times and refused its close %d times, want once each", tree.order.row, tree.root, len(rootCloses), len(rootRefusals))
			case len(p.launched(tree.root, claim.RoleTester)) != 1 || !restarted && len(p.launched(tree.child, claim.RoleImplementer)) != 1+requested:
				broken = fmt.Sprintf("row %d: %s's implementer started %d times and %s's tester %d times, want the tester once, and the implementer once a task taken where no restart relaunched its claim",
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
	p.note("read back over 1s: each declared consumer taken once while ready, each preceding attempt kept, each child's task taken once and closed once a revision, a requested task taken once where a person's todo asked for it, each parent closed once, and no notice published twice for one input")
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
	p.note("read back: row %d's person moved %s to %v after its close and its architect showed %q; its task stands passed, so the daemon asked Dispatch to close it again at revision %d, and %s kept its slot",
		tree.order.row, tree.child, tree.order.moves, tree.order.shown, closes[1].Expected, tree.root)
}

func (p *parentWaitsTree) requestedWork(tree *orderTree) {
	p.t.Helper()
	settled := func() []treeClose {
		return slices.DeleteFunc(p.front.closesOf(tree.child), func(asked treeClose) bool { return asked.Code != "" })
	}
	testwait.Eventually(p.t, fmt.Sprintf("row %d: %s back in its work after the person's todo", tree.order.row, tree.child), func() bool {
		return p.recorded(tree.child).Generation == 2 && p.board.statusOf(tree.child) == "in_progress" || len(settled()) > 1
	})
	p.diagReopen(tree.child, "after back-in-work wait")
	var broken string
	if testwait.Holds(2*time.Second, 100*time.Millisecond, func() bool {
		if closes := settled(); len(closes) != 1 {
			broken = fmt.Sprintf("row %d: Dispatch closed %s %d times with no new work taken, %+v; want the passes from before the person's todo to ask no close while the person's request is open",
				tree.order.row, tree.child, len(closes), closes)
		} else if waiting := p.front.takesOf(tree.root, "waiting"); len(waiting) != 0 {
			broken = fmt.Sprintf("row %d: the declared consumer of %s was taken %+v while the child's request is open, want no take before the child's later close",
				tree.order.row, tree.child, waiting)
		}
		return broken != ""
	}) {
		p.diagReopen(tree.child, "at hold failure")
		p.t.Fatal(broken)
	}
	recorded := p.recorded(tree.child)
	if recorded.Generation != 2 || recorded.Tree != tree.root || recorded.Parent == nil || *recorded.Parent != tree.root {
		p.t.Fatalf("row %d: after the person's todo %s stands at generation %d in tree %s under %v, want generation 2 under its open parent %s, in that parent's tree",
			tree.order.row, tree.child, recorded.Generation, recorded.Tree, recorded.Parent, tree.root)
	}
	var requests int
	var role, person string
	if err := p.st.Pool().QueryRow(context.Background(), `select count(*), coalesce(min(role), ''), coalesce(min(person), '') from defects
		where issue = $1 and kind = 'request' and carried_by = 2 and withdrawn_at is null and merged_at is null`, tree.child).
		Scan(&requests, &role, &person); err != nil {
		p.t.Fatalf("row %d: read the open requests of %s: %v", tree.order.row, tree.child, err)
	}
	if requests != 1 || role != string(record.RequesterPerson) || person != "smoke" {
		p.t.Fatalf("row %d: %s holds %d open requests carried by generation 2 (role %q, person %q), want the person smoke's one request",
			tree.order.row, tree.child, requests, role, person)
	}
	p.noBlanketWait(tree.root)
	p.note("read back over 2s: row %d's person moved %s to todo after its close; it runs generation 2 under %s with the person's request open, its standing pass asked no second close, and the declared consumer was not taken",
		tree.order.row, tree.child, tree.root)
	p.front.selectPlan(tree.child, treePlan(tree.child, "owner", 2, treeWork("original", "implementer"), treeWork("requested", "implementer")))
	requested := treeTaskKey(tree.child, "requested")
	testwait.Eventually(p.t, fmt.Sprintf("row %d: the daemon's recorded take of %s's requested task", tree.order.row, tree.child), func() bool {
		var taken bool
		if err := p.st.Pool().QueryRow(context.Background(), `select exists (select 1 from task_take_requests
			where issue = $1 and task_key = $2 and attempt is not null and not refused)`, tree.child, requested).Scan(&taken); err != nil {
			p.t.Fatalf("row %d: read the takes of %s: %v", tree.order.row, tree.child, err)
		}
		return taken
	})
	takes := p.front.takesOf(tree.child, "requested")
	if len(takes) != 1 || !takes[0].Ready || len(settled()) != 1 || len(p.front.takesOf(tree.root, "waiting")) != 0 {
		p.t.Fatalf("row %d: the takes of %s's requested task are %+v, Dispatch closed it %d times and the declared consumer was taken %+v; want one take while ready, one close and no take of the consumer",
			tree.order.row, tree.child, takes, len(settled()), p.front.takesOf(tree.root, "waiting"))
	}
	p.front.pass(tree.child, "requested")
	var closes []treeClose
	testwait.Eventually(p.t, fmt.Sprintf("row %d: the daemon's close of %s after its requested task passed", tree.order.row, tree.child), func() bool {
		closes = settled()
		return len(closes) == 2
	})
	if closes[1].Expected <= takes[0].Revision || closes[1].Expected <= closes[0].Expected {
		p.t.Fatalf("row %d: the closes of %s = %+v, want the second after the take of its requested task at revision %d", tree.order.row, tree.child, closes, takes[0].Revision)
	}
	p.noBlanketWait(tree.root)
	p.note("read back: row %d's daemon took %s's requested task once at revision %d and asked its close again at revision %d, after that task passed, and %s kept its slot",
		tree.order.row, tree.child, takes[0].Revision, closes[1].Expected, tree.root)
}

func (p *parentWaitsTree) diagReopen(child, when string) {
	r := p.recorded(child)
	p.t.Logf("DIAG %s %s record: gen=%d status=%s phase=%s dispatch=%s closedOnChecks=%v readmittedGen=%d readmittedSeq=%d lastSeq=%d tree=%s parent=%v todoMove=%d stopped=%q",
		when, child, r.Generation, r.Status, r.Phase, r.DispatchStatus, r.ClosedOnChecksAt, r.ReadmittedGeneration, r.ReadmittedSeq, r.LastDispatchSeq, r.Tree, r.Parent, r.TodoMoveSeq, r.StoppedBy)
	for _, q := range []string{
		`select concat_ws(' ', id::text, kind::text, generation::text, coalesce(carried_by::text, '-'), (withdrawn_at is null)::text, (merged_at is null)::text, coalesce(role::text, ''), coalesce(person::text, ''), coalesce(text, '')) from defects where issue = $1 order by id`,
		`select concat_ws(' ', task_key, readiness_revision::text, (attempt is not null)::text, refused::text) from task_take_requests where issue = $1`,
	} {
		rows, err := p.st.Pool().Query(context.Background(), q, child)
		if err != nil {
			p.t.Logf("DIAG %s query error: %v", child, err)
			continue
		}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				p.t.Logf("DIAG scan: %v", err)
			}
			p.t.Logf("DIAG %s %s row: %s", when, child, line)
		}
		if err := rows.Err(); err != nil {
			p.t.Logf("DIAG rows: %v", err)
		}
		rows.Close()
	}
}

// TestTheParentsWorkThroughEachStreamOrderOfItsChildsCloseLive runs rows 1 to 3 of the order table in
// scripts/e2e/docs/parent-waits.md on the current task wire, each in a tree of its own in one daemon,
// beside a parent whose plan binds no task to its open child. An earlier release's own testing write
// of the child sits in the child's log before the close, as a historical input: the daemon writes no
// testing now. The stand-in holds the child's events until the close is recorded with both held. The
// daemon's own verified close of the child then reaches it after that echo (row 1) or before it (row
// 2), or a person takes the child back to todo as Dispatch closes it (row 3); the case checks which
// held events the stand-in sent, in which order. The person's todo is a request for new work (R22,
// v-new-work): the child starts its next generation under its open parent, in the parent's tree, with
// the request recorded, and its standing pass asks no close while the request is open. The architect's
// next plan then adds a requested task, which the daemon takes once, and the child's second close
// follows that task's pass. Each parent keeps its slot and its preceding attempt, Dispatch refuses
// each premature close, only the task that declares the child's result waits, and it starts once after
// the child's last close.
//
//nolint:paralleltest // a live proof on the one NATS server LEGION_E2E_NATS_URL names, whose stream ENVOY_NOTIFICATIONS it creates.
func TestTheParentsWorkThroughEachStreamOrderOfItsChildsCloseLive(t *testing.T) {
	p := newParentWaitsTree(t)
	control, trees := p.treesFor([]closeOrder{
		{row: 1, route: echoThenClose},
		{row: 2, route: closeThenEcho},
		{row: 3, route: echoThenClose, moves: []string{"todo"}},
	})
	p.boot()
	p.step("step1-each-child-runs-and-each-premature-close-is-refused", func() { p.childRunning(trees, control) })
	p.step("step2-the-childs-close-and-the-earlier-echo-reach-the-daemon-in-each-order", func() {
		for _, tree := range trees {
			p.closeChild(tree, false)
			p.deliver(tree)
		}
		p.routed(trees)
	})
	p.step("step3-only-the-declared-consumer-waits-and-starts-once", func() { p.finish(trees, control, false) })
}

// TestTheParentsWorkThroughARestartAroundItsChildsCloseLive runs rows 4 to 7 of the order table in
// scripts/e2e/docs/parent-waits.md on the current task wire. Dispatch closes each child on the
// daemon's request, after an earlier release's own testing write of the child, and the daemon stops
// before either event reaches it. Row 4's events reach the stream while the daemon is down. Rows 5 to
// 7 never reach the stream: the boot's listing and the child's history carry them, with a person's
// move to in_progress after the close (row 6), and in row 7 the architect that manages the child, the
// session that released it, then moves it to testing, a display stage no person writes (R47). The case checks which held events of
// the child and its parent the stand-in sent or discarded. A person's move to in_progress requests no
// new work, and neither it nor the display stage changes the child's passed task, so the daemon asks
// Dispatch to close the child again. Each parent keeps its slot and preceding attempt, and its
// declared consumer starts once, after the child's last close.
//
//nolint:paralleltest // a live proof on the one NATS server LEGION_E2E_NATS_URL names, whose stream ENVOY_NOTIFICATIONS it creates.
func TestTheParentsWorkThroughARestartAroundItsChildsCloseLive(t *testing.T) {
	p := newParentWaitsTree(t)
	control, trees := p.treesFor([]closeOrder{
		{row: 4, route: streamWhileDown},
		{row: 5, route: historyOnly},
		{row: 6, route: historyOnly, moves: []string{"in_progress"}},
		{row: 7, route: historyOnly, moves: []string{"in_progress"}, shown: "testing"},
	})
	p.boot()
	p.step("step1-each-child-runs-and-each-premature-close-is-refused", func() { p.childRunning(trees, control) })
	p.step("step2-dispatch-closes-each-child-and-the-daemon-stops-before-it-hears", func() {
		for _, tree := range trees {
			p.closeChild(tree, true)
		}
		p.restartAcross(trees, func() {
			for _, tree := range trees {
				if tree.order.route == historyOnly {
					p.front.dropHeld(heldOf(tree.child))
				} else {
					p.front.sendHeld(heldOf(tree.child))
				}
				p.front.sendHeld(heldOf(tree.root))
			}
			p.board.listing()
		})
		p.routed(trees)
	})
	p.step("step3-only-the-declared-consumer-waits-and-starts-once", func() { p.finish(trees, control, true) })
}

// TestTheParentsWorkThroughABootListingAroundItsChildsCloseLive runs rows 8 to 12 of the order table
// in scripts/e2e/docs/parent-waits.md on the current task wire. Dispatch closes each child on the
// daemon's request, after an earlier release's own testing write of the child, and the daemon stops
// before either event reaches it. Rows 8 and 9 list the child at the boot as it stood before its
// close; its events reach the stream while the daemon is down (row 8) or only after the boot applied
// the listing (row 9). Rows 10 to 12 list the child as it stands after the close: a person's move to
// in_progress, then the architect that manages the child, the session that released it, moves it to
// testing, a display stage no person writes (R47); those events reach the stream after the boot (row 10) or never (row 11), or the close
// over the earlier echo, whose events reach the stream after the boot (row 12). The case checks which
// held events of the child and its parent the stand-in sent or discarded. A person's move to
// in_progress requests no new work, and neither it nor the display stage changes the child's passed
// task, so the daemon asks Dispatch to close the child again. Each parent keeps its slot and preceding
// attempt, and its declared consumer starts once, after the child's last close.
//
//nolint:paralleltest // a live proof on the one NATS server LEGION_E2E_NATS_URL names, whose stream ENVOY_NOTIFICATIONS it creates.
func TestTheParentsWorkThroughABootListingAroundItsChildsCloseLive(t *testing.T) {
	p := newParentWaitsTree(t)
	control, trees := p.treesFor([]closeOrder{
		{row: 8, route: streamWhileDown, stale: true},
		{row: 9, route: afterTheBoot, stale: true},
		{row: 10, route: afterTheBoot, moves: []string{"in_progress"}, shown: "testing"},
		{row: 11, route: historyOnly, moves: []string{"in_progress"}, shown: "testing"},
		{row: 12, route: afterTheBoot},
	})
	p.boot()
	p.step("step1-each-child-runs-and-each-premature-close-is-refused", func() { p.childRunning(trees, control) })
	p.step("step2-dispatch-closes-each-child-and-the-boot-lists-it-before-its-events-reach-the-daemon", func() {
		for _, tree := range trees {
			p.closeChild(tree, true)
		}
		p.restartAcross(trees, func() {
			for _, tree := range trees {
				switch tree.order.route {
				case historyOnly:
					p.front.dropHeld(heldOf(tree.child))
				case streamWhileDown:
					p.front.sendHeld(heldOf(tree.child))
				}
				if tree.order.route != afterTheBoot {
					p.front.sendHeld(heldOf(tree.root))
				}
			}
			p.board.listing()
		})
		for _, tree := range trees {
			if tree.order.route == afterTheBoot {
				p.front.sendHeld(heldOf(tree.child))
				p.front.sendHeld(heldOf(tree.root))
			}
		}
		p.routed(trees)
	})
	p.step("step3-only-the-declared-consumer-waits-and-starts-once", func() { p.finish(trees, control, true) })
}
