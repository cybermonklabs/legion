package documents

import (
	"time"

	"github.com/sjawhar/envoy/dispatchops/artifacts"
)

const (
	artifactTextAtCutReadBound = 80 * time.Second
	artifactVersionReadBound   = artifacts.VersionReadBound
)
