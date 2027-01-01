package documents

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func UploadReplayV1(s *core.Server) core.KeyedReplay {
	return core.ReplayKeptOrRecovered(s, Of(s).ReplayUpload(Of(s).replayedUploadV1))
}
