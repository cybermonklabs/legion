//go:build twobuild

package main

import (
	"encoding/json"
	"net/http"
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The previous server reads the new row through its global log, excludes it from an owner's
// history, and processes a subsequent known write through its keyword fill. The control assigns
// the publication an issue owner: the previous server must then fail the history assertion.
func TestThePreviousBuildReadsAStoreHoldingReferencesPublished(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	previous := builds.startPrevious(t, nil)
	project := uniqueProjectKey(t, "PUB")
	previous.createProject(t, project, "Publication compatibility")
	created := previous.call(t, http.MethodPost, "/api/v1/issues", jsonBody(t, map[string]any{
		"project": project, "title": "Before publication", "spec": "A document.", "force": true,
	}), http.StatusCreated)
	var issue model.Issue
	if err := json.Unmarshal(created, &issue); err != nil || issue.PrimaryArtifactID == "" {
		t.Fatalf("decode issue: %v: %s", err, created)
	}
	tx, err := builds.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	event := model.Event{
		Type: "references.published", Actor: model.Actor{Kind: "system", ID: "block-index"},
		Payload: model.ReferencesPublishedEventPayload{ArtifactID: issue.PrimaryArtifactID, Version: 1},
	}
	if os.Getenv("DISPATCH_TEST_PUBLICATION_OWNER_CONTROL") == "1" {
		event.IssueKey = &issue.Key
	}
	publication, err := events.NewBroker().Append(t.Context(), tx, event)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	// The previous build alone serves this store, including the event relay and keyword fill.
	testwait.Until(t, "the previous build's global log to read the committed publication", func() ([]model.Event, bool) {
		body := previous.call(t, http.MethodGet, "/api/v1/events/log?after="+strconv.FormatInt(publication.ID-1, 10), "", http.StatusOK)
		var rows []model.Event
		if err := json.Unmarshal(body, &rows); err != nil {
			t.Fatalf("previous event log: %v: %s", err, body)
		}
		for _, row := range rows {
			if row.ID == publication.ID {
				if row.Type != "references.published" {
					t.Fatalf("previous global reader changed publication type to %q", row.Type)
				}
				return rows, true
			}
		}
		return rows, false
	})
	body := previous.call(t, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", "", http.StatusOK)
	var history []model.Event
	if err := json.Unmarshal(body, &history); err != nil {
		t.Fatal(err)
	}
	for _, row := range history {
		if row.ID == publication.ID {
			t.Fatalf("previous owner's read listed references.published %d; publication must have no owner", publication.ID)
		}
	}
	previous.call(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, jsonBody(t, map[string]string{"title": "After publication"}), http.StatusOK)
	var after int64
	if err := builds.database.Pool.QueryRow(t.Context(), `select max(id) from events where issue_key = $1 and type = 'issue.updated'`, issue.Key).Scan(&after); err != nil || after <= publication.ID {
		t.Fatalf("subsequent old-build write: event %d after publication %d: %v", after, publication.ID, err)
	}
	testwait.Until(t, "the previous keyword fill to pass the publication and process the next known event", func() (int64, bool) {
		// The cursor row is the fill's first write. This tree's fill, which the same-build lane runs
		// as the previous build, starts only once its process serves and the database's load is below
		// its bound, so the row can still be absent here; it reads as no event passed.
		var cursor int64
		if err := builds.database.Pool.QueryRow(t.Context(), `select coalesce((select event_id from search_text_versions_fill), 0)`).Scan(&cursor); err != nil {
			t.Fatal(err)
		}
		return cursor, cursor >= after
	})
	t.Logf("previous build %s read references.published %d and its keyword fill reached the next known event %d", builds.build.commit, publication.ID, after)
}
