package documents

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
)

func RegisterDocumentsState(s *core.Server, deps core.Deps) {
	s.DocumentRepairs = RegisterDocumentRepairs(deps.Metrics)
	s.UnguardedFileReplacements = RegisterUnguardedFileReplacements(deps.Metrics)
}
