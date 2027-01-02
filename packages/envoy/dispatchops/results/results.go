// Package results declares the recorded results of the checks of an issue's Verification document.
package results

import (
	"net/http"
	"slices"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/absent"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("results", routing.Policy{})

// Pages is how the list names its next page: the newest stored first, and two of one instant by id.
var Pages = resource.PagedBy(keyset.Order{Name: "created_at", Fixed: true, Columns: []keyset.Column{
	{SQL: "coalesce(check_results.recorded_at, check_results.created_at)", Type: keyset.Time, Descending: true},
	{SQL: "check_results.id", Type: keyset.UUID, Descending: true},
}})

var reads = routing.Read{
	Writes: routing.ReadWritesNothing,
	WriteNote: "With include=standing the read may ask GitHub for comparison facts, and stores what " +
		"GET /api/v2/issues/{key}/checks stores of them.",
	AsOf: routing.AsOfAnswers,
	AtACut: "At a cut the read holds the results stored by then, each with the retraction and the replacement recorded by " +
		"then, and with not_counted where the row of the result alone says that it counts for nothing. include=standing is 400 " + contracts.DispatchAsOfNotServed + " at a cut, because where a result stands is a read of the present.",
}

var formRefusals = []apicode.Refusal{
	{Condition: apicode.FormNotServedAtACut, Code: apicode.AsOfNotServed},
	{Condition: apicode.DocumentServiceDown, Code: apicode.DocServiceUnavailable},
	{Condition: apicode.DocumentNewerContent, Code: apicode.DocNewerContent},
	{Condition: apicode.DocumentHistoryUnloadable, Code: apicode.DocumentUnloadable},
	{Condition: apicode.DocumentOutsideSchema, Code: apicode.DocSchema},
}

// List is the results of the checks of one issue.
var List = routing.Declare(Operations, routing.Operation[ListInput, ListOutput]{
	Huma: huma.Operation{Method: http.MethodGet, Path: "/results", Description: "The stored results of the checks of an issue's Verification document, the newest stored first and then by id. " +
		"It lists the results recorded from any issue against those checks, less those that the caller " +
		"does not see: the results of an issue that is hidden from them, and a carried pass whose words they do not see in the pass that it was carried from. It holds the results of a check that the document no longer holds, which GET " +
		"/api/v2/issues/{key}/checks leaves out, and it does not hold a result that Dispatch derives from a CI run as it " +
		"reads (ci-run:<id>), which no record stores. An issue with no Verification document has no results. id is the key of a result: GET /api/v2/results/{id} reads it. " + rowText},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightFiltered, CrossProject: true, OnRequestPool: true, OwnerRules: []ownerrule.Rule{ownerrule.JudgesChecks},
		Read: reads, AbsentFields: []absent.Field{},
		Resource: "results", Kind: routing.KindCollection, Key: "{id}",
		List: resource.Bounds, Orders: Pages.Orders(),
		Refusals: slices.Concat(Pages.Refusals(), formRefusals, []apicode.Refusal{
			{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound},
		}),
	},
})

// Read is one result, as the list answers it.
var Read = routing.Declare(Operations, routing.Operation[ReadInput, ReadOutput]{
	Huma: huma.Operation{Method: http.MethodGet, Path: "/results/{id}", Description: "One stored result of a check, as GET /api/v2/results answers it. " + rowText +
		" 404 RESULT_NOT_FOUND is the answer for an id that no result has, and for a result that the caller does not see, or whose check they do not see."},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, OnRequestPool: true, OwnerRules: []ownerrule.Rule{ownerrule.JudgesChecks}, ProjectOf: routing.ProjectPathResult, IDs: &routing.IDRoute{Reason: "a check result id"},
		Read: reads, AbsentFields: []absent.Field{},
		Resource: "results", Kind: routing.KindItem, Key: "{id}",
		Refusals: slices.Concat(formRefusals, []apicode.Refusal{
			{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
			{Condition: apicode.ResultMissing, Code: apicode.ResultNotFound},
		}),
	},
})

const rowText = "supersession and superseded_by are left out where they would name a result that the caller does not see. " +
	"A caller that sends Dispatch-Trees: 1 is also given observed_tree, the tree that the observed text is shown as."

// ListInput is what a request for the list names.
type ListInput struct {
	routing.Chain
	resource.TokenPage
	Filters
	Form
}

// Filters are the results that the list keeps.
type Filters struct {
	Issue  string `query:"issue" required:"true" doc:"The issue whose Verification document holds the checks."`
	Check  string `query:"check" doc:"Keeps the results of one check, by its block id."`
	Commit string `query:"commit" doc:"Keeps the results at one commit: 40 lowercase hex characters, or 64 for a SHA-256 repository."`
}

// Form is how a request wants each result answered.
type Form struct {
	routing.PastTime
	Include []string `query:"include" enum:"standing" doc:"standing adds what the document, GitHub and the issue's workflow say now, by the rules of GET /api/v2/issues/{key}/checks: commit_stands, check_words_moved, not_counted where the result counts for nothing, and check_removed. It compares the results of this answer and no others. Without it the read asks GitHub nothing, and not_counted stands only in a read at a past time, where the row of the result alone decides it."`
	At      string   `query:"at" doc:"Goes with include=standing alone: the one commit, 40 lowercase hex characters or 64 for a SHA-256 repository, that each result is compared with, in place of the heads and the merges of the issue's pull requests."`
}

// Standing is whether the request includes where each result stands.
func (form Form) Standing() bool { return slices.Contains(form.Include, "standing") }

// ListOutput is the list's answer.
type ListOutput struct {
	Body dispatchwire.List[ListedResult]
}

// ReadInput is what a request for one result names.
type ReadInput struct {
	routing.Chain
	ID string `path:"id"`
	Form
}

// ReadOutput is the answer of one result.
type ReadOutput struct {
	Body ListedResult
}

// ListedResult is one stored result.
type ListedResult struct {
	displaymodel.CheckResult
	SupersededBy string `json:"superseded_by,omitempty" doc:"The newest later result that replaced this one and was not itself taken back."`
	CheckRemoved *bool  `json:"check_removed,omitempty" doc:"Given with include=standing: whether the Verification document no longer holds the check. Such a result has no standing, so the other members of it are left out."`
}

// TransformSchema leaves out currency, which an older address alone answers.
func (ListedResult) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	delete(schema.Properties, "currency")
	return schema
}
