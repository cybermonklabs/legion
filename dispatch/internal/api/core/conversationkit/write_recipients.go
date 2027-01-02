package conversationkit

import (
	"context"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
)

func PartialWriteRecipients(ctx context.Context) {
	if capture, ok := ctx.Value(core.WriteCaptureKey{}).(*core.WriteEventCapture); ok {
		capture.MarkPartial()
	}
}
