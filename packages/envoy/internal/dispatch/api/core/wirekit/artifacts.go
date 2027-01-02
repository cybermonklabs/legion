package wirekit

import (
	"github.com/sjawhar/envoy/internal/dispatch/files"
)

const (
	MaxArtifactBlobSize = files.MaxObjectSize
)

type UploadRecovery struct {
	ArtifactID string `json:"artifact_id"`
	Version    int    `json:"version"`
}
