package wirekit

import (
	"github.com/cybermonklabs/legion/dispatch/internal/displaymodel"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/texttrees"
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
