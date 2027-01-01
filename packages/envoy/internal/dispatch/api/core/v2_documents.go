package core

import (
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

var (
	ProjectMissingRefusal = apicode.Refusal{Condition: apicode.ProjectMissing, Code: apicode.ProjectNotFound}
)

type OutsideSchemaDocument struct {
	ArtifactID string                   `json:"-" dispatch:"private"`
	Cause      *docs.OutsideSchemaError `json:"-" dispatch:"private"`
}

func (e *OutsideSchemaDocument) Error() string { return e.Cause.Error() }

func (e *OutsideSchemaDocument) Unwrap() error { return e.Cause }

func UnreadDocument(artifactID string, err error) error {
	if outside, ok := errors.AsType[*docs.OutsideSchemaError](err); ok {
		return &OutsideSchemaDocument{ArtifactID: artifactID, Cause: outside}
	}
	return err
}

// StoredPlanError is a failure to read a stored plan, told without its details. It is of the class of its
// cause, so a route answers the code that it answers for the cause.
type StoredPlanError struct {
	Cause error `json:"-" dispatch:"private"`
}

func (e *StoredPlanError) Error() string { return "A stored plan could not be read." }

func (e *StoredPlanError) Is(target error) bool { return errors.Is(e.Cause, target) }

const StandingArtifact = "not exists (select 1 from artifact_retirements r where r.artifact_id = artifacts.id)"
