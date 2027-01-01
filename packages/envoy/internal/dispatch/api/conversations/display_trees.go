package conversations

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

func NewShapedMessage(message model.Message, trees bool) core.ShapedMessage {
	read := core.ShapedMessage{Message: message}
	texttrees.ShapeBuilt(trees, read.Shape)
	return read
}

func ShapedMessages(messages []model.Message, reader *texttrees.Reader) []core.ShapedMessage {
	if messages == nil {
		return nil
	}
	reads := make([]core.ShapedMessage, len(messages))
	for index := range messages {
		reads[index].Message = messages[index]
		reads[index].Shape(reader)
	}
	return reads
}
