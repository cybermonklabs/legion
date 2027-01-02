package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func NewShapedMessage(message model.Message, trees bool) ShapedMessage {
	read := ShapedMessage{Message: message}
	texttrees.ShapeBuilt(trees, func(reader *texttrees.Reader) { texttrees.ShapeMessage(&read, reader) })
	return read
}
