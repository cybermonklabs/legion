package messagekit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func NewShapedMessage(message model.Message, trees bool) wirekit.ShapedMessage {
	read := wirekit.ShapedMessage{Message: message}
	texttrees.ShapeBuilt(trees, read.Shape)
	return read
}
