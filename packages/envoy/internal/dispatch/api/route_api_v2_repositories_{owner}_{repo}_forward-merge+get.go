package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/repositories/{owner}/{repo}/forward-merge", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:      core.SightOpenOnlyForAPI,
		OwnerRules: []store.OwnerRule{store.OwnerReadsRepositoryReferences},
		Read:       core.ReadNoHistoryNoted("The App reads GitHub and records its rate-limit observations, as the app-installation read does; the conflict worker writes no Dispatch data."),
		Description: "Read one approved from commit and new to commit against base, a branch resolved once through Dispatch's contents-read App token. " +
			"The merge window's conflict worker answers forward_merge_only, base_merges_only and the complete conflict_merges inventory. " +
			"base_merges_only is true when from is an ancestor of to and every commit from..to adds that base lacks is a two-parent merge of base, whatever tree it records; a commit beside a base commit the branch already holds counts only where it records the branch's own tree, so it hides no edit. forward_merge_only also requires each merge to re-merge cleanly to its recorded tree. " +
			"With a worker built before base_merges_only was added, base_merges_only is false. " +
			"read=false with reason means access, resolution or worker failure, including an older worker with no inventory; a valid false verdict is read=true. " +
			"A repository that only projects the caller does not see name answers read=false exactly as one the App is not installed on. " +
			"A from or to commit of a pull request the caller may not see answers as a commit the repository lacks, and a base that is such a pull request's branch as a branch it lacks, unless it is the default branch. " +
			"from and to are whole commits of 40 hex digits, or 64 for a SHA-256 repository, whose clone the worker makes in that object format. " +
			"This read changes no approval or workflow state.",
		Handler:  (&server{Server: s}).getForwardMerges,
		Resource: "forward-merge", Kind: core.KindSingletonForAPI,
		Query: forwardMergesQuery{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: forwardMergesResponse{}},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.RepositoryPathInvalidRefusal,
			{Condition: apicode.ForwardMergeQueryInvalid, Code: apicode.InvalidQuery}},
	}
})
