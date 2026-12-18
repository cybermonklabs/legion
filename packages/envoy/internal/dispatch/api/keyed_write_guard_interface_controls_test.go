//go:build !race

package api

import (
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"
	"testing"
)

// checkInterfaceStatementControls is TestTheKeyedWriteGuardSeesWhatItGuards's part for a statement
// sent through an interface that may hold a pool (throughInterface), run on that test's guard.
func checkInterfaceStatementControls(t *testing.T, guard *keyedWriteGuard) {
	t.Helper()
	// A statement sent through an interface that may hold a pool is judged where a keyed path hands
	// that interface the pool, and nowhere a transaction reaches it. The keyed delivery writes hand
	// loadMessage the pool (acceptDeliveryAs, retryMessageDelivery), and every keyed path hands
	// writeNearCopyCheck a transaction (createIssueFrom's, writeNearCopyCheckApart's): with SQL the
	// guard cannot read planted in each statement both send through queryer, the guard's own pass
	// refuses each of loadMessage's and none of writeNearCopyCheck's.
	if guard.interfaceStatements["api.server.loadMessage"] == 0 {
		t.Errorf("the guard's own pass reads no statement api.server.loadMessage sends through queryer: %v", guard.interfaceStatements)
	}
	planted := newKeyedWriteGuard(t)
	planted.planted = map[*ast.CallExpr]ast.Expr{}
	plant := func(name string) []string {
		fn := planted.graph.named[name]
		if fn == nil || !planted.reached[fn] {
			t.Errorf("the guard does not reach %s", name)
			return nil
		}
		var lines []string
		for _, call := range ownCalls(fn) {
			if receiver, _ := planted.interfaceStatement(call); receiver != nil {
				planted.planted[call] = ast.NewIdent("unreadableStatement")
				lines = append(lines, planted.graph.line(fn.source, call))
			}
		}
		if len(lines) == 0 {
			t.Errorf("the guard reads no statement %s sends through an interface that may hold the pool", name)
		}
		return lines
	}
	loads, nears := plant("api.server.loadMessage"), plant("api.server.writeNearCopyCheck")
	unreadable := map[string]bool{}
	for _, offence := range planted.offences() {
		if strings.Contains(offence.why, "cannot read") {
			unreadable[offence.at] = true
		}
	}
	for _, line := range loads {
		if !unreadable[line] {
			t.Errorf("the guard's pass refuses no planted statement at %s, which api.server.loadMessage sends through queryer on the pool", line)
		}
	}
	for _, line := range nears {
		if unreadable[line] {
			t.Errorf("the guard's pass refuses the planted statement at %s, which api.server.writeNearCopyCheck sends through queryer on a transaction", line)
		}
	}
	// A receiver handed down runs the statement inside a transaction only where its type holds
	// Commit: neither the pool nor a struct that embeds it does.
	if begin := guard.objects[guard.graph.named["store.Pool.Begin"]]; begin == nil {
		t.Error("the guard reads no store.Pool.Begin, whose types the receiver control takes")
	} else {
		pool, tx := begin.Signature().Recv().Type(), begin.Signature().Results().At(0).Type()
		wrapper := types.NewPointer(types.NewNamed(types.NewTypeName(token.NoPos, nil, "poolWrapper", nil),
			types.NewStruct([]*types.Var{types.NewField(token.NoPos, nil, "Pool", pool, true)}, nil), nil))
		if !runsInside(tx) {
			t.Errorf("the guard does not take %s, a transaction, as running a statement inside itself", tx)
		}
		for _, bare := range []types.Type{pool, wrapper} {
			if runsInside(bare) {
				t.Errorf("the guard takes %s as running a statement inside a transaction", bare)
			}
		}
	}
	// A function a reached call is handed as a value runs where the parameter it is handed through
	// is called (parameterCalls); where the guard cannot follow that parameter to every call of it,
	// callSites gives the function a passed site, and a statement it sends through queryer is judged
	// there as on the pool. writeMarksIn hands store.LockOwnersShared to lockMarkThreads, which hands
	// it on to lockInboxReadOwners, which calls it on its transaction; some reached call hands a
	// function where the guard cannot follow it; and a statement of loadMessage whose only site is a
	// passed one is judged where it is sent.
	bodies := func(expr ast.Expr) []*lockFunction {
		resolved, _ := guard.graph.resolve(expr)
		return resolved
	}
	sites := guard.callSites()
	passed := 0
	for fn, fnSites := range sites {
		for _, site := range fnSites {
			if site.passed && slices.ContainsFunc(site.call.Args, func(argument ast.Expr) bool {
				return slices.Contains(bodies(argument), fn)
			}) {
				passed++
			}
		}
	}
	if passed == 0 {
		t.Error("callSites records no passed site for any function a reached call is handed as a value")
	}
	if shared, owners := guard.graph.named["store.LockOwnersShared"], guard.graph.named["api.lockInboxReadOwners"]; shared == nil || owners == nil {
		t.Error("the guard reads no store.LockOwnersShared or api.lockInboxReadOwners, which the parameter control takes")
	} else if !slices.ContainsFunc(sites[shared], func(site callSite) bool { return !site.passed && site.fn == owners }) {
		t.Errorf("callSites records no call of store.LockOwnersShared in api.lockInboxReadOwners, which calls it through its lock parameter: %d sites", len(sites[shared]))
	}
	// A function handed through a variable or field is reached and has its sites as one named as a
	// value does: writeMarksIn hands lockMarkThreads the lock it chose in its variable owners,
	// store.LockOwners or store.LockOwnersShared. And an instantiated function value (send[T]) is the
	// function it names.
	marks, threads := guard.graph.named["api.server.writeMarksIn"], guard.graph.named["api.lockMarkThreads"]
	exclusive, shared, owners := guard.graph.named["store.LockOwners"], guard.graph.named["store.LockOwnersShared"], guard.graph.named["api.lockInboxReadOwners"]
	if marks == nil || threads == nil || exclusive == nil || shared == nil || owners == nil {
		t.Error("the guard reads no api.server.writeMarksIn, api.lockMarkThreads, store.LockOwners, store.LockOwnersShared or api.lockInboxReadOwners, which the handed-value controls take")
	} else {
		handed := false
		for _, call := range ownCalls(marks) {
			if slices.Contains(bodies(call.Fun), threads) {
				callees := guard.callees(call)
				handed = slices.Contains(callees, exclusive) && slices.Contains(callees, shared)
			}
		}
		if !handed {
			t.Error("the guard's walk takes neither store.LockOwners nor store.LockOwnersShared as run by writeMarksIn's call of lockMarkThreads, which hands them in its variable owners")
		}
		instantiated := false
		for fn := range guard.reached {
			for _, call := range ownCalls(fn) {
				if !slices.Contains(bodies(call.Fun), owners) || len(call.Args) < 4 || !slices.Contains(bodies(call.Args[3]), shared) {
					continue
				}
				one := &ast.IndexExpr{X: call.Args[3], Index: ast.NewIdent("T")}
				two := &ast.IndexListExpr{X: call.Args[3], Indices: []ast.Expr{ast.NewIdent("A"), ast.NewIdent("B")}}
				// lockGraph.functionValue is also what addStored reads an assigned value with, so a
				// variable that stores an instantiated function stores the function.
				instantiated = slices.Contains(guard.graph.functionValue(one), shared) && slices.Contains(guard.graph.functionValue(two), shared) &&
					slices.Contains(bodies(one), shared) && slices.Contains(bodies(two), shared)
			}
		}
		if !instantiated {
			t.Error("the guard takes store.LockOwnersShared, handed to lockInboxReadOwners, as no function once written instantiated (LockOwnersShared[T], LockOwnersShared[A, B])")
		}
	}
	if load := guard.graph.named["api.server.loadMessage"]; load == nil {
		t.Error("the guard reads no api.server.loadMessage, which the passed control takes")
	} else {
		only := map[*lockFunction][]callSite{load: {{fn: load, call: &ast.CallExpr{}, passed: true}}}
		// forwarded is the guard with loadMessage's receiver read as assigned, so a statement goes
		// straight to the SQL forwarding, and with loadMessage's own id planted as each statement's
		// SQL, so the forwarding meets SQL that is a parameter: the passed site is where it is judged.
		forwarded := *guard
		forwarded.planted, forwarded.assigned = map[*ast.CallExpr]ast.Expr{}, map[*lockFunction]map[int]bool{load: {}}
		judgedAll, forwardedAll := true, true
		statements := 0
		for _, call := range ownCalls(load) {
			receiver, what := guard.interfaceStatement(call)
			if receiver == nil {
				continue
			}
			statements++
			judged := guard.throughInterface(only, load, call, receiver, call.Args[1], what)
			judgedAll = judgedAll && slices.ContainsFunc(judged, func(j judgment) bool { return j.at == call })
			receiverIndex, held := guard.parameter(load, receiver)
			carried := false
			if len(call.Args) > 2 {
				_, carried = guard.parameter(load, call.Args[2])
			}
			if !held || !carried {
				t.Errorf("the passed control takes the receiver and third argument of each statement api.server.loadMessage sends through queryer as its parameters, and at %s they are not", guard.graph.line(load.source, call))
				forwardedAll = false
				continue
			}
			forwarded.assigned[load][receiverIndex] = true
			forwarded.planted[call] = call.Args[2]
			judged = forwarded.throughInterface(only, load, call, receiver, call.Args[1], what)
			forwardedAll = forwardedAll && slices.ContainsFunc(judged, func(j judgment) bool { return j.at == call && j.sql == call.Args[2] })
		}
		if statements == 0 || !judgedAll || !forwardedAll {
			t.Errorf("with a passed site its only one, the guard judges each of the %d statements api.server.loadMessage sends through queryer where it is sent: %t on its receiver, %t with its receiver assigned and its id as the SQL; want both", statements, judgedAll, forwardedAll)
		}
	}
	// A parameter a function assigns no longer holds what its caller passed, so neither a receiver
	// nor SQL is followed through it: recordNearCopyRefusal assigns its ctx, and loadMessage assigns
	// none of its parameters.
	for _, parameter := range []struct {
		function string
		index    int
		assigned bool
	}{{"api.server.recordNearCopyRefusal", 0, true}, {"api.server.loadMessage", 1, false}} {
		fn := guard.graph.named[parameter.function]
		if fn == nil {
			t.Errorf("the guard reads no %s, which the reassignment control takes", parameter.function)
			continue
		}
		if got := guard.reassigned(fn, parameter.index); got != parameter.assigned {
			t.Errorf("the guard reads %s's parameter %d as assigned %t, want %t", parameter.function, parameter.index, got, parameter.assigned)
		}
	}
	// SQL a function receives as a parameter is read from its callers, and judged where it is sent
	// once a function on the way assigns that parameter, in the guard's own pass. The control takes a
	// reached function that sends through queryer on one of its parameters, with a reached caller that
	// hands it the pool and passes another of its parameters from a parameter of its own, and plants
	// that other parameter as the SQL of each such statement. Unassigned, the statements are refused
	// only upstream of the function and of that caller; with the function's parameter read as
	// assigned, at the function's sends; with the caller's, at the caller's call.
	// docs.Service.documentRooms's bare pool statement, with its SQL parameter read as assigned, is
	// refused where it is sent rather than read from its callers.
	t.Run("SQL a function assigns is not followed to its callers", func(t *testing.T) {
		rooms := guard.graph.named["docs.Service.documentRooms"]
		if rooms == nil || !guard.reached[rooms] {
			t.Fatal("the guard does not reach docs.Service.documentRooms, which the forwarding control takes")
		}
		roomsIndex, carries := guard.carriers[guard.objects[rooms]]
		if !carries {
			t.Fatal("the guard reads no SQL parameter of docs.Service.documentRooms, which the forwarding control takes")
		}
		sites := guard.callSites()
		var (
			sender       *lockFunction
			sends        []*ast.CallExpr
			sql          *ast.Ident
			sqlIndex     int
			through      callSite
			throughIndex int
		)
		reached := slices.SortedFunc(maps.Keys(guard.reached), func(a, b *lockFunction) int { return strings.Compare(a.name, b.name) })
	search:
		for _, fn := range reached {
			object := guard.objects[fn]
			if object == nil || fn.body == nil {
				continue
			}
			receiverIndex := -1
			var calls []*ast.CallExpr
			for _, call := range ownCalls(fn) {
				receiver, _ := guard.interfaceStatement(call)
				if receiver == nil {
					continue
				}
				if index, held := guard.parameter(fn, receiver); held && !guard.reassigned(fn, index) && (receiverIndex < 0 || index == receiverIndex) {
					receiverIndex, calls = index, append(calls, call)
				}
			}
			if receiverIndex < 0 {
				continue
			}
			params := object.Signature().Params()
			for p := range params.Len() {
				if p == receiverIndex || guard.reassigned(fn, p) {
					continue
				}
				var ident *ast.Ident
				ast.Inspect(fn.body, func(node ast.Node) bool {
					if id, ok := node.(*ast.Ident); ok && guard.graph.info.Uses[id] == params.At(p) {
						ident = id
					}
					return ident == nil
				})
				if ident == nil {
					continue
				}
				candidates := slices.Clone(sites[fn])
				slices.SortFunc(candidates, func(a, b callSite) int {
					return strings.Compare(guard.graph.line(a.fn.source, a.call), guard.graph.line(b.fn.source, b.call))
				})
				for _, site := range candidates {
					if site.passed || len(site.call.Args) != params.Len() || len(sites[site.fn]) == 0 {
						continue
					}
					if typ := guard.staticType(site.call.Args[receiverIndex]); typ == nil || runsInside(typ) || mayHoldPool(typ) {
						continue
					}
					if index, held := guard.parameter(site.fn, site.call.Args[p]); held && !guard.reassigned(site.fn, index) {
						sender, sends, sql, sqlIndex, through, throughIndex = fn, calls, ident, p, site, index
						break search
					}
				}
			}
		}
		if sender == nil {
			t.Fatal("the forwarding control finds no reached function that sends through queryer on a parameter, with a reached caller that hands it the pool and passes it a parameter of its own")
		}
		throughLine := guard.graph.line(through.fn.source, through.call)
		var lines []string
		for _, call := range sends {
			lines = append(lines, guard.graph.line(sender.source, call))
		}
		run := func(assigned map[*lockFunction]map[int]bool) []keyedWriteOffence {
			g := newKeyedWriteGuard(t)
			g.planted, g.assigned = map[*ast.CallExpr]ast.Expr{}, assigned
			for _, call := range sends {
				g.planted[call] = sql
			}
			return g.offences()
		}
		refusedAt := func(offences []keyedWriteOffence, line string) bool {
			return slices.ContainsFunc(offences, func(offence keyedWriteOffence) bool { return offence.at == line })
		}
		atSends := func(offences []keyedWriteOffence) bool {
			return slices.ContainsFunc(lines, func(line string) bool { return refusedAt(offences, line) })
		}
		atRooms := func(offences []keyedWriteOffence) bool {
			return slices.ContainsFunc(offences, func(offence keyedWriteOffence) bool { return offence.function == rooms.name })
		}
		offences := run(nil)
		upstream := slices.ContainsFunc(offences, func(offence keyedWriteOffence) bool {
			return strings.HasPrefix(offence.why, "a bare statement for ") && offence.at != throughLine && !slices.Contains(lines, offence.at)
		})
		if !upstream || atSends(offences) || refusedAt(offences, throughLine) || atRooms(offences) {
			t.Errorf("with %s's parameter %d planted as its SQL and nothing assigned, the guard's pass refuses: %v; want it refused only upstream of %s and of %s (%s)",
				sender.name, sqlIndex, offences, sender.name, through.fn.name, throughLine)
		}
		offences = run(map[*lockFunction]map[int]bool{sender: {sqlIndex: true}, rooms: {roomsIndex: true}})
		if !atSends(offences) || !atRooms(offences) {
			t.Errorf("with %s's parameter %d and %s's SQL parameter read as assigned, the guard's pass refuses: %v; want %s's planted statements where it sends them, and %s's",
				sender.name, sqlIndex, rooms.name, offences, sender.name, rooms.name)
		}
		offences = run(map[*lockFunction]map[int]bool{through.fn: {throughIndex: true}})
		if !refusedAt(offences, throughLine) {
			t.Errorf("with %s's parameter %d read as assigned, the guard's pass refuses: %v; want %s's planted statement at %s's call, %s",
				through.fn.name, throughIndex, offences, sender.name, through.fn.name, throughLine)
		}
	})
}
