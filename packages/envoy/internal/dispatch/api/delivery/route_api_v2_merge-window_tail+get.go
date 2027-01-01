package delivery

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/merge-window/tail", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:    core.SightOpenOnlyForAPI,
		Resource: "tail", Kind: core.KindReportForAPI, Read: core.ReadNoHistory,
		Description: "The one removal of the tail of the merge queue of repo (owner/name, read in lower case) that comes when a queue cap first applies to it, " +
			"the plan `envoy-dispatch merge-window-tail <owner/name>` prints: made from one read of the merge window's facts, in one read-only transaction, " +
			"at the repository's effective cap from this process's setting (DISPATCH_MERGE_WINDOW_QUEUE_CAPS) and the recorded base-branch required checks. " +
			"It answers repo; queue_read_at, when the read of the merge queue the plan was made from began, " +
			"and github_read_at, when the last complete read of the repository from GitHub began, each null where none is recorded; " +
			"made_at, when the plan was made; queue_entries, how many entries the recorded queue holds; " +
			"queue_cap, the repository's effective cap, 0 when no cap is configured or the recorded base-branch required checks do not include the exact name `merge-window`; " +
			"building, each entry whose merge group GitHub is building, front first; " +
			"and remove, each entry to take out of the queue, tail first, the order to dequeue them in. " +
			"Each entry carries its place in the queue (1 at the front), its pull request's number (0 for an entry GitHub names no pull request for), " +
			"head, group, state and against_held, whether it was put in against a held verdict. " +
			"A plan that lists nothing is still 200, with refused saying why (no effective cap, GitHub not read within 15 minutes, the queue not read, " +
			"an entry whose state was not recorded, or a recorded order that is not GitHub's positions) and [] for both lists; refused is \"\" where the plan lists. " +
			"A repo that is not owner/name returns 400 INVALID_REPOSITORY. " +
			"A repository the merge window does not serve in this process returns 404 NOT_FOUND, naming it. " +
			"The read writes nothing and dequeues nothing, so any authenticated caller may make it, a read-only token included: " +
			"a role dequeues the entries it lists, tail first, and reads each entry again before its dequeue, " +
			"dequeues it only while it is still QUEUED and behind every entry being built, and otherwise stops and reads the plan again.",
		Handler: (&Server{Server: s}).getMergeWindowTailV2,
		Query:   mergeWindowTailQuery{},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: delivery.WindowTail{},
			NoETag: "Its made_at is the clock (writeMergeWindowTail).",
		},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.RepositoryPathInvalidRefusal,
			{Condition: apicode.MergeBotRepositoryUnserved, Code: apicode.NotFound},
		},
		RefusalForm: core.RefusalProblem,
	}
})
