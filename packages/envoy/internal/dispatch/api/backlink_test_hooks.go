package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// The test hooks of the issue's backlink count kept in the background: mounted by routes() only
// when Deps.TestHooksEnabled is set, for the checks that time a write beside a held count and a
// write that appends no event, for the browser cases of a page whose issue the fill has not
// reached or whose count trails its live one, for the one of a count that commits between the
// relay's LISTEN and its scan, for a sweep after the one at the process's start, and for a check
// that reads a count once every write before it is counted. Each acts on the process its call
// lands on.

// backlinkClaimHoldInput is the body of POST /api/v1/_test/backlink-claim-hold and of POST
// /api/v2/_test/backlink-claim-hold.
type backlinkClaimHoldInput struct {
	Issue string `json:"issue" required:"true"`
}

// holdBacklinkCount is POST /api/v1/_test/backlink-claim-hold: it arms the hold of this process's
// next count of the issue (refs.HoldBacklinkCount), marks the issue so the process's mark loop
// counts it next, and answers 204 once that count stands at the hold, holding the issue's claim row
// and its part rows in its open transaction, so a second connection's `for update nowait` of either
// fails until DELETE of the same path lets it go. The mark alone changes no part, so the count it
// holds is usually one that finds the part set stored: that count writes no part row and sends no
// notice, and holds the part rows by a lock it takes for the hold; a count that changed a part
// holds them by its writes, and notifies at its commit. A request that ends before the count stands
// there disarms the hold.
func (s *server) holdBacklinkCount(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	var input backlinkClaimHoldInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.Issue == "" {
		writeError(w, r, apicode.InvalidJSON, "issue names the issue whose count the hook holds")
		return
	}
	hold, err := refs.HoldBacklinkCount(input.Issue)
	if errors.Is(err, refs.ErrBacklinkCountHeld) {
		writeError(w, r, apicode.PauseArmed, err.Error())
		return
	}
	if err != nil {
		writeError(w, r, apicode.TestHookFailed, err.Error())
		return
	}
	ctx := r.Context()
	if err := s.markBacklinkIssue(ctx, input.Issue); err != nil {
		refs.ReleaseBacklinkCount()
		s.writeHandlerError(w, r, err)
		return
	}
	select {
	case <-hold.Standing():
		w.WriteHeader(http.StatusNoContent)
	case <-ctx.Done():
		refs.ReleaseBacklinkCount()
	}
}

// markBacklinkIssue leaves a mark of issue, in a transaction of the shared pool, as the sweep and
// the repairs mark an issue (issue_backlink_mark_issues).
func (s *server) markBacklinkIssue(ctx context.Context, issue string) error {
	tx, err := s.deps.Store.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `select public.issue_backlink_mark_issues(array[$1::text], 'claim-hold')`, issue); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// backlinkRelayPauseInput is the body of PUT /api/v1/_test/backlink-relay-pause and of PUT
// /api/v2/_test/backlink-relay-pause.
type backlinkRelayPauseInput struct {
	Held *bool `json:"held" required:"true"`
}

// pauseBacklinkRelay is PUT /api/v1/_test/backlink-relay-pause. {"held": true} holds this
// process's backlink count relay at the scan that follows its next LISTEN, once that LISTEN has
// committed and before the scan reads which subscribed issues' counts moved (holdScans), and
// answers 204 once the relay stands there, so a check can commit a count between the two; a
// request that ends first lets the hold go. {"held": false} lets the held scan go on, and answers
// 204 whether or not one was held.
func (s *server) pauseBacklinkRelay(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	var input backlinkRelayPauseInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.Held == nil {
		writeError(w, r, apicode.InvalidJSON, "held says whether the hook holds the backlink count relay's scan")
		return
	}
	if !*input.Held {
		s.backlinkRelay.releaseScans()
		w.WriteHeader(http.StatusNoContent)
		return
	}
	hold, armed := s.backlinkRelay.holdScans()
	if !armed {
		writeError(w, r, apicode.PauseArmed, `the backlink count relay's scan is held already; PUT {"held": false} lets it go`)
		return
	}
	select {
	case <-hold.standing:
		w.WriteHeader(http.StatusNoContent)
	case <-r.Context().Done():
		s.backlinkRelay.letGo(hold)
	}
}

// releaseBacklinkCount is DELETE /api/v1/_test/backlink-claim-hold: the count the hold holds goes
// on to its commit, and a hold no count reached yet is disarmed.
func (s *server) releaseBacklinkCount(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	refs.ReleaseBacklinkCount()
	w.WriteHeader(http.StatusNoContent)
}

// backlinkHoldInput is the body of POST and DELETE /api/v1/_test/backlink-hold and of POST and
// DELETE /api/v2/_test/backlink-hold.
type backlinkHoldInput struct {
	// Issues are the issue keys the hook holds from being counted, or frees.
	Issues []string `json:"issues" required:"true"`
}

// holdBacklinkIssues is POST /api/v1/_test/backlink-hold: it adds {issues} to this process's issue
// hold (refs.HoldBacklinkIssues), beside the keys it holds already, a key that names no issue yet
// included, so a browser case can hold the counts of the issues it writes, or will write, while
// every other issue's count on a shared server goes on.
func (s *server) holdBacklinkIssues(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	var input backlinkHoldInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !backlinkHoldKeys(w, r, input.Issues) {
		return
	}
	refs.HoldBacklinkIssues(input.Issues)
	w.WriteHeader(http.StatusNoContent)
}

// releaseBacklinkHold is DELETE /api/v1/_test/backlink-hold: with {issues} this process counts
// those issues again and keeps holding every other key, and with no body it counts again every
// issue its issue hold holds, those it was started holding (DISPATCH_TEST_BACKLINK_HOLD_ISSUES)
// among them (refs.ReleaseBacklinkIssues); its fill and its mark loop count them at their next
// pass, so a browser case can show a page before the fill reaches its issue and after.
func (s *server) releaseBacklinkHold(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	if r.ContentLength == 0 {
		refs.ReleaseBacklinkIssues()
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var input backlinkHoldInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !backlinkHoldKeys(w, r, input.Issues) {
		return
	}
	refs.ReleaseBacklinkIssues(input.Issues...)
	w.WriteHeader(http.StatusNoContent)
}

// backlinkHoldKeys answers whether keys, the issues of a body of /api/v1/_test/backlink-hold, names
// at least one key and no empty one, or false once it has answered 400 INVALID_JSON.
func backlinkHoldKeys(w http.ResponseWriter, r *http.Request, keys []string) bool {
	switch {
	case len(keys) == 0:
		writeError(w, r, apicode.InvalidJSON, "issues names no issue key; DELETE /api/v1/_test/backlink-hold with no body frees every key")
		return false
	case slices.Contains(keys, ""):
		writeError(w, r, apicode.InvalidJSON, "issues holds an empty key, which names no issue")
		return false
	}
	return true
}

// backlinkSweepHookRetry is how long POST /api/v1/_test/backlink-sweep waits before it tries again
// to take the sweep's lease, which another sweep held: the one at the process's start, on a test's
// database, ends within a second.
const backlinkSweepHookRetry = 100 * time.Millisecond

// sweepBacklinkCounts is POST /api/v1/_test/backlink-sweep: one whole sweep of this process's count
// definition (refs.SweepBacklinksOnce), under the daily sweep's lease and outside its daily period,
// which the sweep at the process's start has served, so a check reads the definition's
// last_sweep_* fields for this sweep. While another sweep holds the lease it tries again every
// backlinkSweepHookRetry until the request ends. It answers 204 once its sweep has ended, and 500
// TEST_HOOK_FAILED for a sweep that stopped or that the definition's unended fill held, whose cause
// the process's log names.
func (s *server) sweepBacklinkCounts(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	if s.deps.BacklinkCounts == nil || s.deps.BacklinkSweepLeases == nil {
		writeError(w, r, apicode.TestHookFailed, "this process holds no backlink count definition or no lease connection of its sweep")
		return
	}
	ctx := r.Context()
	for {
		switch outcome := refs.SweepBacklinksOnce(ctx, s.deps.BacklinkCounts, s.deps.BacklinkSweepLeases); outcome {
		case duty.Ran:
			w.WriteHeader(http.StatusNoContent)
			return
		case duty.NotRun:
		default:
			writeError(w, r, apicode.TestHookFailed, "the backlink count sweep answered "+outcome.String()+", not a sweep that ended; the process's log names where it stopped")
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backlinkSweepHookRetry):
		}
	}
}

// backlinkOwedQuery is the query of GET /api/v1/_test/backlink-owed and of GET
// /api/v2/_test/backlink-owed.
type backlinkOwedQuery struct {
	// Issue is the key of the issue whose count the read asks after.
	Issue string `query:"issue"`
}

// backlinkOwedState is the body GET /api/v1/_test/backlink-owed answers.
type backlinkOwedState struct {
	Owed bool `json:"owed"`
}

// backlinkCountOwed is GET /api/v1/_test/backlink-owed: whether this process's count definition may
// still count ?issue= again for a write committed before the read (refs.BacklinkCountOwed), which a
// check polls until it answers false before it reads the issue's stored count.
func (s *server) backlinkCountOwed(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	issue := r.URL.Query().Get("issue")
	if issue == "" {
		writeError(w, r, apicode.InvalidQuery, "issue names the issue whose backlink count the hook asks after")
		return
	}
	if s.deps.BacklinkCounts == nil {
		writeError(w, r, apicode.TestHookFailed, "this process holds no backlink count definition")
		return
	}
	definition, ok := s.deps.BacklinkCounts.Current()
	if !ok {
		writeError(w, r, apicode.TestHookFailed, "this process holds no backlink count definition")
		return
	}
	owed, err := refs.BacklinkCountOwed(r.Context(), s.deps.Store.Pool, definition.ID, issue)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, backlinkOwedState{Owed: owed})
}

// reindexOwedText is POST /api/v1/_test/reindex-owed: the background drains' re-index of a
// comment's, an ask's or an issue message's text (refs.ReindexOwed), run once at the call, on the
// oldest such source the first of the queues that owes one lists, so a check can time a write of
// what the backlink count reads that appends no event.
func (s *server) reindexOwedText(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	ctx := r.Context()
	source, found, err := s.oldestOwedText(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !found {
		writeError(w, r, apicode.NotFound, "no queue owes a comment, an ask or an issue message an index of its text")
		return
	}
	indexed, err := refs.ReindexOwed(ctx, s.deps.Store.Pool, source, s.deps.Origins)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !indexed {
		writeError(w, r, apicode.TestHookFailed, "a write moved the "+source.Kind+" "+source.ID+" the hook listed; call it again")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// oldestOwedText is the oldest comment, ask or issue message the first of the queues that owes one
// lists. It lists in a read-only transaction of the shared pool rather than on the bare pool: the
// hook is a POST, so a keyed route, and the keyed-write rule (internal/lint/keyedwrite) takes a
// bare statement whose SQL it cannot read, as a queue's listing is, for a write.
func (s *server) oldestOwedText(ctx context.Context) (refs.Owed, bool, error) {
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return refs.Owed{}, false, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	for _, queue := range []refs.OwedQueue{refs.BlockGrammarOwed, refs.RefsGrammarOwed, refs.RefsFormsOwed} {
		var after refs.Owed
		for {
			owed, err := refs.ListOwedAfter(ctx, tx, queue, after, reindexOwedTextListed)
			if err != nil {
				return refs.Owed{}, false, err
			}
			for _, source := range owed {
				switch source.Kind {
				case "comment", "ask", "message":
					return source, true, nil
				}
			}
			if len(owed) < reindexOwedTextListed {
				break
			}
			after = owed[len(owed)-1]
		}
	}
	return refs.Owed{}, false, nil
}

// reindexOwedTextListed is the page size of each queue's walk past documents and scopes to a text.
const reindexOwedTextListed = 100
