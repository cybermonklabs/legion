package api

import (
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// mergeWindowRepositoryNotServedRefusal is the 404 the tail read answers a repository the merge
// window does not serve in this process, the same NOT_FOUND on both versions.
var mergeWindowRepositoryNotServedRefusal = apicode.Refusal{Condition: apicode.MergeWindowRepositoryNotServed, Code: apicode.NotFound}

// getMergeWindowTail is GET /api/v1/merge-window/repos/{owner}/{name}/tail, and
// getMergeWindowTailV2 its /api/v2 successor GET /api/v2/repositories/{owner}/{repo}/merge-window-tail:
// each reads its repository from its own path and answers it through the one core both call
// (answerMergeWindowTail).
func (s *server) getMergeWindowTail(w http.ResponseWriter, r *http.Request) {
	s.answerMergeWindowTail(w, r, r.PathValue("owner"), r.PathValue("name"))
}

func (s *server) getMergeWindowTailV2(w http.ResponseWriter, r *http.Request) {
	s.answerMergeWindowTail(w, r, r.PathValue("owner"), r.PathValue("repo"))
}

// answerMergeWindowTail answers the one removal of the tail of owner/name's merge queue that comes
// when a queue cap first applies to it, the plan `envoy-dispatch merge-window-tail` prints, from
// the one read both make (delivery.ReadWindowTail) at the repository's effective cap from
// Deps.MergeWindowQueueCaps and the recorded base-branch required checks, and at Clock's now.
// The effective cap is 0 unless those checks require merge-window. owner/name is read in lower
// case. A plan that lists nothing is still a 200, its refused saying why. A repository the window
// does not serve in this process (Deps.MergeWindowRepos) is 404 NOT_FOUND, naming it, and reads
// nothing (mergeWindowRepositoryNotServedRefusal). It writes nothing.
func (s *server) answerMergeWindowTail(w http.ResponseWriter, r *http.Request, owner, name string) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	repo := strings.ToLower(owner + "/" + name)
	if !slices.Contains(s.deps.MergeWindowRepos, repo) {
		writeError(w, r, apicode.NotFound, repo+" is not a repository the merge window serves in this process")
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tail, err := delivery.ReadWindowTail(r.Context(), pool, repo, s.deps.MergeWindowQueueCaps, s.clock().Now())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, tail)
}

// mergeWindowTailDescription is the description of the tail read on both versions, its path's
// repository written as path: {owner}/{name} on /api/v1, {owner}/{repo} on /api/v2.
func mergeWindowTailDescription(path string) string {
	return "The one removal of the tail of a repository's merge queue that comes when a queue cap first " +
		"applies to it, the plan `envoy-dispatch merge-window-tail <owner/name>` prints: made from " +
		"one read of the merge window's facts, in one read-only transaction, at the repository's effective cap " +
		"from this process's setting (DISPATCH_MERGE_WINDOW_QUEUE_CAPS) and the recorded base-branch " +
		"required checks. " + path +
		" is read in lower case. It answers repo; queue_read_at, when the read of the merge queue the " +
		"plan was made from began, and github_read_at, when the last complete read of the repository " +
		"from GitHub began, each null where none is recorded; made_at, when the plan was made; " +
		"queue_entries, how many entries the recorded queue holds; queue_cap, the repository's effective " +
		"cap, 0 when no cap is configured or the recorded base-branch required checks do not include the " +
		"exact name `merge-window`; building, each entry whose merge group GitHub is building, front first; " +
		"and remove, each entry to take out of the queue, tail first, the order to dequeue them in. " +
		"Each entry carries its place in the queue (1 at the front), its pull request's number (0 for " +
		"an entry GitHub names no pull request for), head, group, state and against_held, whether it " +
		"was put in against a held verdict. A plan that lists nothing is still 200, with refused " +
		"saying why (no effective cap, GitHub not read within 15 minutes, the queue not read, an entry whose " +
		"state was not recorded, or a recorded order that is not GitHub's positions) and [] for both " +
		"lists; refused is \"\" where the plan lists. A repository the merge window does not serve in " +
		"this process is 404 NOT_FOUND, naming it. The read writes nothing and dequeues nothing, so " +
		"any authenticated caller may make it, a read-only token included: a role dequeues the " +
		"entries it lists, tail first, and reads each entry again before its dequeue, dequeues it " +
		"only while it is still QUEUED and behind every entry being built, and otherwise stops and " +
		"reads the plan again."
}
