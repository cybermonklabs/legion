package api

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// fixtureIssueInput creates only an empty issue scaffold. Source document bodies belong to the
// artifact importer, which verifies their digests before parsing them.
type fixtureIssueInput struct {
	Project string              `json:"project" required:"true"`
	Title   string              `json:"title" required:"true"`
	Primary fixtureIssuePrimary `json:"primary" required:"true"`
	// Actor follows ordinary issue creation's credential-bound actor rules. It is separate
	// from primary.created_by, which is historical source data and grants no authority.
	Actor *model.Actor `json:"actor"`
}

// fixtureIssuePrimary names the copy map's target UUID, not the source's UUID. Its provenance
// must reach the primary's first node insertion; it never changes the issue's own attribution.
type fixtureIssuePrimary struct {
	ID        string      `json:"id" required:"true"`
	CreatedBy model.Actor `json:"created_by" required:"true"`
	CreatedAt time.Time   `json:"created_at" required:"true"`
}

func (s *server) createFixtureIssue(w http.ResponseWriter, r *http.Request) {
	if !s.requireFixtureHooks(w, r) {
		return
	}
	var input fixtureIssueInput
	if err := decodeFixtureJSON(r, &input, maxJSONRequestBytes, errJSONTooLarge); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	id, err := importedUUID("primary.id", input.Primary.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	author, err := validateFixtureActor("primary.created_by", input.Primary.CreatedBy)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := validateFixtureTime("primary.created_at", input.Primary.CreatedAt); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	input.Primary.ID, input.Primary.CreatedBy, input.Primary.CreatedAt = id, author, input.Primary.CreatedAt.UTC()
	s.createIssueFrom(w, r, createIssueInput{Project: input.Project, Title: input.Title, Actor: input.Actor}, &input.Primary)
}
