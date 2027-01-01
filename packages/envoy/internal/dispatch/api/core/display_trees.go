package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

type ShapedMessage struct {
	model.Message
	BodyTree   displaymodel.DisplayTree     `json:"body_tree,omitempty"`
	ReplyBlock *displaymodel.ReplyBlockRead `json:"reply_block"`
	model.NamedDocument
}

func (m *ShapedMessage) Shape(reader *texttrees.Reader) {
	m.ReplyBlock = texttrees.NewReplyBlockRead(m.Message.ReplyBlock, reader)
	m.NamedDocument = model.NamedDocumentOf(m.Scope)
	reader.Body(&m.BodyTree, m.Message.Body)
}
