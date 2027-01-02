// Package issuechanges declares the lists of a day's changes of issues that Dispatch answers to Legion's own
// programs. Package legion of internal/dispatch/api holds the handlers (IssueChangeOperations).
package issuechanges

import (
	"net/http"
	"slices"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	wire "github.com/sjawhar/envoy/dispatchwire/issuechanges"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("issue-changes", routing.Policy{Versions: routing.OnlyInternal, Kind: routing.KindCollection})

// DesignGateChanges says what the changes of design-gate records are, at each address that answers them.
const DesignGateChanges = "The changes of issues' design-gate records in a UTC day, oldest first by changed_at and then id: " +
	"each change's id, its issue and when it changed. An issue's record is its design gates and its publication's " +
	"open; a write that leaves the record as it was, a republish, is no change. The changes of an issue whose " +
	"project the caller does not see are left out."

// DesignGatePaging pages a day's changes of design-gate records.
var DesignGatePaging = resource.PagedBy(keyset.Order{Name: "day", Fixed: true, Columns: []keyset.Column{
	{SQL: "c.changed_at", Type: keyset.Time}, {SQL: "c.id", Type: keyset.Integer},
}})

var DesignGates = routing.Declare(Operations, routing.Operation[DayInput, DesignGatesAnswer]{
	Huma: huma.Operation{
		Method:      http.MethodGet,
		Path:        "/design-gate-changes",
		Description: DesignGateChanges + " " + dayRefused,
	},
	Policy: changeList("design-gate-changes", DesignGatePaging, apicode.DesignGateChangesDayInvalid),
})

type DesignGatesAnswer struct {
	Body dispatchwire.List[wire.DesignGateChangeV2]
}

// WorkflowChanges says what the writes of plans and of acceptance runs are, at each address that answers them.
const WorkflowChanges = "The writes of issues' plans and of runs of their acceptance steps in a UTC day, oldest first by the " +
	"time of the write, then by kind and node: each write's workflow node (the plan's or the run's id), kind " +
	"(plan or acceptance), issue, and changed_at, the time Dispatch stamped the write with. A node written twice " +
	"that day, such as a run's start and its end, answers one row for each write. A run of any other role is " +
	"left out, and so are the writes of an issue whose project the caller does not see and a run that an agent of " +
	"such a project recorded. A listed write appends no event of the issue, so this read is where its time is read."

// WorkflowPaging pages a day's writes of plans and of acceptance runs.
var WorkflowPaging = resource.PagedBy(keyset.Order{Name: "day", Fixed: true, Columns: []keyset.Column{
	{SQL: "changed_at", Type: keyset.Time}, {SQL: "kind", Type: keyset.Text}, {SQL: "node", Type: keyset.Text},
}})

var Workflow = routing.Declare(Operations, routing.Operation[DayInput, WorkflowAnswer]{
	Huma: huma.Operation{
		Method:      http.MethodGet,
		Path:        "/workflow-changes",
		Description: WorkflowChanges + " " + dayRefused,
	},
	Policy: changeList("workflow-changes", WorkflowPaging, apicode.WorkflowChangesDayInvalid),
})

type WorkflowAnswer struct {
	Body dispatchwire.List[wire.WorkflowChangeV2]
}

type DayInput struct {
	routing.Chain
	resource.TokenPage
	Day string `query:"day" required:"true" doc:"A UTC date, as YYYY-MM-DD."`
}

const dayRefused = "A day that is not a date returns 400 INVALID_QUERY, and a request without day, or with two, 400 INVALID_INPUT."

func changeList(name string, paging resource.Paging, dayInvalid apicode.Condition) routing.Policy {
	return routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightFiltered, OnRequestPool: true,
		Read:     routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		Programs: []routing.Program{routing.MergeBotCheck},
		Resource: name, Key: "{id}", List: resource.Bounds, Orders: paging.Orders(),
		Refusals: slices.Concat(resource.ListRefusals, paging.Refusals(), []apicode.Refusal{
			{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput}, {Condition: dayInvalid, Code: apicode.InvalidQuery},
		}),
	}
}
