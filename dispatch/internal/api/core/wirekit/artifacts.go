package wirekit

import (
	"github.com/cybermonklabs/legion/dispatch/internal/files"
)

const (
	MaxArtifactBlobSize = files.MaxObjectSize
)

type UploadRecovery struct {
	ArtifactID string `json:"artifact_id"`
	Version    int    `json:"version"`
}
