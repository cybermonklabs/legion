// Package deployment declares what Dispatch's own programs ask of the deployment itself: which server
// processes run, and the page's way to the RUM intake. Package platform of internal/dispatch/api holds
// the handlers (DeploymentOperations).
package deployment

import (
	"fmt"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("deployment", routing.Policy{Versions: routing.OnlyInternal})

// ProcessesPaging is the order of the server processes, the earliest started first. Go sorts the list.
var ProcessesPaging = resource.PagedBy(keyset.Order{Name: "started_at", Fixed: true, Columns: []keyset.Column{
	{Type: keyset.Time}, {Type: keyset.Text},
}})

// Processes is the list of the server processes that run.
var Processes = routing.Declare(Operations, routing.Operation[ProcessesInput, ProcessesAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/server-processes",
		Description: "The server processes of this deployment that run, the earliest started first. Each process writes itself to a registry before it serves, and a " +
			"heartbeat keeps it there. A process that stopped leaves the list once its last heartbeat is older than the registry's live window. " +
			"The web page offers a reload only where every process that serves a dashboard serves one build and it is not the page's own. While two builds run, as they do " +
			"during a deploy, each page keeps the build that it has.",
	},
	Policy: routing.Policy{
		Caller:   routing.Caller{Kind: routing.CallerSignedIn},
		Sight:    routing.SightDeployment,
		Programs: []routing.Program{routing.WebPage, routing.AnyProgram},
		Read:     routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		Resource: "server-processes",
		Kind:     routing.KindCollection,
		List:     resource.Bounds,
		Orders:   ProcessesPaging.Orders(),
		Refusals: ProcessesPaging.Refusals(),
	},
})

// RUMBatchLimit is the largest batch that the forward takes: what the browser's RUM library puts in one.
var RUMBatchLimit = routing.BodyLimit{
	Bytes: maxRUMBatchBytes, Code: apicode.RequestTooLarge, Message: fmt.Sprintf("RUM request body exceeds %d bytes", maxRUMBatchBytes),
}

const maxRUMBatchBytes = 3*(256+16)*1024 + 49

// ForwardRUM is the page's way to the RUM intake. Its module reads the request, since the batch is the
// library's own and goes on unread.
var ForwardRUM = routing.Declare(Operations, routing.Operation[ForwardRUMInput, ForwardRUMAnswer]{
	Huma: huma.Operation{
		Method:        http.MethodPost,
		Path:          "/rum/forward",
		DefaultStatus: http.StatusAccepted,
		Description: "Forwards a signed-in browser's RUM batch to the configured RUM intake, with the request's Content-Type. The answer has the intake's own status and no body, " +
			"also where the intake answers with a redirect, which Dispatch does not follow. Only a person's browser sign-in may call it: a token is answered as no caller is. " +
			"A batch that is sent again is forwarded again.",
		RequestBody: &huma.RequestBody{
			Description: "The batch as the library wrote it. Dispatch sends it on unread, with the request's Content-Type.",
			Content:     map[string]*huma.MediaType{"*/*": {}},
		},
	},
	Policy: routing.Policy{
		Caller:            routing.Caller{Kind: routing.CallerPageSignIn},
		Sight:             routing.SightDeployment,
		Programs:          []routing.Program{routing.WebPage},
		Undecoded:         true,
		Scope:             routing.ScopeNoWrite,
		NoRequestKey:      true,
		NoWriteRecipients: true,
		NoSession:         true,
		Resource:          "rum",
		Kind:              routing.KindComputation,
		NoCommand:         "program-only:web-page",
		BodyLimit:         RUMBatchLimit,
		Refusals: []apicode.Refusal{
			{Condition: apicode.RUMIntakeUnnamed, Code: apicode.RUMDisabled},
			{Condition: apicode.RUMTargetInvalid, Code: apicode.InvalidQuery},
			{Condition: apicode.BodyTooLarge, Code: apicode.RequestTooLarge},
			{Condition: apicode.RUMBatchUnreadable, Code: apicode.RequestBodyUnreadable},
			{Condition: apicode.RUMBatchFoundNoRoom, Code: apicode.RequestBodiesBusy},
			{Condition: apicode.RUMBatchRefused, Code: apicode.RUMIntakeRefused},
			{Condition: apicode.RUMIntakeUnreached, Code: apicode.RUMIntakeUnavailable},
		},
	},
	Answers: routing.AnswerForm{PassedOn: map[string]string{
		"2XX": "The intake took the batch. The answer has the intake's own status and no body.",
		"3XX": "The intake answered with a redirect. The answer has the intake's own status, no Location and no body. Dispatch does not follow it.",
	}},
})

type ProcessesInput struct {
	routing.Chain
	resource.TokenPage
}

type ProcessesAnswer struct {
	Body dispatchwire.List[RunningProcess]
}

// RunningProcess is one server process of the deployment.
type RunningProcess struct {
	ID             string `json:"id" doc:"The process's own id."`
	Commit         string `json:"commit" doc:"The commit that its binary was stamped with, and empty for an unstamped build."`
	DashboardEntry string `json:"dashboard_entry" doc:"The entry chunk (/assets/index-*.js) of the dashboard build that it serves, and empty where it serves none."`
}

type ForwardRUMInput struct {
	routing.Chain
	Forward string `query:"ddforward" required:"true" doc:"The path and the query that the browser's RUM library sends to its intake: /api/v2/rum with the library's own keys, with no origin and no fragment."`
}

type ForwardRUMAnswer struct{ Status int }
