package api

import (
	"context"
	"net/http"
	"strings"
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
						testwait.Until(t, "the other build to take the rank writer's owner", func() (int, bool) {
							held, err := store.TryLockOwners(ctx, holder, owner)
							if err != nil {
								t.Fatal(err)
							}
							return len(held), len(held) == 1
						})
						return nil
					}
					tryRank := func() error {
						var free bool
						if err := holder.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtext('issue-rank:' || $1))`, "TEST").Scan(&free); err != nil {
							return err
						}
						if !free {
							t.Fatal("the rank writer kept the rank key while it waited for an owner")
						}
						return nil
					}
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
					if ownerFirst {
						r.awaitBehind(holder, "rank writer", answer)
					} else {
						testwait.Until(t, "the rank writer to reach the held rank key", func() (int, bool) {
							select {
							case early := <-answer:
								t.Fatalf("the rank writer answered before its rank key was free: %d %s", early.Code, early.Body)
							default:
							}
							tries := 0
							for _, statement := range r.trace.of("rank writer") {
								if strings.Contains(statement.SQL, "issue-rank:") {
									tries++
								}
							}
							return tries, tries > 0
						})
					}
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
