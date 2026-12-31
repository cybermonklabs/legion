package graph

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/reference-targets", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightUntilPrivateForAPI,
		Read:  s.DeclaredRead("GET /api/v1/reference-targets"),
		Description: fmt.Sprintf("What many dispatch:// references point at, in one read: ref=<dispatch ref> once per "+
			"reference, at most %d of them; more than that is 400 CAP_EXCEEDED naming the cap. One member per ref in "+
			"the request's order (a reference named twice answered twice): "+
			"ref as the request wrote it, kind the kind of node it names, name the words shown for the target "+
			"in place of its text (an issue's title, a document's name, an ask's question, a comment's or a message's body, "+
			"a component's title, a block's text), gone whether nothing answers to that reference now, once an id it "+
			"writes short is resolved, which carries no name, and status the issue's status as stored (in_progress, "+
			"done), carried only by a member whose kind is issue and which is not gone. A member naming a comment or a "+
			"message, or a block of "+
			"one, also carries edited_at where the post's author edited it, and deleted_at and deleted_by where its "+
			"author deleted it: a deleted post's member is not gone and its name is \"\", and a member naming a block "+
			"of it is gone, with no name and no text_tree. A member naming a comment, a message or an ask, a block of "+
			"a comment or a message, or a part of an ask also carries author, the actor that made it: a comment's or a "+
			"message's author, an ask's asker, and for a part of an ask the one that made that part, the answerer for "+
			"its answer and the asker for its question and each option. A member naming a part of an ask carries "+
			"ask_part, the part's type: question, option or answer. A member naming an ask or a comment that a project "+
			"document owns, or a block of one, carries document_name, that document's name. A gone member carries none "+
			"of the three, and a deleted post's member, which is not gone, carries its author. "+
			"A caller that sent Dispatch-Trees: 1 is also given text_tree "+
			"on each member whose kind is block: the block's whole text as the tree a reader is shown, links and references "+
			"kept and nothing cut, a typed block's being of what stands between its opening line and its closing one. "+
			"A finding of a lens is a block too, and is given the tree of its whole text, read through the finding's own "+
			"visibility. The lines between a typed block's fences are read by the block's kind. A document's block has the "+
			"closing fence's indentation taken out of each line, which a block in a list item or a footnote definition "+
			"carries. A block of a comment, a message or an ask, stored from the start of its line, has its opening line's "+
			"indentation, up to three spaces, taken off before the directive is read and up to as many columns taken off "+
			"each later line; the indentation left on a line, and the spaces or tabs after a list marker or a quote marker, "+
			"are written as spaces, each tab counted to the next multiple of four from its own column. With its opening line "+
			"at column 0, such a block keeps every line as written; an opening line four spaces or a tab in opens no typed "+
			"block, so that text is given the tree of its whole stored text, as is one whose closing fence stands four "+
			"spaces or a tab in, since that fence closes nothing. A document's block that stands in a list item, a quote or "+
			"a footnote definition, a list or a quote among them, has its containers' prefix taken off each line after the "+
			"first, outermost first, the containers read from the block index, so a typed block in a quote is given the "+
			"tree of its content, as one at the top level is, and a list in a list item the tree of its own items. A "+
			"document's block whose bytes stand at two or more starts that container syntax allows in its outermost "+
			"container's text, where two of those starts write different prefixes, takes its prefix from its own range in "+
			"its document's parse, or from the first such start where that parse gives it no range or where the request has "+
			"already read the %d documents it reads at most for such blocks and for footnote definitions. A document's block "+
			"whose placement in its outermost container's text passes the request's budget of placement work takes its "+
			"prefix from its own range in that parse too, within those documents, and past them, or where the parse gives "+
			"it no range, reads as a block whose containers the block index does not record: a typed block has the prefix "+
			"its closing fence carries taken off each line after the first, and any other block is given the tree of its "+
			"stored text as it stands. A member naming an interaction, a lens, a "+
			"risk, a constraint or a lens kind that is not gone is also given name_tree, its name as the tree a reader is "+
			"shown. No ref is 400 INVALID_REFERENCE, as is a "+
			"reference the grammar cannot read, naming it, and so is a reference to a party (a person, an agent's "+
			"session or a role), which the grammar reads but the reference graph holds no node for; any other "+
			"reference that reads but names nothing is answered gone, never refused. An item id or a "+
			"block id written short (8 characters or more, never a whole uuid) is resolved in the scope the reference "+
			"names, as GET /api/v2/references resolves its to=, and ref still echoes it as written: a prefix that nothing "+
			"carries is answered gone, and a prefix that two or more items carry answers that member gone with ambiguous: "+
			"true, which no other member carries, and every other member is answered; this read refuses no prefix. limit 1 "+
			"to %d (default %d, so one read of at most the cap is one page) and offset page the members; "+
			"total the count of refs named. The answer carries an ETag over the page, each tree, each ambiguous, each "+
			"issue's status, author, ask_part and document_name included; If-None-Match answers 304. This answers no "+
			"edges: GET /api/v2/references reads one node's edges.", core.ReferenceTargetsMax, core.FootnoteDocumentsMax, core.ReferenceTargetsMax, core.ReferenceTargetsMax),
		Handler:  (&Server{Server: s}).listReferenceTargetsV2,
		Resource: "reference-targets", Kind: core.KindCollectionForAPI,
		Query:       referenceTargetsV2Query{},
		List:        core.ListBoundsForAPI{Default: core.ReferenceTargetsMax, Max: core.ReferenceTargetsMax},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[displaymodel.ReferenceTarget]{}},
		Refusals:    core.ListRefusals(referenceInvalidRefusal, core.ValuePastBoundRefusal, core.DocumentServiceDownRefusal),
		RefusalForm: core.RefusalProblem,
	}
})
