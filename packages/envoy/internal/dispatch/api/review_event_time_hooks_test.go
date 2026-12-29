//go:build testhooks

package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type writtenReviews struct {
	database       *store.Store
	kind           string
	asked, carried bool
	count          int
}

func TestEachWayToWriteAReviewGivesItTheTimeOfItsEvent(t *testing.T) {
	t.Parallel()
	type way struct {
		name  string
		write func(t *testing.T) writtenReviews
	}
	issueSpec := func(t *testing.T) (http.Handler, *store.Store, string) {
		t.Helper()
		handler, database := newTestHandlerWithStore(t)
		return handler, database, createInteractionIssue(t, handler, "TEST", "Reviewed", "A spec").PrimaryArtifactID
	}
	ways := []way{
		{"a person's review of an issue's document", func(t *testing.T) writtenReviews {
			handler, database, spec := issueSpec(t)
			reviewDocument(t, handler, spec, "alice", "changes_requested", "Name the rollback path.")
			return writtenReviews{database: database, kind: "person", count: 1}
		}},
		{"a person's review of a project's document", func(t *testing.T) writtenReviews {
			handler, database := newTestHandlerWithStore(t)
			createTestProject(t, handler, "TEST")
			reviewDocument(t, handler, createProjectDocument(t, handler, "TEST", "Runbook", "# Runbook\n").ID, "alice", "approved", "")
			return writtenReviews{database: database, kind: "person", count: 1}
		}},
		{"a person's review on /api/v2", func(t *testing.T) writtenReviews {
			handler, database, spec := issueSpec(t)
			requireTaken(t, "review the spec on /api/v2", dispatchRequest(t, handler, http.MethodPost,
				"/api/v2/artifacts/"+spec+"/reviews", map[string]any{"state": "approved", "version": 1}, "alice"), http.StatusCreated)
			return writtenReviews{database: database, kind: "person", count: 1}
		}},
		{"a person's review that answers the open approval request", func(t *testing.T) writtenReviews {
			handler, database, spec := issueSpec(t)
			requestApproval(t, handler, spec)
			reviewDocument(t, handler, spec, "alice", "approved", "")
			return writtenReviews{database: database, kind: "person", asked: true, count: 1}
		}},
		{"an answer to an approval request for two documents", func(t *testing.T) writtenReviews {
			handler, database := newTestHandlerWithStore(t)
			issue := createInteractionIssue(t, handler, "TEST", "Approve both", "A spec\n")
			uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", "# Verification\n\nOne.\n")
			requested := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
				map[string]any{"actor": sessionActor(), "include_verification": true})
			requireTaken(t, "request approval of both documents", requested, http.StatusCreated)
			requireTaken(t, "approve both documents", dispatchRequest(t, handler, http.MethodPost,
				"/api/v1/asks/"+decodeBody[approvalRequestAsk](t, requested).Ask.ID+"/answer",
				map[string]any{"selected": []string{"Approve"}}, "alice"), http.StatusOK)
			return writtenReviews{database: database, kind: "person", asked: true, count: 2}
		}},
		{"a plan review", func(t *testing.T) writtenReviews {
			handler, database := newTestHandlerWithStore(t)
			issue := createInteractionIssue(t, handler, "TEST", "Planned", "A spec")
			plan := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "plan.md", "# Plan\n\nOne.\n")
			requireTaken(t, "record the plan review", sessionRequest(t, handler, http.MethodPost,
				"/api/v1/artifacts/"+plan.Artifact.ID+"/plan-reviews", map[string]any{"actor": sessionActor(), "version": 1}), http.StatusCreated)
			return writtenReviews{database: database, kind: "plan_review", count: 1}
		}},
		{"a parent's approval of a child's spec and Verification", func(t *testing.T) writtenReviews {
			f := newParentApprovalFixture(t)
			f.childWithParentApprovals(t)
			return writtenReviews{database: f.rig.database, kind: "parent_owner", count: 2}
		}},
	}
	for _, path := range approvalCarryPaths() {
		ways = append(ways, way{path.name, func(t *testing.T) writtenReviews {
			carried := path.carry(t)
			requireReviewCarriedWith(t, carried.handler, carried.artifactID, carried.version, carried.from, carried.reason, nil)
			carries := 1
			if carried.from != carried.carries {
				carries = 2
			}
			return writtenReviews{database: carried.database, kind: "person", carried: true, count: carries}
		}})
	}
	for _, way := range ways {
		t.Run(way.name, func(t *testing.T) {
			t.Parallel()
			want := way.write(t)
			rows, err := want.database.Pool.Query(t.Context(), `
				select r.id::text, r.created_at, e.created_at,
				       r.kind = $1 and (r.ask_id is not null) = $2 and (r.carries_version is not null) = $3
				from artifact_reviews r
				join artifacts a on a.id = r.artifact_id
				left join events e on e.seq = r.event_seq and (e.issue_key = a.issue_key or (a.issue_key is null and e.artifact_id = a.id))`,
				want.kind, want.asked, want.carried)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			written := 0
			for rows.Next() {
				var review model.ArtifactReview
				var event *time.Time
				var ofThisWay bool
				if err := rows.Scan(&review.ID, &review.CreatedAt, &event, &ofThisWay); err != nil {
					t.Fatal(err)
				}
				if ofThisWay {
					written++
				}
				if event == nil || !event.Equal(review.CreatedAt) {
					t.Errorf("review %s is of %s and its event of %v, want one time", review.ID, review.CreatedAt.Format(time.RFC3339Nano), event)
				}
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if written != want.count {
				t.Errorf("%d reviews were written this way, want %d", written, want.count)
			}
		})
	}
}
