package issues

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPatch, Pattern: "/priorities/{id}", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Description: fmt.Sprintf("Write one priority's title, description or owner, and move its order, "+
			"a bearer naming its session in actor: each field named is "+
			"written and each left out is left alone. rank is the priority this one lands above and "+
			"the one it lands below; a rank naming neither, a neighbour that is this priority, one no live "+
			"priority carries, and a before and an after where after does not stand above before in the order are "+
			"each 400 RANK_INPUT. A title with nothing in it or over %[1]d characters and a body "+
			"naming nothing to write are 400 PRIORITY_INPUT. expected is, for the title and the description this "+
			"same write writes, each the value the writer's edit of it started from, or a list of the values the "+
			"write may go over (the one the edit started from and the writer's own earlier writes of it that may have "+
			"landed unseen); owner and rank take none. An expected naming an attribute the write does not write, a "+
			"list naming no value, and a value that is neither a string nor a list of strings are 400 PRIORITY_INPUT. "+
			"One none of whose values is the value the priority stores now (the title compared with the stored title exactly, "+
			"which is stored trimmed, so a writer sends the title it read; the description exactly) is 409 "+
			"PRIORITY_CHANGED, whose message names each attribute that differs and its value now, quoted and cut "+
			"past %[2]d characters with a trailing …; that write writes nothing and appends no priority.updated. The "+
			"compare and the write are one transaction holding the priority's row, so a write naming expected waits "+
			"for any other write of the priority in flight and compares against what that one wrote. A body with no "+
			"expected writes over whatever is stored. Answers the priority and appends priority.updated. A "+
			"credential scoped to one project is refused. 404 PRIORITY_NOT_FOUND for an id no priority carries, or "+
			"one whose priority is gone.", contracts.IssueTitleMax, priorityChangedQuoteMax),
		Handler:  (&Server{Server: s}).patchPriorityV2,
		Resource: "priorities", Kind: routing.KindItem, Key: "{id}",
		Body:        routing.RequestBody{Kind: routing.BodyJSON, Type: patchPriorityInput{}},
		Going:       goingapi.Declared{People: []string{"owner"}, Row: "Change", Example: "rename the search priority to fast search"},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: displaymodel.Priority{}},
		Scope:       routing.ScopeDeployment,
		IDs:         &routing.IDRoute{Reason: "a priority id, a slug of its own and no uuid at all"},
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, priorityMissingRefusal, priorityInputRefusal, RankInvalidRefusal, priorityWrittenRefusal},
		RefusalForm: routing.RefusalProblem,
	}
})
