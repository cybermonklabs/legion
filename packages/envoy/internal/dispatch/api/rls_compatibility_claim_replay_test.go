//go:build testhooks

package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestCompatibilityClaimReleaseRepeatKeepsANewClaimOnlyWhenKeyed(t *testing.T) {
	t.Parallel()
	t.Run("v2-keyed-replay-keeps-new-claim", func(t *testing.T) {
		tour := newRouteTour(t)
		issue := tour.issue(t)
		path := "/api/v2/issues/" + issue.Key + "/claim"
		claim := func(login string) {
			t.Helper()
			requireTaken(t, "claim "+issue.Key+" as "+login,
				dispatchRequest(t, tour.handler, http.MethodPut, path, map[string]any{}, login), http.StatusOK)
		}
		release := func(key string) *http.Request {
			request := withPerson(brokerRequest(t, http.MethodDelete, path, nil, "", ""), "alice")
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
			return request
		}
		claim("alice")
		key := uuid.NewString()
		first := serveAnswer(t, tour.handler, release(key))
		requireTaken(t, "release the original v2 claim", first, http.StatusOK)
		if replayed(first) || decodeBody[claimAnswer](t, first).Claim != nil {
			t.Fatalf("the first v2 release answered replayed=%t, body=%s", replayed(first), first.Body)
		}
		claim("bob")
		beforeReleases := tour.eventCount(t, issue.Key, "issue.released")
		beforeEvents := tour.eventsBesideReceipts(t)
		again := serveAnswer(t, tour.handler, release(key))
		requireTaken(t, "replay the keyed v2 release", again, http.StatusOK)
		var held *model.Actor
		if err := tour.database.Pool.QueryRow(t.Context(), `select claimed_by from issues where key = $1`, issue.Key).Scan(&held); err != nil {
			t.Fatalf("read the claim after the v2 replay: %v", err)
		}
		if held == nil || held.Kind != "user" || held.ID != "bob" || !replayed(again) || again.Body.String() != first.Body.String() {
			t.Fatalf("the keyed v2 release altered the new claim or saved answer: claim=%+v, replayed=%t, first=%s, again=%s",
				held, replayed(again), first.Body, again.Body)
		}
		if after := tour.eventCount(t, issue.Key, "issue.released"); after != beforeReleases {
			t.Fatalf("the keyed v2 release appended %d issue.released events, want none", after-beforeReleases)
		}
		if after := tour.eventsBesideReceipts(t); after != beforeEvents {
			t.Fatalf("the keyed v2 release appended %d events, want none", after-beforeEvents)
		}
	})

	t.Run("v1-unkeyed-repeat-is-fresh-noop-with-current-viewer-projection", func(t *testing.T) {
		tour := newRouteTour(t)
		privProject := tour.project(t)
		pubProject := tour.project(t)
		parentResp := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": privProject, "title": "Parent in project turning private", "priority": 1}, "alice")
		requireTaken(t, "create the parent issue", parentResp, http.StatusCreated)
		parent := decodeBody[tourIssue](t, parentResp)
		awaitSettled(t, tour.database, parent.Document)

		childResp := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": pubProject, "title": "Child before title change", "parent": parent.Key}, "alice")
		requireTaken(t, "create the child issue", childResp, http.StatusCreated)
		child := decodeBody[tourIssue](t, childResp)
		awaitSettled(t, tour.database, child.Document)

		path := "/api/v1/issues/" + child.Key + "/claim"
		claim := func(login string) {
			t.Helper()
			requireTaken(t, "claim "+child.Key+" as "+login,
				dispatchRequest(t, tour.handler, http.MethodPost, path, map[string]any{}, login), http.StatusOK)
		}
		release := func(login, key string) *http.Request {
			request := withPerson(brokerRequest(t, http.MethodDelete, path, nil, "", ""), login)
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
			return request
		}
		claim("bob")
		key := uuid.NewString()
		first := serveAnswer(t, tour.handler, release("bob", key))
		requireTaken(t, "release the original v1 claim", first, http.StatusOK)
		firstAnswer := decodeBody[claimAnswer](t, first)
		if replayed(first) || firstAnswer.Claim != nil || firstAnswer.Parent == nil || *firstAnswer.Parent != parent.Key ||
			firstAnswer.ResolvedPriority == nil || *firstAnswer.ResolvedPriority != 1 {
			t.Fatalf("the initial v1 release answered replayed=%t, body=%s", replayed(first), first.Body)
		}

		accessWrite(t, tour.database, "hide the parent project from bob", func(tx pgx.Tx) error {
			_, _, err := access.SetVisibility(t.Context(), tx, tour.served.deps.Events, privProject,
				model.ProjectPrivate, model.Actor{Kind: "user", ID: "alice"})
			return err
		})
		requireTaken(t, "update the visible child title",
			dispatchRequest(t, tour.handler, http.MethodPatch, "/api/v1/issues/"+child.Key,
				map[string]any{"title": "Child after parent turned private"}, "alice"), http.StatusOK)

		beforeReleases := tour.eventCount(t, child.Key, "issue.released")
		beforeEvents := tour.eventsBesideReceipts(t)
		var beforeSeq int
		if err := tour.database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, child.Key).Scan(&beforeSeq); err != nil {
			t.Fatalf("read the child sequence before the unkeyed repeat: %v", err)
		}

		noop := serveAnswer(t, tour.handler, release("bob", key))
		requireTaken(t, "repeat the unkeyed v1 release while unclaimed", noop, http.StatusOK)
		noopAnswer := decodeBody[claimAnswer](t, noop)
		if replayed(noop) || noopAnswer.Claim != nil || noopAnswer.Title != "Child after parent turned private" ||
			noopAnswer.Parent != nil || noopAnswer.PriorityFrom != nil ||
			noopAnswer.ResolvedPriority == nil || *noopAnswer.ResolvedPriority != 1 ||
			strings.Contains(noop.Body.String(), parent.Key) {
			t.Fatalf("the unkeyed v1 no-op did not project the current viewer: replayed=%t, body=%s", replayed(noop), noop.Body)
		}
		var afterSeq int
		var held *model.Actor
		if err := tour.database.Pool.QueryRow(t.Context(), `select last_seq, claimed_by from issues where key = $1`, child.Key).Scan(&afterSeq, &held); err != nil {
			t.Fatalf("read the child after the unkeyed no-op: %v", err)
		}
		if afterSeq != beforeSeq || held != nil || tour.eventCount(t, child.Key, "issue.released") != beforeReleases || tour.eventsBesideReceipts(t) != beforeEvents {
			t.Fatalf("the unkeyed v1 no-op changed stored state: seq %d->%d, claim=%+v", beforeSeq, afterSeq, held)
		}

		claim("bob")
		beforeReleases = tour.eventCount(t, child.Key, "issue.released")
		again := serveAnswer(t, tour.handler, release("bob", key))
		requireTaken(t, "repeat the unkeyed v1 release over a new claim", again, http.StatusOK)
		if err := tour.database.Pool.QueryRow(t.Context(), `select claimed_by from issues where key = $1`, child.Key).Scan(&held); err != nil {
			t.Fatalf("read the claim after the unkeyed v1 repeat: %v", err)
		}
		if held != nil || replayed(again) || decodeBody[claimAnswer](t, again).Claim != nil ||
			strings.Contains(again.Body.String(), parent.Key) {
			t.Fatalf("the unkeyed v1 repeat did not release the new claim cleanly: claim=%+v, replayed=%t, body=%s", held, replayed(again), again.Body)
		}
		if after := tour.eventCount(t, child.Key, "issue.released"); after != beforeReleases+1 {
			t.Fatalf("the unkeyed v1 repeat appended %d issue.released events, want 1", after-beforeReleases)
		}
	})
}
