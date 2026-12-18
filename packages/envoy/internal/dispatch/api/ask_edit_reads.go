package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// askEditPreviousRead is the content an ask had before an edit, with its question's and its
// options' trees.
type askEditPreviousRead struct {
	model.AskEditPrevious
	QuestionTree displaymodel.DisplayTree `json:"question_tree,omitempty"`
	Options      []askOptionRead          `json:"options"`
}

// askEditRead is one recorded rewording of an ask, the content it replaced carrying its trees.
type askEditRead struct {
	model.AskEdit
	Previous askEditPreviousRead `json:"previous"`
}

// askEditReads is an ask's recorded rewordings, each previous content carrying its trees, read as
// editPreviousText says.
func askEditReads(edits []model.AskEdit, reader *displayTreeReader) []askEditRead {
	if edits == nil {
		return nil
	}
	reads := make([]askEditRead, len(edits))
	for index, edit := range edits {
		reads[index] = askEditRead{AskEdit: edit, Previous: askEditPreviousRead{
			AskEditPrevious: edit.Previous,
			Options:         askOptionReads(edit.Previous.Options),
		}}
		previous := &reads[index].Previous
		texttrees.VisitAskTexts(texttrees.AskEditPreviousContent(edit.Previous), func(text texttrees.AskText) {
			if field := previous.treeField(text); field != nil {
				reader.text(field, editPreviousText(text, edit.Sources, edit.InBlock))
			}
		})
	}
	return reads
}

// editPreviousText is the previous text of an ask's edit as it draws: the native source its edit
// kept of it where it kept one (model.AskEditSources), in the grammar of the render that wrote it,
// and else the text itself, unstamped: a block ask's flat text where block, and else the text a
// request wrote (unstampedText).
func editPreviousText(text texttrees.AskText, sources *model.AskEditSources, block bool) pmdoc.Text {
	var source *model.AskTextSource
	switch text.Field {
	case texttrees.AskQuestionText:
		source = sources.QuestionSource()
	case texttrees.AskOptionLabelText:
		source = sources.Option(text.Option).Label
	case texttrees.AskOptionDescriptionText:
		source = sources.Option(text.Option).Description
	}
	if source != nil {
		return pmdoc.RenderedText(source.Markdown, source.Math)
	}
	return unstampedText(text.Text, block)
}

// treeField is the field of this previous content that carries the tree of text, and nil for a
// text an edit never carried away: the answer and the resolution are the ask's own.
func (p *askEditPreviousRead) treeField(text texttrees.AskText) *displaymodel.DisplayTree {
	if text.Field == texttrees.AskQuestionText {
		return &p.QuestionTree
	}
	return askOptionTreeField(p.Options, text)
}
