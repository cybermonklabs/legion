package conversations

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func NewShapedMessage(message model.Message, trees bool) core.ShapedMessage {
	read := core.ShapedMessage{Message: message}
	texttrees.ShapeBuilt(trees, func(reader *texttrees.Reader) { shapeMessage(&read, reader) })
	return read
}

func shapeMessage(read *core.ShapedMessage, reader *texttrees.Reader) {
	read.ReplyBlock = texttrees.NewReplyBlockRead(read.Message.ReplyBlock, reader)
	read.NamedDocument = model.NamedDocumentOf(read.Scope)
	reader.Body(&read.BodyTree, read.Message.Body)
}

func ShapedMessages(messages []model.Message, reader *texttrees.Reader) []core.ShapedMessage {
	if messages == nil {
		return nil
	}
	reads := make([]core.ShapedMessage, len(messages))
	for index := range messages {
		reads[index].Message = messages[index]
		shapeMessage(&reads[index], reader)
	}
	return reads
}
