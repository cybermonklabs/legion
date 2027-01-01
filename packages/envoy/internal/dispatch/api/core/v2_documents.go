package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

var (
	DocumentMissingRefusal = apicode.Refusal{Condition: apicode.DocumentMissing, Code: apicode.ArtifactNotFound}

	ProjectMissingRefusal    = apicode.Refusal{Condition: apicode.ProjectMissing, Code: apicode.ProjectNotFound}
	ProjectNotCoveredRefusal = apicode.Refusal{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope}
)
