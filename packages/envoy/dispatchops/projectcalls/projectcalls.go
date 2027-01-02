// Package projectcalls declares the calls about one project that only Legion's own programs make.
package projectcalls

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/dispatchwire/legion"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Operations is the module's set.
var Operations = routing.NewSet("projectcalls", routing.Policy{Versions: routing.OnlyInternal})

func calledBy(programs ...routing.Program) routing.InternalAddress {
	return routing.InternalAddress{Programs: programs}
}

var noHistory = routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory}

var (
	undeclaredKey         = apicode.Refusal{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown}
	valueInvalid          = apicode.Refusal{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput}
	projectMissing        = apicode.Refusal{Condition: apicode.ProjectMissing, Code: apicode.ProjectNotFound}
	reportCallerWrong     = apicode.Refusal{Condition: apicode.RunReportCallerWrong, Code: apicode.RunReportForbidden}
	reportCallerUnproven  = apicode.Refusal{Condition: apicode.RunReportCallerProvesNoSession, Code: apicode.ActorKind}
	projectNotCovered     = apicode.Refusal{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope}
	admissionBlockMissing = apicode.Refusal{Condition: apicode.AdmissionBlockMissing, Code: apicode.AdmissionBlockNotFound}
)

var Work = routing.Declare(Operations, routing.Operation[ProjectInput, WorkAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/projects/{key}/work",
		Description: "The order in which the issues of the project start, read from one snapshot and answered whole, with no pages. " +
			"keys names the issues whose status is not done, triage, icebox or backlog, and revision is the project's delivery-rank revision. " +
			issues.DeliveryRankRule + " Where a cycle or too many dependencies leave no order that Dispatch can read, unread says why and keys is left out. " +
			"ranks then holds each issue that is not done: order lists them as they start, each with its rank, 1 the highest, and of two at one rank the one that has started comes first. " +
			"ranks.unread names every other one and why Dispatch did not read its rank: Dispatch reads a refused list again in halves, and after a fixed number of reads it leaves the issues of each half that is still refused unread, with the refusal of that half.",
	},
	Policy: routing.Policy{
		Resource: "work", Kind: routing.KindSingleton, Internal: calledBy(routing.LegionDaemon),
		Caller: routing.Caller{Kind: routing.CallerSignedIn},
		Sight:  routing.SightPath, FullMembersOnly: true,
		OwnerRules: []ownerrule.Rule{store.OwnerReadsProjectRankOrder},
		Read:       noHistory,
		Refusals:   []apicode.Refusal{undeclaredKey, valueInvalid, projectMissing},
	},
})

var HeldTasks = routing.Declare(Operations, routing.Operation[ProjectInput, HeldTasksAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/projects/{key}/held-tasks",
		Description: "The tasks of other projects' issues that the project's teams hold, for the project's proven daemon, answered whole with no pages. " +
			"A task whose release is still closing counts as held. The answer covers the source projects that the daemon's credential can read.",
	},
	Policy: routing.Policy{
		Resource: "held-tasks", Kind: routing.KindSingleton, Internal: calledBy(routing.LegionDaemon),
		Caller: routing.Caller{Kind: routing.CallerReportDaemon},
		Sight:  routing.SightPath, FullMembersOnly: true,
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject,
		Read:     noHistory,
		Refusals: []apicode.Refusal{undeclaredKey, valueInvalid, projectMissing, reportCallerWrong, reportCallerUnproven},
	},
})

var AdmissionBlock = routing.Declare(Operations, routing.Operation[ProjectInput, AdmissionBlockAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/projects/{key}/admission-block",
		Description: "The newest admission block that Dispatch stored of the project's Legion daemon: which issues run, which wait and what holds each, " +
			"with the daemon's rank where the daemon sent one. A project with no block is 404 ADMISSION_BLOCK_NOT_FOUND.",
	},
	Policy: routing.Policy{
		Resource: "admission-block", Kind: routing.KindSingleton, Internal: calledBy(routing.RankReaders),
		Caller: routing.Caller{Kind: routing.CallerUnscoped},
		Sight:  routing.SightPath, FullMembersOnly: true,
		Read:     noHistory,
		Refusals: []apicode.Refusal{undeclaredKey, valueInvalid, projectMissing, projectNotCovered, admissionBlockMissing},
	},
})

type ProjectInput struct {
	routing.Chain
	Key string `path:"key"`
}

type WorkAnswer struct{ Body issues.ProjectWork }

type HeldTasksAnswer struct{ Body report.HeldTasks }

type AdmissionBlockAnswer struct{ Body legion.ProjectAdmissionBlock }
