package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/merge-window/repos/{owner}/{name}/tail",
	Caller:      core.CallerRule{Kind: core.CallerSignedInForAPI},
	OwnerRules:  []store.OwnerRule{store.OwnerReadsRepositoryReferences, store.OwnerReadsMergeReports},
	Sight:       core.SightOpenOnlyForAPI,
	Description: "The one removal of the tail of a repository's merge queue that comes when a queue cap first applies to it, the plan `envoy-dispatch merge-window-tail <owner/name>` prints: made from one read of the merge window's facts, in one read-only transaction, at the repository's effective cap from this process's setting (DISPATCH_MERGE_WINDOW_QUEUE_CAPS) and the recorded base-branch required checks. {owner}/{name} is read in lower case. It answers repo; queue_read_at, when the read of the merge queue the plan was made from began, and github_read_at, when the last complete read of the repository from GitHub began, each null where none is recorded; made_at, when the plan was made; queue_entries, how many entries the recorded queue holds; queue_cap, the repository's effective cap, 0 when no cap is configured or the recorded base-branch required checks do not include the exact name `merge-window`; building, each entry whose merge group GitHub is building, front first; and remove, each entry to take out of the queue, tail first, the order to dequeue them in. Each entry carries its place in the queue (1 at the front), its pull request's number (0 for an entry GitHub names no pull request for), head, group, state and against_held, whether it was put in against a held verdict. A plan that lists nothing is still 200, with refused saying why (no effective cap, GitHub not read within 15 minutes, the queue not read, an entry whose state was not recorded, or a recorded order that is not GitHub's positions) and [] for both lists; refused is \"\" where the plan lists. A repository hidden from the caller answers as one the merge window does not serve in this process: 404 NOT_FOUND, naming it. The plan is computed from the whole recorded queue. If that queue lists a pull request the caller cannot read, the answer is the existing queue-never-read answer, with no queue count or read time. Limited members are refused. The read writes nothing and dequeues nothing; an admitted read-only token may make it. A role dequeues the entries it lists, tail first, and reads each entry again before its dequeue, dequeues it only while it is still QUEUED and behind every entry being built, and otherwise stops and reads the plan again.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).getMergeWindowTail(arg0, arg1)
	},
	Read:  core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
	Shape: core.RouteShape{Status: http.StatusOK, Response: delivery.WindowTail{}},
})
