package main

import (
	"go/ast"
	"maps"
	"slices"
	"strings"
	"testing"
)

// wakePublishers are the functions a wake report is published through, by the name a call site
// names them by: the producers' own (reportRoleWake, reportAgentWake, publishSweptRoleWake,
// storeAgentWake), the two that publish a report (publishWakeReport retried, storeKeyedWake once),
// the pair publish both of those make (storeWakeCopies), and the reporter that runs a route's
// report off its answer, a method (wakeReporter.report), named here by its selector.
var wakePublishers = []string{
	"reportRoleWake", "reportAgentWake", "publishSweptRoleWake", "storeAgentWake",
	"publishWakeReport", "storeKeyedWake", "storeWakeCopies", "wakeReporter.report",
}

// wakeCallSite is one call of a wake publisher: the file, the function the call is in
// (Type.method for a method), and the publisher it calls.
type wakeCallSite struct {
	file, function, callee string
}

// wakeProducerSites is the wake producers by call site, with the number of calls each site makes.
// Every site but listener_ready's has as many rows in wakeProducers, whose site text begins with
// the file and the function, which TestEachWakeIsStoredOnItsProjectsSubjectAndTheSharedOne
// drives; listener_ready's has a row of its own there.
var wakeProducerSites = map[wakeCallSite]int{
	{"send_role.go", "handOffOrKeepRoleSend", "reportRoleWake"}:         1,
	{"send_role.go", "keepRoleSend", "reportRoleWake"}:                  1,
	{"confirmed.go", "roleSend.noHolder", "reportRoleWake"}:             2,
	{"role_keep_sweep.go", "raiseKeptRoleWake", "publishSweptRoleWake"}: 1,
	{"api.go", "sendHandler", "reportAgentWake"}:                        1,
	{"unplaceable_delivery.go", "reportNoRecordWake", "storeAgentWake"}: 1,
	{"followed_wake.go", "reportFollowedWakes", "storeKeyedWake"}:       1,
	{"wake.go", "startListenerReadyReports", "publishWakeReport"}:       2,
}

// declaredName is fn's name as a call site list names it: Type.method for a method, the name
// alone for a function.
func declaredName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	receiver := fn.Recv.List[0].Type
	if star, ok := receiver.(*ast.StarExpr); ok {
		receiver = star.X
	}
	if ident, ok := receiver.(*ast.Ident); ok {
		return ident.Name + "." + fn.Name.Name
	}
	return fn.Name.Name
}

// calledPublisher is the wake publisher call calls, or "" for any other call: a function by its
// bare name, and the reporter's method by its selector, report, with the arguments it takes (a
// call of another type's report with none, as role_keep.go's judged.report() is, is no wake).
func calledPublisher(call *ast.CallExpr) string {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		if slices.Contains(wakePublishers, fun.Name) {
			return fun.Name
		}
	case *ast.SelectorExpr:
		if fun.Sel.Name == "report" && len(call.Args) > 0 {
			return "wakeReporter.report"
		}
	}
	return ""
}

// requireWakeProducerInventory walks the package's sources (listenerSources), as the package's
// other source walks read them, for every call of a function a wake report is published through
// (wakePublishers). A call one of those functions makes of another is the publish's own path and
// is passed over. Every other call site is a producer: it fails the test naming each one, by file
// and function, that wakeProducerSites does not hold, or holds with another number of calls, and
// each one wakeProducerSites holds that has no row of its own in the rows that store each wake on
// both subjects (wakeProducers).
func requireWakeProducerInventory(t *testing.T) {
	t.Helper()
	found := map[wakeCallSite]int{}
	for file, source := range listenerSources(t) {
		for _, decl := range source.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || slices.Contains(wakePublishers, declaredName(fn)) {
				continue
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok {
					if callee := calledPublisher(call); callee != "" {
						found[wakeCallSite{file: file, function: declaredName(fn), callee: callee}]++
					}
				}
				return true
			})
		}
	}
	for _, site := range slices.SortedFunc(maps.Keys(found), compareWakeCallSites) {
		if want, listed := wakeProducerSites[site]; !listed {
			t.Errorf("%s %s calls %s %d times, and wakeProducerSites holds no such producer: add its row to wakeProducers and its site to wakeProducerSites",
				site.file, site.function, site.callee, found[site])
		} else if found[site] != want {
			t.Errorf("%s %s calls %s %d times, and wakeProducerSites holds %d", site.file, site.function, site.callee, found[site], want)
		}
	}
	rows := wakeProducers()
	for _, site := range slices.SortedFunc(maps.Keys(wakeProducerSites), compareWakeCallSites) {
		if found[site] == 0 {
			t.Errorf("wakeProducerSites holds %s %s's call of %s, which the sources no longer make", site.file, site.function, site.callee)
		}
		if site.function == "startListenerReadyReports" {
			continue
		}
		prefix := site.file + " " + site.function + ":"
		if got := len(slices.DeleteFunc(slices.Clone(rows), func(row wakeProducer) bool { return !strings.HasPrefix(row.site, prefix) })); got != wakeProducerSites[site] {
			t.Errorf("%s %s makes %d calls of %s, and wakeProducers has %d rows for it", site.file, site.function, wakeProducerSites[site], site.callee, got)
		}
	}
}

// TestEveryCallerOfAWakePublishHasARowInTheProducerInventory holds every call site of a wake
// publisher in the package's sources to wakeProducerSites and to the rows of wakeProducers
// (requireWakeProducerInventory).
func TestEveryCallerOfAWakePublishHasARowInTheProducerInventory(t *testing.T) {
	t.Parallel()
	requireWakeProducerInventory(t)
}

func compareWakeCallSites(a, b wakeCallSite) int {
	return strings.Compare(a.file+" "+a.function+" "+a.callee, b.file+" "+b.function+" "+b.callee)
}
