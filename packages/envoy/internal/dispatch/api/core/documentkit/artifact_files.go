package documentkit

import (
	"log/slog"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

const TaggedAnswerCacheControl = "private, no-cache"

func (s *Server) BytelessVersionRefusal(artifactID string, number int, sha *string) *apicode.Refused {
	if s.Deps.Files == nil {
		slog.Error("dispatch: a file version holds no bytes and no file store is configured", "artifact", artifactID, "version", number, "sha256", core.Deref(sha))
		return core.Errorf(apicode.FileStoreUnconfigured, "this file's bytes are in a store this server is not configured to read")
	}
	slog.Error("dispatch: a file version holds no bytes and records no hash to read them by", "artifact", artifactID, "version", number)
	return core.Errorf(apicode.FileMissing, "this file's bytes cannot be found")
}
