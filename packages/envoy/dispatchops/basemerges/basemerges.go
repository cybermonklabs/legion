// Package basemerges declares the read that tells a role whether only merges of the base came after each record that
// the merge of an issue's pull requests rests on.
package basemerges

import (
	"net/http"
	"slices"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Operations is the module's set.
var Operations = routing.NewSet("base-merges", routing.Policy{})

// Paging finds the pages of the list. Go sorts the rows, so the columns have no SQL: they are the repository and the
// number of the pull request, the kind of the record, and the attempt or the review.
var Paging = resource.PagedBy(keyset.Order{
	Name: "pull_request", Fixed: true,
	Columns: []keyset.Column{{Type: keyset.Text}, {Type: keyset.Integer}, {Type: keyset.Text}, {Type: keyset.Text}},
})

// Asking is how long a read waits for GitHub and the conflict worker. The records that it has no answer for by then are
// unknown.
const Asking = 5 * time.Minute

var List = routing.Declare(Operations, routing.Operation[ListInput, ListAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/issues/{key}/base-merges",
		Description: "For each record of the issue's open and merged pull requests, whether only merges of the base came after it. " +
			"The records are each standing pass of a task that attests work, the architect's acceptance, and each approval on GitHub that Dispatch holds. " +
			"The conflict worker compares the commits of the page after Dispatch read the records, which can take minutes. " +
			"A merged pull request's base holds all its commits, so a record of an earlier commit is unknown there. " +
			"The gate alone decides whether a pull request may merge.",
	},
	Policy: routing.Policy{
		Versions: routing.OnlyInternal,
		Internal: routing.InternalAddress{Programs: []routing.Program{routing.LegionTool}},
		Resource: "base-merges", Kind: routing.KindCollection,
		Caller: routing.Caller{Kind: routing.CallerSignedIn},
		Sight:  routing.SightPath, OnRequestPool: true,
		OwnerRules: []ownerrule.Rule{store.OwnerReadsBaseMergeRecords},
		Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory,
			WriteNote: "The App reads GitHub and records its rate-limit observations; the conflict worker writes no Dispatch data."},
		Deadline: Asking + 10*time.Second,
		List:     resource.Bounds, OwnPage: resource.OwnPage,
		NoCommand: "program-only:base-merges",
		Refusals: slices.Concat(resource.ListRefusals, Paging.Refusals(), []apicode.Refusal{
			{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound},
			{Condition: apicode.SelectedPlanVersionMissing, Code: apicode.NotFound},
			{Condition: apicode.SelectedPlanMalformed, Code: apicode.InvalidMarkdown},
		}),
	},
})

type ListInput struct {
	routing.Chain
	resource.TokenPage
	Key string `path:"key"`
}

type ListAnswer struct {
	Body dispatchwire.List[BaseMergeRecord]
}

// BaseMergeRecord says what came after the commit that one record of a pull request holds for. The record
// is a pass of a task that attests work, the architect's acceptance, or an approval on GitHub.
type BaseMergeRecord struct {
	Record       string               `json:"record" enum:"attestation,acceptance,approval"`
	Task         string               `json:"task,omitempty" doc:"The task that passed. An approval has none."`
	Attempt      string               `json:"attempt,omitempty" doc:"The attempt of the task that passed. An approval has none."`
	Review       *BaseMergeReview     `json:"review,omitempty" doc:"The review on GitHub. Only an approval has one."`
	PullRequest  BaseMergePullRequest `json:"pull_request"`
	Base         string               `json:"base" doc:"The branch that the pull request merges into."`
	Commit       string               `json:"commit" doc:"The commit that the record holds for."`
	Head         string               `json:"head" doc:"The head of the pull request that later_commits is about. Rely on the entry only while the pull request has this head."`
	LaterCommits string               `json:"later_commits" enum:"none,base_merges_only,others,unknown" doc:"What the head has after the commit: none is no commit, base_merges_only is merges of the base alone, and others is any other commit, or a head that does not contain the commit, as after a rebase. unknown has a reason, and is none of the other three."`
	Reason       string               `json:"reason,omitempty" doc:"Why later_commits is unknown."`
}

// BaseMergeReview names an approval on GitHub.
type BaseMergeReview struct {
	ID       int64  `json:"id"`
	Reviewer string `json:"reviewer"`
}

// BaseMergePullRequest names the pull request of a record.
type BaseMergePullRequest struct {
	Repository string `json:"repository"`
	Number     int    `json:"number"`
}
