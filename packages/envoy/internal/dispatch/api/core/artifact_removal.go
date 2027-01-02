package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/deleteflag"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func LiveArtifact(artifact model.Artifact, err error) (model.Artifact, error) {
	if err == nil {
		err = ArtifactDeletedError(artifact)
	}
	if err != nil {
		return model.Artifact{}, err
	}
	return artifact, nil
}

func DocumentDeleteOffReason(project string) string {
	return sightkit.DocumentDeleteOffReason(project)
}

func (s *Server) DocumentDeleteFlag() deleteflag.Flag {
	return deleteflag.Read(s.Deps.DocumentDeleteFile)
}
