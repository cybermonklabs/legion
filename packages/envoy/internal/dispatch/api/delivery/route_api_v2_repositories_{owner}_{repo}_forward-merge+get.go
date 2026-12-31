package delivery

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/repositories/{owner}/{repo}/forward-merge", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOpenOnlyForAPI,
		Read:  core.ReadNoHistoryNoted("The App reads GitHub and records its rate-limit observations, as the app-installation read does; the conflict worker writes no Dispatch data."),
		Description: "Read one approved from commit and new to commit against base, a branch resolved once through Dispatch's contents-read App token. " +
			"The merge window's conflict worker answers forward_merge_only, base_merges_only and the complete conflict_merges inventory. " +
			"base_merges_only is true when from is an ancestor of to and every commit from..to adds that base lacks is a two-parent merge of base, whatever tree it records; a commit beside a base commit the branch already holds counts only where it records the branch's own tree, so it hides no edit. forward_merge_only also requires each merge to re-merge cleanly to its recorded tree. " +
			"With a worker built before base_merges_only was added, base_merges_only is false. " +
			"read=false with reason means access, resolution or worker failure, including an older worker with no inventory; a valid false verdict is read=true. " +
			"from and to are whole commits of " + commitid.Words + ", whose clone the worker makes in that object format. " +
			"This read retries nothing and changes no approval or workflow state.",
		Handler:  (&Server{Server: s}).getForwardMerges,
		Resource: "forward-merge", Kind: core.KindSingletonForAPI,
		Query: forwardMergesQuery{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: forwardMergesResponse{}},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.RepositoryPathInvalidRefusal,
			{Condition: apicode.ForwardMergeQueryInvalid, Code: apicode.InvalidQuery}},
		RefusalForm: core.RefusalProblem,
	}
})
