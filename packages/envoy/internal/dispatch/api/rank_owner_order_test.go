package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRankWritersCoexistWithBothOwnerLockOrders(t *testing.T) {
	t.Parallel()
	for _, write := range []string{"create", "move", "equal move", "restore"} {
		for _, ownerKind := range []store.OwnerKind{store.OwnerProject, store.OwnerIssue} {
			if write == "create" && ownerKind == store.OwnerIssue {
				continue
			}
			for _, ownerFirst := range []bool{true, false} {
				order := "rank first"
				if ownerFirst {
					order = "owner first"
				}
				t.Run(write+"/"+string(ownerKind)+"/"+order, func(t *testing.T) {
					r := newCrossRankRig(t, nil)
					first := r.issue("TEST", "M", 1)
					secondRank := "R"
					if write == "equal move" {
						secondRank = "M"
					}
					second := r.issue("TEST", secondRank, 2)
					moved := r.issue("TEST", "z", 3)
					owner := store.ProjectOwner("TEST")
					if ownerKind == store.OwnerIssue {
						owner = store.IssueOwner(moved)
					}
					ctx, cancel := crossRankContext(t)
					defer cancel()
					holder, err := r.db.Pool.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
					lockOwner := func() error { return store.LockOwner(ctx, holder, owner) }
					lockRank := func() error { return boardrank.Lock(ctx, holder, "TEST") }
					tryOwner := func() error {
						held, err := store.TryLockOwners(ctx, holder, owner)
						if err == nil && len(held) != 1 {
							t.Fatalf("the rank writer kept %s while it waited for rank", owner.LockKey())
						}
						return err
					}
					tryRank := func() error { return boardrank.TryRankKeys(ctx, holder, []string{"TEST"}) }
					lockFirst, lockSecond := lockRank, tryOwner
					if ownerFirst {
						lockFirst, lockSecond = lockOwner, tryRank
					}
					if err := lockFirst(); err != nil {
						t.Fatal(err)
					}
					method, path := http.MethodPatch, "/api/v1/issues/"+moved
					body := map[string]any{"rank": map[string]string{"after": first, "before": second}}
					want := http.StatusOK
					switch write {
					case "create":
						method, path = http.MethodPost, "/api/v1/issues"
						body = map[string]any{"project": "TEST", "title": "Created beside the other build", "force": true}
						want = http.StatusCreated
					case "restore":
						read := dispatchRequest(t, r.h, http.MethodGet, path, nil, "alice")
						if read.Code != http.StatusOK {
							t.Fatalf("read the undo basis: %d %s", read.Code, read.Body)
						}
						sequence := decodeBody[model.Issue](t, read).LastSeq
						rank := "N"
						mutation := &goingRouteMutation{
							item: moved, sequence: &sequence, rank: &rank,
							keep: func(context.Context, pgx.Tx, *goingplan.Effect, int) error { return nil },
						}
						original := r.h
						r.h = http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
							original.ServeHTTP(w, request.WithContext(context.WithValue(request.Context(), goingMutationKey{}, mutation)))
						})
						body = map[string]any{"title": "Restored beside the other build"}
					}
					answer := r.send(ctx, "rank writer", method, path, body)
					r.awaitBehind(holder, "rank writer", answer)
					if err := lockSecond(); err != nil {
						t.Fatalf("the other build cannot take its second lock: %v", err)
					}
					if err := holder.Commit(ctx); err != nil {
						t.Fatal(err)
					}
					response := testwait.Receive(t, "the rank writer after both locks are released", answer)
					if response.Code != want {
						t.Fatalf("rank writer after the other build: %d %s, want %d", response.Code, response.Body, want)
					}
					if write == "move" || write == "equal move" {
						r.between(moved, first, second, write == "equal move")
					}
					if write == "restore" {
						if rank := decodeBody[model.Issue](t, response).Rank; rank != "N" {
							t.Fatalf("restored rank = %q, want N", rank)
						}
					}
				})
			}
		}
	}
}
