package core

import (
	"errors"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"

	"github.com/cybermonklabs/legion/dispatch/internal/docs"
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

const StandingArtifact = "not exists (select 1 from artifact_retirements r where r.artifact_id = artifacts.id)"
