package core

import (
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

var (
	ProjectMissingRefusal = apicode.Refusal{Condition: apicode.ProjectMissing, Code: apicode.ProjectNotFound}
)

// OutsideSchemaDocument is a live document outside the schema, which has no text to read. DeleteCount is nil
// where the read did not take it with the document's row.
type OutsideSchemaDocument struct {
	ArtifactID  string                   `json:"-" dispatch:"private"`
	DeleteCount *int64                   `json:"-" dispatch:"private"`
	Cause       *docs.OutsideSchemaError `json:"-" dispatch:"private"`
}

func (e *OutsideSchemaDocument) Error() string { return e.Cause.Error() }

func (e *OutsideSchemaDocument) Unwrap() error { return e.Cause }

func UnreadDocument(artifactID string, err error) error {
	if outside, ok := errors.AsType[*docs.OutsideSchemaError](err); ok {
		return &OutsideSchemaDocument{ArtifactID: artifactID, Cause: outside}
	}
	return err
}

// DocumentReadError is a failure to read the stored text of one document, which it names. It reads as its
// cause, so a route that does not ask for the document answers what it answers for the cause.
type DocumentReadError struct {
	ArtifactID string `json:"-" dispatch:"private"`
	Cause      error  `json:"-" dispatch:"private"`
}

func (e *DocumentReadError) Error() string { return e.Cause.Error() }

func (e *DocumentReadError) Unwrap() error { return e.Cause }

// ReadOfDocument is err, a failure to read the document artifactID, as a DocumentReadError, and nil for nil.
func ReadOfDocument(artifactID string, err error) error {
	if err == nil {
		return nil
	}
	return &DocumentReadError{ArtifactID: artifactID, Cause: err}
}

const StandingArtifact = "not exists (select 1 from artifact_retirements r where r.artifact_id = artifacts.id)"
