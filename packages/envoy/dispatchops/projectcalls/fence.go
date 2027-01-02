package projectcalls

import (
	"net/http"
	"strconv"

	"github.com/danielgtaylor/huma/v2"

	wire "github.com/sjawhar/envoy/dispatchwire/legion"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// RaiseFence raises the Legion fence of the project.
var RaiseFence = routing.Declare(Operations, routing.Operation[FenceInput, FenceAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPut,
		Path:   "/projects/{key}/fence",
		Description: "Raise the Legion fence of the project to the epoch of the body: a new leader of the project's Legion daemon raises it to its own epoch before its first write. " +
			"Only that daemon raises it, with a credential that proves the session legion-daemon:{key}, holds the legion-status scope and does not hold person. " +
			"An epoch at or below the fence changes nothing and answers the fence at once. " +
			"A higher epoch returns once every transaction of the project that passed its check under an older epoch has committed or rolled back, and answers the fence as it leaves it. " +
			"503 FENCE_BUSY with Retry-After: 1 is a wait over 5 s for such a transaction or for a server process's registration, and " +
			"503 FENCE_NOT_CHECKED with Retry-After: 30 names each server process of a build that does not check the fence and may still serve. " +
			"Neither changes the fence, and a repeat under the same Idempotency-Key runs again. A raise of one project moves no other project's fence. " +
			"Every other write of the daemon, to an issue of its own project or of another one, and with its own token or with one that the broker traded for another session's, carries " +
			"Legion-Epoch: <project>/<epoch>, which Dispatch compares with this fence before the write has any effect and again before each of its transactions that wrote commits: " +
			"409 STALE_EPOCH below it, or with none once it is above 0; 409 EPOCH_NOT_RAISED above it; 400 EPOCH_INPUT for one that does not parse or that names another project.",
	},
	Policy: routing.Policy{
		Resource: "fence", Kind: routing.KindSingleton, Internal: calledBy(routing.LegionDaemon),
		SharedKeysOf: "PUT /api/v2/projects/{key}/legion/fence",
		Caller:       routing.Caller{Kind: routing.CallerFenceRaiser},
		Sight:        routing.SightPath, FullMembersOnly: true,
		OwnerRules: []ownerrule.Rule{legion.OwnerRaisesFence},
		Scope:      routing.ScopeProject, ProjectOf: routing.ProjectPathProject,
		GoingExempt: "the project's Legion daemon raises its own fence, which no agent's command does",
		Refusals: []apicode.Refusal{
			undeclaredKey,
			{Condition: apicode.FenceRaisedByAnother, Code: apicode.FenceWriter},
			{Condition: apicode.FenceEpochInvalid, Code: apicode.FenceInput},
			{Condition: apicode.FenceGateHeld, Code: apicode.FenceBusy},
			{Condition: apicode.FenceUncheckedBuildServes, Code: apicode.FenceNotChecked},
		},
	},
})

type FenceInput struct {
	routing.Chain
	Key  string `path:"key"`
	Body PutLegionFenceInput
}

type FenceAnswer struct{ Body wire.LegionFenceAnswer }

type PutLegionFenceInput struct {
	Epoch FenceEpoch `json:"epoch" required:"true"`
}

// FenceEpoch is a whole number from 1, and 0 for any other value, which the fence's gate refuses.
type FenceEpoch int64

func (epoch *FenceEpoch) UnmarshalJSON(data []byte) error {
	value, err := strconv.ParseInt(string(data), 10, 64)
	if err != nil || value < 1 {
		value = 0
	}
	*epoch = FenceEpoch(value)
	return nil
}

func (FenceEpoch) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: huma.TypeInteger, Minimum: new(1.0)}
}

// JSONSchemaBytes states the epoch for the document of the address that the server's decoder reads.
func (epoch FenceEpoch) JSONSchemaBytes() ([]byte, error) { return epoch.Schema(nil).MarshalJSON() }

func (FenceEpoch) InlineJSONSchema() {}
