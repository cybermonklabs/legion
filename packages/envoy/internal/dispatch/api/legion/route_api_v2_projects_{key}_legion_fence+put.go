package legion

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/ownerrule"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/projects/{key}/legion/fence", Caller: routing.Caller{Kind: routing.CallerFenceRaiser}, Versions: routing.OnlyV2,
		Internal: core.InternalAddress{Programs: []core.Program{core.LegionDaemon}, Pattern: "/projects/{key}/fence"},
		Sight:    routing.SightPath, OwnerRules: []ownerrule.Rule{legion.OwnerRaisesFence},
		Description: "Raise the Legion fence of the project its path names to the body's {epoch}, a whole number from 1 " +
			"(400 FENCE_INPUT otherwise): a new leader of the project's Legion daemon raises it to its own epoch before " +
			"its first write. Only that daemon raises it, with a credential that proves the session " +
			"legion-daemon:{key}, holds the legion-status scope and does not hold person; any other caller that the " +
			"outer layers let through is 403 FENCE_WRITER before its Idempotency-Key is looked up, and the fence stays. " +
			"An epoch at or below the fence " +
			"changes nothing and answers the fence at once. A higher epoch returns once every transaction of the " +
			"project that passed its check under an older epoch has committed or rolled back, and answers the fence " +
			"as it leaves it, {project, epoch, raised_at, raised_by}. 503 FENCE_BUSY with Retry-After: 1 where that " +
			"wait, or its wait for a server process's registration, passed 5 s, and 503 FENCE_NOT_CHECKED with Retry-After: 30, naming each process, while a server " +
			"process of a build that does not check the fence may still serve: neither changes the fence, and a " +
			"repeat under the same Idempotency-Key runs again. A raise of one project moves no other project's fence. " +
			"Every other write of the daemon, to an issue of its own project or of another one, and with its own token or " +
			"with one that the broker traded for another session's, carries " +
			"Legion-Epoch: <project>/<epoch>, which Dispatch compares with this fence before the write has any " +
			"effect and again before each of its transactions that wrote commits: 409 STALE_EPOCH below it, or with none once " +
			"it is above 0; 409 EPOCH_NOT_RAISED above it; 400 EPOCH_INPUT for one that does not parse or that names " +
			"another project.",
		Handler:     requestkit.Of((&Server{Server: s}).Server).PutLegionFence,
		GoingExempt: "the project's Legion daemon raises its own fence, which no agent's command does",
		Resource:    "fence", Kind: routing.KindSingleton,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: core.PutLegionFenceInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: requestkit.LegionFenceAnswer{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal,
			{Condition: apicode.FenceRaisedByAnother, Code: apicode.FenceWriter},
			{Condition: apicode.FenceEpochInvalid, Code: apicode.FenceInput},
			{Condition: apicode.FenceGateHeld, Code: apicode.FenceBusy},
			{Condition: apicode.FenceUncheckedBuildServes, Code: apicode.FenceNotChecked},
		},
	}
})
