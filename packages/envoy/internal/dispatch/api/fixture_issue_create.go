package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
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
	if _, ok := s.requireDocumentTestHooks(w, r); !ok {
		return
	}
	hooks, ok := s.deps.Docs.(fixtureImportHooks)
	if !ok {
		writeDocumentTestHookError(w, r, docs.ErrTestHooksOff)
		return
	}
	if err := hooks.RequireTestHooks(); err != nil {
		writeDocumentTestHookError(w, r, err)
		return
	}
	var input fixtureIssueInput
	if err := decodeFixtureIssue(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	id, err := importedUUID("primary.id", input.Primary.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if strings.TrimSpace(input.Primary.CreatedBy.Kind) == "" || strings.TrimSpace(input.Primary.CreatedBy.ID) == "" || input.Primary.CreatedAt.IsZero() {
		writeError(w, r, apicode.ArtifactInput, "primary names its created_by and created_at")
		return
	}
	input.Primary.ID = id
	s.createIssueFrom(w, r, createIssueInput{Project: input.Project, Title: input.Title, Actor: input.Actor}, &input.Primary)
}

// decodeFixtureIssue holds both the top-level and nested members to the hook's declaration.
func decodeFixtureIssue(r *http.Request, input *fixtureIssueInput) error {
	body, err := readJSONBody(r, input, maxJSONRequestBytes, errJSONTooLarge)
	if err != nil {
		return err
	}
	if err := refuseUndeclaredMembers(input, body); err != nil {
		return err
	}
	strict := json.NewDecoder(bytes.NewReader(body))
	strict.DisallowUnknownFields()
	var nested fixtureIssueInput
	if err := strict.Decode(&nested); err != nil {
		return errorf(apicode.InvalidJSON, "the hook does not take: %v", err)
	}
	return nil
}
