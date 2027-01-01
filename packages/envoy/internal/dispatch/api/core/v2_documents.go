package core

import (
	"errors"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

var (
	DocumentMissingRefusal = apicode.Refusal{Condition: apicode.DocumentMissing, Code: apicode.ArtifactNotFound}

	ProjectMissingRefusal    = apicode.Refusal{Condition: apicode.ProjectMissing, Code: apicode.ProjectNotFound}
	ProjectNotCoveredRefusal = apicode.Refusal{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope}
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

const StandingArtifact = "not exists (select 1 from artifact_retirements r where r.artifact_id = artifacts.id)"
