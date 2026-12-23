package api

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// TestTheRelatedCheckAndItsLegEachRunOnTheirOwnConnection holds the related-item check of one
// project and its cross-project leg, once the meaning_vectors fill is done with
// DISPATCH_MEANING_VECTOR_ARMS on, to their meaning queues on the one connection of the related place
// each holds, with no helper: bob's check of HOME, a question's (POST
// /api/v1/projects/{key}/related), on the walk-twin template with every slice of more than one copy
// walked. Each of the two reads sends its lock batch, its items and the statement that binds their
// rows on one backend, the two reads on two backends, and no statement opens a helper's transaction.
// The check walks HOME's issue, ask and message slices to their one-project depth, with
// hnsw.ef_search equal to it, as a search of one project does; the leg walks SIDE's ask slice to the
// ask graph's L, as a search of several projects does. The control counts a search of HOME by the
// same rule: its queue opens its one helper, so its lock batch, its items and its page run on two
// backends, and the count must report it.
func TestTheRelatedCheckAndItsLegEachRunOnTheirOwnConnection(t *testing.T) {
	t.Parallel()
	w := newForcedWalkWorld(t)
	// The control's search waits for its helper's connection as long as the machine's load needs.
	w.served.meaningArmsAcquire = time.Minute
	offered, sent := w.related(t)
	if len(offered.Related) == 0 || len(offered.OtherProjects) == 0 {
		t.Fatalf("the check of HOME offers %d related items and %d of other projects (%s), want both", len(offered.Related), len(offered.OtherProjects), offered.Search)
	}
	locks := func(project string) func(forcedWalkSent) bool {
		return func(statement forcedWalkSent) bool {
			if statement.sql != meaningVectorLocksSQL {
				return false
			}
			projects, _ := forcedWalkArgs(statement.args)[0].([]string)
			return slices.Equal(projects, []string{project})
		}
	}
	item := func(statement forcedWalkSent) bool { return strings.HasPrefix(statement.sql, "/* meaning ") }
	binds := func(statement forcedWalkSent) bool {
		return !item(statement) && strings.Contains(statement.sql, "jsonb_to_recordset(")
	}
	check := func(statement forcedWalkSent) bool {
		return (item(statement) || binds(statement)) && !forcedWalkLeg(statement) && !strings.Contains(statement.sql, relatedOtherProjectsArm.name+" as (") ||
			locks("HOME")(statement)
	}
	leg := func(statement forcedWalkSent) bool {
		return item(statement) && forcedWalkLeg(statement) || binds(statement) && strings.Contains(statement.sql, relatedOtherProjectsArm.name+" as (") ||
			locks("SIDE")(statement)
	}
	// oneBackend fails tb unless every statement of sent that of claims ran on one backend, and
	// answers it; a read that sent no statement that binds its items' rows ran no queue.
	oneBackend := func(tb testing.TB, what string, sent []forcedWalkSent, of func(forcedWalkSent) bool) uint32 {
		var backends []uint32
		bound := false
		for _, statement := range sent {
			if of(statement) {
				backends = append(backends, statement.pid)
				bound = bound || binds(statement)
			}
		}
		slices.Sort(backends)
		backends = slices.Compact(backends)
		if !bound || len(backends) != 1 {
			tb.Errorf("%s sent a statement that binds its items' rows %t, and its queue's statements ran on the backends %v, want one", what, bound, backends)
			return 0
		}
		return backends[0]
	}
	checkBackend := oneBackend(t, "the related-item check of HOME", sent, check)
	legBackend := oneBackend(t, "its cross-project leg", sent, leg)
	if checkBackend == legBackend {
		t.Errorf("the check and its leg ran on one backend, %d, want each on the connection of its own related place", checkBackend)
	}
	for _, statement := range sent {
		if strings.Contains(statement.sql, "set transaction snapshot") {
			t.Errorf("a statement of the check opened a helper's transaction on backend %d", statement.pid)
		}
	}
	walks := 0
	for _, walk := range forcedWalkItems(sent) {
		if walk.kind != "walk" {
			continue
		}
		walks++
		kind, _ := store.MeaningGraphKindOf(walk.graph)
		read, depth := "the check's", kind.OneProjectDepth
		if forcedWalkLeg(walk.sent) {
			read, depth = "its cross-project leg's", kind.L
		}
		arguments := forcedWalkArgs(walk.sent.args)
		search := ""
		for _, setting := range walk.settings {
			if setting.SQL == localSettingSQL && len(setting.Args) == 2 && setting.Args[0] == "hnsw.ef_search" {
				search = fmt.Sprint(setting.Args[1])
			}
		}
		if got := fmt.Sprint(arguments[len(arguments)-1]); got != strconv.Itoa(depth) || search != strconv.Itoa(min(depth, meaningWalkSearchTop)) {
			t.Errorf("%s walk of %s's %s slice hands up %s rows under hnsw.ef_search %s, want %d under %d", read, walk.project, walk.graph, got, search,
				depth, min(depth, meaningWalkSearchTop))
		}
	}
	if walks == 0 {
		t.Fatal("the check and its leg walked no slice, so their depths are not read")
	}
	_, searched := w.search(t, forcedWalkTarget("HOME"))
	if !slices.ContainsFunc(searched, func(statement forcedWalkSent) bool {
		return strings.Contains(statement.sql, "set transaction snapshot")
	}) {
		t.Fatal("control: the search of HOME opened no helper, so the count reads it on one backend whatever it counts")
	}
	explaintest.RequireControlFails(t, "the search of HOME", "whose queue opens its one helper", "the one-backend count", nil, func(tb testing.TB) {
		oneBackend(tb, "the search of HOME", searched, func(statement forcedWalkSent) bool {
			return item(statement) || binds(statement) || statement.sql == meaningVectorLocksSQL
		})
	})
}
