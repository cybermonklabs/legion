package wirekit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var (
	DocumentMissingRefusal = apicode.Refusal{Condition: apicode.DocumentMissing, Code: apicode.ArtifactNotFound}

	ProjectNotCoveredRefusal = apicode.Refusal{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope}
)
