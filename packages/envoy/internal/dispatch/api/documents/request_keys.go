package documents

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func UploadReplayV1(s *core.Server) core.KeyedReplay {
	return core.ReplayKeptOrRecovered(s, Of(s).ReplayUpload(Of(s).replayedUploadV1))
}
