package answerkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func LiveArtifact(artifact model.Artifact, err error) (model.Artifact, error) {
	if err == nil {
		err = sightkit.ArtifactDeletedError(artifact)
	}
	if err != nil {
		return model.Artifact{}, err
	}
	return artifact, nil
}
