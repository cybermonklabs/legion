package api

import (
	"context"
	"fmt"
	"net/http"
)

// blockIndexPasser is the document service's pass of its block-index loop on request
// (docs.Service.RunBlockIndexPassNow). It is reached by assertion rather than through docs.API, as
// documentTestHooks is, so the API every handler and test double implements carries no test hook.
type blockIndexPasser interface {
	RunBlockIndexPassNow(ctx context.Context) error
}

// runBlockIndexPass is POST /api/v1/artifacts/_test/block-index-pass and POST
// /api/v2/_test/artifacts/block-index-pass: it makes every process's block-index loop run one
// reconciliation pass now, and answers once each process has run one that began after the call
// (runTestHookEverywhere), or 504 TEST_HOOK_TIMEOUT after testHookTimeout. Test-only: mounted by
// routes() only when Deps.TestHooksEnabled is set, so a browser seed that wrote what the block index
// owes (packages/dispatch/e2e/scale-seed.ts), and the corpus snapshot's wait for a quiet server
// (awaitQuiet in packages/dispatch/e2e/corpus-snapshot.ts), read the index as a pass leaves it,
// rather than waiting up to docs.BlockIndexReconcileInterval for the loop's own tick.
//
// Every process runs one, as every test hook acts on every process serving the database
// (test_hooks_fanout.go): each process's loop keeps state of its own from tick to tick - the
// keyset cursors its reads start from and the documents its ticks found live ahead - so a pass of
// one process says nothing of where another's loop stands, and a suite routes the call to
// whichever process it likes. A process whose woken tick the lease refused asks again until a pass
// of its own runs (docs.Service.RunBlockIndexPassNow), since the pass holding the lease may have
// begun before the call. Each pass is that process's loop's own next tick, woken, so no process
// runs one beside its own loop's pass, and the lease keeps any two processes' passes apart.
func (s *server) runBlockIndexPass(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	s.runTestHookEverywhere(w, r, testHookCall{Hook: hookBlockIndexPass})
}

// passBlockIndex is runBlockIndexPass's action on this process (runTestHook): 200 once a pass of
// this process's block-index loop that began after it has run; 404 TEST_HOOKS_OFF where the
// document service has no such pass, as the document test hooks answer where it has no test hooks;
// 504 TEST_HOOK_TIMEOUT where ctx, the hook's own bound, ended first; and 500 TEST_HOOK_FAILED
// where the process runs no block-index loop.
func (s *server) passBlockIndex(ctx context.Context) (int, []byte) {
	passer, ok := s.deps.Docs.(blockIndexPasser)
	if !ok {
		return testHookFailure(http.StatusNotFound, "TEST_HOOKS_OFF", "the document service runs no block-index pass on request")
	}
	err := passer.RunBlockIndexPassNow(ctx)
	switch {
	case err == nil:
		return http.StatusOK, nil
	case ctx.Err() != nil:
		return testHookFailure(http.StatusGatewayTimeout, "TEST_HOOK_TIMEOUT",
			fmt.Sprintf("no pass of this process's block-index loop ran within %v", testHookTimeout))
	default:
		return testHookFailure(http.StatusInternalServerError, "TEST_HOOK_FAILED", err.Error())
	}
}
