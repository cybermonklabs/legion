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

type backlinkClaimHoldInput struct {
	Issue string `json:"issue" required:"true"`
}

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

type backlinkRelayPauseInput struct {
	Held *bool `json:"held" required:"true"`
}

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

func (s *server) releaseBacklinkCount(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	refs.ReleaseBacklinkCount()
	w.WriteHeader(http.StatusNoContent)
}

type backlinkHoldInput struct {
	// Issues are the issue keys the hook holds from being counted, or frees.
	Issues []string `json:"issues" required:"true"`
}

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

const backlinkSweepHookRetry = 100 * time.Millisecond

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

type backlinkOwedQuery struct {
	// Issue is the key of the issue whose count the read asks after.
	Issue string `query:"issue"`
}

type backlinkOwedState struct {
	Owed bool `json:"owed"`
}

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

const reindexOwedTextListed = 100
