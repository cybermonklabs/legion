package api

import (
	"encoding/json"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// displayTreesHeader is what a caller sends to be given the display tree of every stored text in
// the answer, beside the markdown itself: `Dispatch-Trees: 1` and nothing else. The dashboard
// sets it on every request it makes (DispatchApiClient#answered); the command-line tool and every
// agent client send none, so their bytes are exactly what they were. Every tree field is
// omitempty, so the header is the only thing that puts one in a response.
const displayTreesHeader = "Dispatch-Trees"

// wantsDisplayTrees reports whether this request asked for the display trees.
func wantsDisplayTrees(r *http.Request) bool {
	return r.Header.Get(displayTreesHeader) == "1"
}

// varyOnDisplayTrees tells every cache between the browser and Dispatch that the body depends on
// the request's Dispatch-Trees header, so an answer given to the dashboard is never handed to the
// command-line tool or the other way round. Register wraps every mounted route in it rather than
// each handler that reads the header naming itself: a route that gains a tree field later cannot
// then forget the Vary, and a route that carries no stored text pays one constant header.
func varyOnDisplayTrees(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", displayTreesHeader)
		handler(w, r)
	}
}

// displayTreeBuilds and bodyDisplayTreeBuilds make one reading of one text at a time, in the
// latest mode and in the body mode. A request reads the texts the table held no tree of on several
// processors at once (buildDisplayTrees), and the display cache holds a tree only once it is
// built, so without these the goroutines of one read - and two readers of one text at once -
// would each parse it. The key is the text itself: one reading per text, which is what the cache
// is keyed by (its SHA-256 and the mode). The two modes a list is read in are a group each rather
// than one group keyed by the mode and the text, because that key would be a copy of a text that
// can be megabytes long, made for every build.
var (
	displayTreeBuilds     singleflight.Group
	bodyDisplayTreeBuilds singleflight.Group
)

// builtDisplayTree is the tree of a text whose sum its caller already holds, read in mode once
// however many goroutines want it. The version mode is read outside the singleflight: its one
// reader is a past version's own text, which no list repeats and no second shaper asks for at the
// same moment.
func builtDisplayTree(sum [32]byte, markdown string, mode pmdoc.DisplayMode) json.RawMessage {
	var builds *singleflight.Group
	switch mode {
	case pmdoc.DisplayLatest:
		builds = &displayTreeBuilds
	case pmdoc.DisplayBody:
		builds = &bodyDisplayTreeBuilds
	default:
		return pmdoc.DisplayJSONOf(sum, markdown, mode)
	}
	built, _, _ := builds.Do(markdown, func() (any, error) {
		return pmdoc.DisplayJSONOf(sum, markdown, mode), nil
	})
	tree, _ := built.(json.RawMessage)
	return tree
}

// displayExactJudgements makes one judgement of one text at a time (pmdoc.DisplayExact): the
// verdict cache holds a verdict only once it is made, so without this two requests that read one
// description at once, cold, would each parse it. The key is the text's SHA-256, which is what
// the verdict cache is keyed by.
var displayExactJudgements singleflight.Group

// judgedDisplayExact is whether Parse takes whole a text whose sum its caller already holds,
// judged once however many goroutines ask at the same moment.
func judgedDisplayExact(sum [32]byte, markdown string) bool {
	judged, _, _ := displayExactJudgements.Do(string(sum[:]), func() (any, error) {
		return pmdoc.DisplayExact(sum, markdown), nil
	})
	exact, _ := judged.(bool)
	return exact
}

// buildDisplayTrees reads the count texts of one request that the table held no tree of, each by
// its own index, on as many processors as the process may use. A read of a 200-comment issue
// after a restart reads 200 texts, each a markdown parse; one after another that is the whole
// cost of the read (the cold read's profile), and the processors sit idle. Each build writes
// only its own text's tree, so the answer's bytes and their order are what they were.
//
// A single text, and a process that may use one processor, are read where they stand: a
// goroutine would cost more than it saves.
func buildDisplayTrees(count int, build func(index int)) {
	workers := runtime.GOMAXPROCS(0)
	if count < 2 || workers < 2 {
		for index := range count {
			build(index)
		}
		return
	}
	if workers > count {
		workers = count
	}
	var wait sync.WaitGroup
	texts := make(chan int)
	for range workers {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for index := range texts {
				build(index)
			}
		}()
	}
	for index := range count {
		texts <- index
	}
	close(texts)
	wait.Wait()
}

// shapeBuilt shapes one row of a response that reads its texts where they stand rather than
// from the table: a write's own answer, which carries the text the request has just written and
// stores the tree of, and a cut or a piece of a stored text a read answers - an edge's excerpt, an
// Inbox row's subject, an ambiguous id's candidate first line, a string inside a handoff's body -
// which no writer stores a tree of. The shaping is the shaping every read uses, over a reader of
// its own that is resolved before the row is handed back (builtDisplayTrees).
func shapeBuilt(trees bool, shape func(reader *displayTreeReader)) {
	reader := builtDisplayTrees(trees)
	shape(reader)
	reader.resolve()
}

// The read shapes below are the dashboard's own view of a stored row: each embeds the row the
// whole deployment shares and shadows the fields whose text gains a tree, so the JSON keeps every
// key it had and gains `<field>_tree` beside each text. The tree never goes on the shared row
// itself, because an event payload carries that row and no payload gains a field; an event's own
// trees ride in the envelope's `trees` map instead (eventDisplayTrees).
//
// Each shape is built from its row by shape(reader), called once the row is final - after the
// part ids, the reach and everything else a read attaches - and before the request's reader is
// resolved, which is what fills every tree field at once. With no reader it only re-wraps what
// the row already held, so it answers the keys and the values the route wrote before this
// existed. The order of those keys is the row's own only where the shadowing field is its last:
// encoding/json writes an embedded row's fields first and the fields beside them after, so a
// shadowed field anywhere else moves to the end. A shape whose bytes keep the row's order
// declares the row's fields itself instead of embedding it (graphEdgeRead).

// askOptionRead is one answer choice with the trees of its label and description.
type askOptionRead struct {
	model.AskOption
	LabelTree       displaymodel.DisplayTree `json:"label_tree,omitempty"`
	DescriptionTree displaymodel.DisplayTree `json:"description_tree,omitempty"`
}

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

// rewriteWordingRead is model.TextWording as a read shows a rewrite's original wording: the same
// members in the same order, the question's tree beside the question and each option carrying the
// trees of its own texts. The tree stands here rather than on model.TextWording because
// ask.rewriting and ask.rewrite_failed carry that wording in their payloads, and no payload gains
// a tree field.
type rewriteWordingRead struct {
	Title    string                   `json:"title,omitempty"`
	Body     string                   `json:"body"`
	BodyTree displaymodel.DisplayTree `json:"body_tree,omitempty"`
	Options  []askOptionRead          `json:"options,omitempty"`
	Multiple bool                     `json:"multiple,omitempty"`
}

func (w *rewriteWordingRead) treeField(text texttrees.AskText) *displaymodel.DisplayTree {
	return askWordingTreeField(&w.BodyTree, w.Options, text)
}

// askRewriteRead is model.TextRewrite as a read and the Rewrite route's answer show it: the same
// members in the same order, its original wording read as rewriteWordingRead.
type askRewriteRead struct {
	State    string             `json:"state"`
	By       string             `json:"by"`
	At       time.Time          `json:"at"`
	Original rewriteWordingRead `json:"original"`
	Reason   string             `json:"reason,omitempty"`
}

func askRewriteReadOf(rewrite model.TextRewrite) askRewriteRead {
	original := rewrite.Original
	return askRewriteRead{
		State: rewrite.State, By: rewrite.By, At: rewrite.At, Reason: rewrite.Reason,
		Original: rewriteWordingRead{
			Title: original.Title, Body: original.Body,
			Options: askOptionReads(original.Options), Multiple: original.Multiple,
		},
	}
}

// register registers original, the wording read was made from, with reader. read must stand where
// it will still stand when reader resolves, for the reason displayTreeReader.text gives.
func (read *askRewriteRead) register(reader *displayTreeReader, original model.TextWording) {
	registerAskTexts(reader, texttrees.AskContent{Question: original.Body, Options: original.Options}, read.Original.treeField)
}

func newAskRewriteRead(rewrite *model.TextRewrite, reader *displayTreeReader) *askRewriteRead {
	if rewrite == nil {
		return nil
	}
	read := askRewriteReadOf(*rewrite)
	read.register(reader, rewrite.Original)
	return &read
}

// shapedAsk is an ask as the dashboard reads it: the ask, with the trees of its question,
// options, answer, resolution and the original wording of a rewrite. It is not called askRead,
// which is main's own name for the body GET /api/v1/asks/{id} answers (asks.go), exactly as
// shapedMessage is not called messageRead.
type shapedAsk struct {
	model.Ask
	Rewrite      *askRewriteRead                     `json:"rewrite,omitempty"`
	QuestionTree displaymodel.DisplayTree            `json:"question_tree,omitempty"`
	Options      []askOptionRead                     `json:"options"`
	Answer       *displaymodel.AskAnswerWithTree     `json:"answer"`
	Resolution   *displaymodel.AskResolutionWithTree `json:"resolution,omitempty"`
}

// shape rebuilds the shadowing fields from the ask they stand in front of, and registers each of
// its texts with the request's reader. The texts are texttrees.VisitAskTexts, the one walk this
// read, the event path and the background fill of the trees all make, and treeField says where
// each of them lands here: a text the walk gains that this shape has no field for is registered
// nowhere, which is what the agreement test refuses (ask_texts_test.go). The labels the answer
// chose are registered beside the walk (registerChosenLabels), since each is an option's label
// the walk already names.
func (a *shapedAsk) shape(reader *displayTreeReader) {
	a.Options = askOptionReads(a.Ask.Options)
	a.Answer = askAnswerWithTree(a.Ask.Answer)
	a.Resolution = nil
	if a.Ask.Resolution != nil {
		a.Resolution = &displaymodel.AskResolutionWithTree{AskResolution: *a.Ask.Resolution}
	}
	a.Rewrite = newAskRewriteRead(a.Ask.Rewrite, reader)
	registerAskTexts(reader, texttrees.AskContentOf(a.Ask), a.treeField)
	registerChosenLabels(reader, a.Answer)
}

// treeField is the field of this read that carries the tree of text, and nil for a text this
// read shows nowhere.
func (a *shapedAsk) treeField(text texttrees.AskText) *displaymodel.DisplayTree {
	switch text.Field {
	case texttrees.AskQuestionText:
		return &a.QuestionTree
	case texttrees.AskAnswerText:
		if a.Answer == nil {
			return nil
		}
		return &a.Answer.TextTree
	case texttrees.AskResolutionReasonText:
		if a.Resolution == nil {
			return nil
		}
		return &a.Resolution.ReasonTree
	default:
		return askOptionTreeField(a.Options, text)
	}
}

// registerAskTexts registers every stored text of content with reader, each against the field of
// the read that shows it (fieldOf). A text that read holds no field for - an answer on an edit's
// previous content, which only the ask itself carries - is registered nowhere and read nowhere.
//
// Each field must stand where it will still stand when the reader resolves, which is why every
// shadowing field is built before the walk and none of them is appended to afterwards.
func registerAskTexts(
	reader *displayTreeReader,
	content texttrees.AskContent,
	fieldOf func(texttrees.AskText) *displaymodel.DisplayTree,
) {
	texttrees.VisitAskTexts(content, func(text texttrees.AskText) {
		if field := fieldOf(text); field != nil {
			reader.text(field, text.Text)
		}
	})
}

// askOptionTreeField is the field of reads that carries text's tree, and nil for a text that is
// no option's or whose option these reads do not hold.
func askOptionTreeField(reads []askOptionRead, text texttrees.AskText) *displaymodel.DisplayTree {
	if text.Option < 0 || text.Option >= len(reads) {
		return nil
	}
	switch text.Field {
	case texttrees.AskOptionLabelText:
		return &reads[text.Option].LabelTree
	case texttrees.AskOptionDescriptionText:
		return &reads[text.Option].DescriptionTree
	default:
		return nil
	}
}

// askOptionReads is the options shaped to carry the trees of their label and description,
// keeping an absent list absent so a row that carried no options still writes null rather than
// an empty list. The trees themselves are registered by the walk over the ask or over the
// content an edit replaced (registerAskTexts).
func askOptionReads(options []model.AskOption) []askOptionRead {
	if options == nil {
		return nil
	}
	reads := make([]askOptionRead, len(options))
	for index, option := range options {
		reads[index] = askOptionRead{AskOption: option}
	}
	return reads
}

// newShapedAsk is one ask shaped for a response of its own: a write's answer, which reads its
// texts where they stand (shapeBuilt). A read of several asks shapes them through shapedAsks,
// over the request's own reader.
func newShapedAsk(ask model.Ask, trees bool) shapedAsk {
	read := shapedAsk{Ask: ask}
	shapeBuilt(trees, read.shape)
	return read
}

// shapedAsks is a list of asks shaped for the dashboard, an absent list staying absent.
func shapedAsks(asks []model.Ask, reader *displayTreeReader) []shapedAsk {
	if asks == nil {
		return nil
	}
	reads := make([]shapedAsk, len(asks))
	for index := range asks {
		reads[index].Ask = asks[index]
		reads[index].shape(reader)
	}
	return reads
}

// askAnswerReads is a thread's answers with the trees of their texts and of the labels each
// chose. An earlier answer can name an option the ask no longer holds, and its label's tree is
// read as every other's is.
func askAnswerReads(answers []model.AskAnswer, reader *displayTreeReader) []displaymodel.AskAnswerWithTree {
	if answers == nil {
		return nil
	}
	reads := make([]displaymodel.AskAnswerWithTree, len(answers))
	for index := range answers {
		reads[index] = displaymodel.AskAnswerWithTree{AskAnswer: answers[index]}
		reader.textOf(&reads[index].TextTree, answers[index].Text)
		registerChosenLabels(reader, &reads[index])
	}
	return reads
}

// askEditReads is an ask's recorded rewordings, each previous content carrying its trees.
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
		registerAskTexts(reader, texttrees.AskEditPreviousContent(edit.Previous), previous.treeField)
	}
	return reads
}

// treeField is the field of this previous content that carries the tree of text, and nil for a
// text an edit never carried away: the answer and the resolution are the ask's own.
func (p *askEditPreviousRead) treeField(text texttrees.AskText) *displaymodel.DisplayTree {
	return askWordingTreeField(&p.QuestionTree, p.Options, text)
}

// askWordingTreeField is the field of an earlier wording that carries the tree of text: the
// question's or an option's, and nil for an answer or a resolution, which no wording holds.
func askWordingTreeField(question *displaymodel.DisplayTree, options []askOptionRead, text texttrees.AskText) *displaymodel.DisplayTree {
	if text.Field == texttrees.AskQuestionText {
		return question
	}
	return askOptionTreeField(options, text)
}

// replyBlockRead is the block a reply answers, with the tree of the excerpt it stored.
type replyBlockRead struct {
	model.ReplyBlock
	TextTree displaymodel.DisplayTree `json:"text_tree,omitempty"`
}

// newReplyBlockRead is the block a reply answers shaped for the dashboard, nil for a reply that
// names none. The block is one of a comment, a message or an ask (replyBlockOwner), and its
// excerpt is read in the mode of that item (texttrees.ModeOfKind). The excerpt of a block of a
// comment's or a message's body is a piece of that body, so a U+FEFF it starts with is read as
// text (pmdoc.PieceMarkdown); that of a part of an ask is read as the whole text it is
// (itemBodyBlock).
func newReplyBlockRead(block *model.ReplyBlock, reader *displayTreeReader) *replyBlockRead {
	if block == nil {
		return nil
	}
	read := &replyBlockRead{ReplyBlock: *block}
	owner, excerpt := replyBlockOwner(block.Node), block.Text
	if itemBodyBlock(owner) {
		excerpt = pmdoc.PieceMarkdown(excerpt)
	}
	reader.textIn(texttrees.ModeOfKind(string(owner)), &read.TextTree, excerpt)
	return read
}

// shapedComment is a comment as the dashboard reads it: the comment, the tree of its body, and
// the block it answers carrying the tree of that block's excerpt. It is named as shapedMessage
// is, and for the same reason: commentRead is the body GET /api/v1/comments/{id} answers.
type shapedComment struct {
	model.Comment
	BodyTree   displaymodel.DisplayTree `json:"body_tree,omitempty"`
	ReplyBlock *replyBlockRead          `json:"reply_block"`
}

// shape rebuilds the shadowing fields from the comment and registers its texts with the
// request's reader: its body in the body mode (displayTreeReader.body), which draws an HTML
// comment as nothing, and the excerpt of the block it answers in the mode of the item holding that
// block (newReplyBlockRead).
func (c *shapedComment) shape(reader *displayTreeReader) {
	c.ReplyBlock = newReplyBlockRead(c.Comment.ReplyBlock, reader)
	reader.body(&c.BodyTree, c.Comment.Body)
}

// newShapedComment is one comment shaped for a response of its own, its texts read where they
// stand (shapeBuilt): the body in the body mode, the tree the write beside it stored.
func newShapedComment(comment model.Comment, trees bool) shapedComment {
	read := shapedComment{Comment: comment}
	shapeBuilt(trees, read.shape)
	return read
}

// shapedComments is a list of comments shaped for the dashboard, an absent list staying absent.
func shapedComments(comments []model.Comment, reader *displayTreeReader) []shapedComment {
	if comments == nil {
		return nil
	}
	reads := make([]shapedComment, len(comments))
	for index := range comments {
		reads[index].Comment = comments[index]
		reads[index].shape(reader)
	}
	return reads
}

// shapedMessage is a message as the dashboard reads it, shaped exactly as a comment is. It is not
// called messageRead, which is main's own name for the conversation this package answers at
// GET /api/v1/messages/{id} (messages.go), and which GET /api/v2/messages/{id} reshapes
// (messageThreadOf): both carry a Message field, so code written against one name under the
// other's meaning type-checks and decodes nothing (INFRA-635).
type shapedMessage struct {
	model.Message
	BodyTree   displaymodel.DisplayTree `json:"body_tree,omitempty"`
	ReplyBlock *replyBlockRead          `json:"reply_block"`
}

// shape rebuilds the shadowing fields from the message and registers its texts with the
// request's reader, each in its mode as a comment's are (shapedComment.shape).
func (m *shapedMessage) shape(reader *displayTreeReader) {
	m.ReplyBlock = newReplyBlockRead(m.Message.ReplyBlock, reader)
	reader.body(&m.BodyTree, m.Message.Body)
}

// newShapedMessage is one message shaped for a response of its own, its texts read where they
// stand (shapeBuilt): the body in the body mode, the tree the write beside it stored.
func newShapedMessage(message model.Message, trees bool) shapedMessage {
	read := shapedMessage{Message: message}
	shapeBuilt(trees, read.shape)
	return read
}

// shapedMessages is a list of messages shaped for the dashboard, an absent list staying absent.
func shapedMessages(messages []model.Message, reader *displayTreeReader) []shapedMessage {
	if messages == nil {
		return nil
	}
	reads := make([]shapedMessage, len(messages))
	for index := range messages {
		reads[index].Message = messages[index]
		reads[index].shape(reader)
	}
	return reads
}

// artifactReviewRead is one review of a document with the tree of the reason it gave.
type artifactReviewRead struct {
	model.ArtifactReview
	ReasonTree displaymodel.DisplayTree `json:"reason_tree,omitempty"`
}

// shape registers the review's reason with the request's reader, which fills ReasonTree for a
// caller that sent `Dispatch-Trees: 1` once it resolves.
func (a *artifactReviewRead) shape(reader *displayTreeReader) {
	reader.textOf(&a.ReasonTree, a.Reason)
}

// artifactReviewReads is a document's reviews shaped for the dashboard.
func artifactReviewReads(reviews []model.ArtifactReview, reader *displayTreeReader) []artifactReviewRead {
	if reviews == nil {
		return nil
	}
	reads := make([]artifactReviewRead, len(reviews))
	for index := range reviews {
		reads[index] = artifactReviewRead{ArtifactReview: reviews[index]}
		reads[index].shape(reader)
	}
	return reads
}

// artifactRead is a document as the dashboard reads it: the document, with its approval carrying
// the tree of that approval's reason.
type artifactRead struct {
	model.Artifact
	Approval *displaymodel.ArtifactApprovalWithTree `json:"approval,omitempty"`
}

// shape rebuilds the shadowing approval from the document it stands in front of and registers
// its reason with the request's reader. It runs where a route answers a reader rather than in
// attachApprovals, which every read of a document goes through, request or not: only a reader is
// shown the reason, and only one that asked for the trees.
func (a *artifactRead) shape(reader *displayTreeReader) {
	a.Approval = artifactApprovalWithTree(a.Artifact.Approval)
	if a.Approval != nil {
		reader.textOf(&a.Approval.ReasonTree, a.Approval.Reason)
	}
}

// newArtifactApprovalRead is one approval shaped for a response of its own: the answer of the
// call that wrote it, which reads its reason where it stands (shapeBuilt).
func newArtifactApprovalRead(approval model.ArtifactApproval, trees bool) displaymodel.ArtifactApprovalWithTree {
	read := displaymodel.ArtifactApprovalWithTree{ArtifactApproval: approval}
	shapeBuilt(trees, func(reader *displayTreeReader) {
		reader.textOf(&read.ReasonTree, approval.Reason)
	})
	return read
}

// artifactReads is a list of documents shaped for the dashboard, an absent list staying absent.
func artifactReads(artifacts []model.Artifact, reader *displayTreeReader) []artifactRead {
	if artifacts == nil {
		return nil
	}
	reads := make([]artifactRead, len(artifacts))
	for index := range artifacts {
		reads[index].Artifact = artifacts[index]
		reads[index].shape(reader)
	}
	return reads
}

// blockPinRead is a block reference pinned to a version, with the tree of the text that version
// held.
type blockPinRead struct {
	model.BlockPin
	TextTree displaymodel.DisplayTree `json:"text_tree,omitempty"`
}

// graphNodeRead is one end of a reference-graph edge as the dashboard reads it: the node, the
// tree of its own text, and the pin carrying the tree of the text it recorded. A reference's
// title is read from one of those trees, as an ask's and a comment's titles are read from theirs.
// The tree stands here and not on model.GraphNode because that row is the one the whole
// deployment shares (TestAnArtifactPayloadCarriesNoApprovalTreeThoughItsReadDoes), so every read
// that answers a node - a references read, a block link, a decision's links, an issue's
// references rows, the item a blocks read names - answers it through this shape.
type graphNodeRead struct {
	model.GraphNode
	TextTree displaymodel.DisplayTree `json:"text_tree,omitempty"`
	Pin      *blockPinRead            `json:"pin,omitempty"`
}

// shape rebuilds the shadowing pin from the node and registers both texts with the request's
// reader, each with the footnotes it calls that its document defines outside it where the node is
// a document's block (graphFootnotes, registerGraphText). Such a node's text and its pin's are the
// block's stored texts, whose lines after the first carry the prefix of the block's containers, a
// list item's indentation or a quote's `>`: each is registered with its prefix in prefixes taken
// off (withoutPrefix), which its read learned from the blocks holding the block
// (readGraphPrefixes), the node's from those the block stands in now and the pin's from those it
// stood in at the pinned version, so the tree is the one the block's document draws for it, or,
// where the read does not learn those blocks, from a typed block's closing fence, as the coverage
// and the results reads learn it (documentBlockPrefix). A block whose bytes stand at two or more
// starts that container syntax allows in its outermost container's text, where two of those starts
// write different prefixes, a block whose placement in that text passed what the request had left
// of placementWorkMax (containerIndex.place), and a pin at a version older than the graph store's
// parent tuples, which state none of the blocks that held it then, have their prefix from their
// document's parse instead, where the request reads that document (readGraphFootnotes). The
// footnotes are read from the texts as stored, which call the same labels. Every other node's
// prefixes are empty (readGraphPrefixes), and withoutPrefix answers a text with no prefix as it
// stands, so its texts are registered as they stand. Both texts are read in the node's mode
// (graphTextMode), a text of a block of a document, a comment or a message as the piece it is and
// every other text, such as a part of an ask or a run's words, as a whole text (registerGraphText).
func (n *graphNodeRead) shape(reader *displayTreeReader, footnotes graphFootnotes, prefixes graphPrefixes) {
	n.Pin = nil
	if pin := n.GraphNode.Pin; pin != nil {
		n.Pin = &blockPinRead{BlockPin: *pin}
		registerGraphText(reader, n.GraphNode, "", &n.Pin.TextTree, withoutPrefix(pin.Text, prefixes.pin), footnotes.pin)
	}
	registerGraphText(reader, n.GraphNode, "", &n.TextTree, withoutPrefix(n.GraphNode.Text, prefixes.node), footnotes.node)
}

// graphTextMode is the display mode the texts of node that a read of the reference graph draws are
// read in - its own text, its pin's, an edge's excerpt of it and the name an issue's references row
// gives it: the mode of the node's kind, and for a block the mode of the node holding it, its
// parent (texttrees.ModeOfKind).
func graphTextMode(node model.GraphNode) pmdoc.DisplayMode {
	kind := node.Kind
	if kind == "block" && node.Parent != nil {
		kind = node.Parent.Kind
	}
	return texttrees.ModeOfKind(kind)
}

// registerGraphText registers with reader, as field, the tree of markdown, a text of node that a
// read of the graph draws - its own text, its pin's, the excerpt of it cut at the block blockID,
// or its name - read in node's mode (graphTextMode) with source beside it (registerBlockTree),
// a piece where graphTextPiece says it is one.
func registerGraphText(reader *displayTreeReader, node model.GraphNode, blockID string, field *displaymodel.DisplayTree, markdown string, source blockTreeSource) {
	source.piece = graphTextPiece(node, blockID)
	registerBlockTree(reader, graphTextMode(node), field, markdown, source)
}

// graphTextPiece is whether a text of node that a read of the graph draws, cut at the block
// blockID, is cut from inside a whole text, a piece (blockTreeSource.piece): a text of a
// document's block (graphDocumentBlock), cut from its document's markdown, and of a block of a
// comment's or a message's body (itemBodyBlock), whose parent is that item. Every other text such
// a read draws is a whole text read from its start, whose leading U+FEFF is the byte order mark a
// read drops: a part of an ask, a finding of a lens, a run's words, the head of an item's text
// and a name.
func graphTextPiece(node model.GraphNode, blockID string) bool {
	_, ofDocument := graphDocumentBlock(node, blockID)
	return ofDocument || node.Kind == "block" && node.Parent != nil && itemBodyBlock(refs.ItemKind(node.Parent.Kind))
}

// shapeNodeRead shapes node into *read, one node of a list as the dashboard reads it: the node
// at the end of an edge, of a block link, of a decision's link or of an issue's references row,
// and the item a blocks read names. Such a node carries no text of its own - refs.resolveNodes
// sets neither Text nor Pin, and the text it reads of a node goes into the edge's excerpt
// instead (refs/graph.go) - so it calls no footnote and carries no container prefix; its texts
// are registered all the same, so a read that starts answering one answers its tree with it.
//
// The caller hands over the address its answer carries - a row of a list it no longer appends
// to, or a field of the read it is building - because the reader fills the field it was given
// and not a copy of it (displayTreeReader.text).
func shapeNodeRead(read *graphNodeRead, node model.GraphNode, reader *displayTreeReader) {
	read.GraphNode = node
	read.shape(reader, graphFootnotes{}, graphPrefixes{})
}

// newGraphNodePointerRead is shapeNodeRead for a node a row may not hold at all, nil staying
// nil. The value it answers is shaped on the heap, where it still stands when the reader
// resolves.
func newGraphNodePointerRead(node *model.GraphNode, reader *displayTreeReader) *graphNodeRead {
	if node == nil {
		return nil
	}
	read := &graphNodeRead{}
	shapeNodeRead(read, *node, reader)
	return read
}

// itemBlocksRead is a comment's or a message's blocks as the dashboard reads it: the item node
// carrying the trees of its text and its pin's, and every block carrying the tree of its own
// text. It declares displaymodel.ItemBlocks' fields in that row's own order, as graphEdgeRead
// declares the edge's, so an answer without the trees header is the bytes displaymodel.ItemBlocks
// writes.
type itemBlocksRead struct {
	Item     graphNodeRead            `json:"item"`
	Revision *int                     `json:"revision,omitempty"`
	Indexed  bool                     `json:"indexed"`
	Blocks   []displaymodel.ItemBlock `json:"blocks"`
}

// shapeItemBlocks shapes blocks into *read, a blocks read for the dashboard, every text
// registered with the request's reader. A block of an item is no document's block, so it
// carries no container prefix and calls no footnote its document defines outside it. The caller
// hands over the address its answer carries, for shapeNodeRead's reason.
//
// Each block's text is a piece of a comment's or a message's body, so it is read in that item's
// own mode (graphTextMode), the body mode: a block holding the `<!-- legion: … -->` footer an
// agent appends draws as the body it was cut from draws it, which is as nothing. It is read as a
// piece (pmdoc.PieceMarkdown), as newReplyBlockRead reads the excerpt of such a block: a U+FEFF
// it starts with is text inside the body, not the byte order mark a whole text's read drops.
func shapeItemBlocks(read *itemBlocksRead, blocks displaymodel.ItemBlocks, reader *displayTreeReader) {
	read.Revision, read.Indexed, read.Blocks = blocks.Revision, blocks.Indexed, blocks.Blocks
	shapeNodeRead(&read.Item, blocks.Item, reader)
	mode := graphTextMode(blocks.Item)
	for index := range read.Blocks {
		reader.textIn(mode, &read.Blocks[index].TextTree, pmdoc.PieceMarkdown(read.Blocks[index].Text))
	}
}

// blockLinkRead is one link from a block of one document to a block of another as the dashboard
// reads it: the link, with both block nodes carrying the trees of their texts. It declares
// model.BlockLink's fields in the link's own order, as graphEdgeRead declares the edge's.
type blockLinkRead struct {
	Kind           string        `json:"kind"`
	From           graphNodeRead `json:"from"`
	To             graphNodeRead `json:"to"`
	CreatedAt      time.Time     `json:"created_at"`
	CreatedVersion int           `json:"created_version"`
}

// blockLinksRead is what GET /api/v1/block-links answers: model.BlockLinks' fields in its own
// order, the two documents and every link shaped to carry their nodes' trees.
type blockLinksRead struct {
	From  graphNodeRead   `json:"from"`
	To    graphNodeRead   `json:"to"`
	Links []blockLinkRead `json:"links"`
}

// blockLinkReads is the links shaped for the dashboard, an absent list staying absent and an
// empty one empty. The list is made whole before any text is registered, since each tree field
// must stand where it will still stand when reader resolves.
func blockLinkReads(links []model.BlockLink, reader *displayTreeReader) []blockLinkRead {
	if links == nil {
		return nil
	}
	reads := make([]blockLinkRead, len(links))
	for index := range links {
		link := &links[index]
		reads[index] = blockLinkRead{
			Kind: link.Kind, CreatedAt: link.CreatedAt, CreatedVersion: link.CreatedVersion,
		}
	}
	for index := range links {
		shapeNodeRead(&reads[index].From, links[index].From, reader)
		shapeNodeRead(&reads[index].To, links[index].To, reader)
	}
	return reads
}

// decisionLinkRead is one link a decision's blocks hold as the dashboard reads it: the link,
// with the block it reaches carrying the tree of its text. It declares model.DecisionLink's
// fields in the link's own order, as blockLinkRead declares the block link's.
type decisionLinkRead struct {
	FromBlock        string        `json:"from_block"`
	To               graphNodeRead `json:"to"`
	CreatedVersion   int           `json:"created_version"`
	CreatedAt        time.Time     `json:"created_at"`
	Stale            bool          `json:"stale"`
	ChangedSinceTie  bool          `json:"changed_since_tie"`
	Event            *int64        `json:"event,omitempty"`
	TextChangedEvent *int64        `json:"text_changed_event,omitempty"`
	TextChangedAt    *time.Time    `json:"text_changed_at,omitempty"`
}

// decisionRead is one decision as the dashboard reads it: the decision, which carries the tree
// of its own text already (displaymodel.Decision.TextTree), with its links shaped to carry the
// trees of the blocks they reach. The shadowing list stands after the decision's own members, as
// every embedding read shape's does.
type decisionRead struct {
	displaymodel.Decision
	Links []decisionLinkRead `json:"links"`
}

// decisionLinkReads copies links into the dashboard's read shape, an absent list staying absent,
// ready for the caller to register each link's target node with a display-tree reader.
func decisionLinkReads(links []model.DecisionLink) []decisionLinkRead {
	if links == nil {
		return nil
	}
	reads := make([]decisionLinkRead, len(links))
	for index := range links {
		link := &links[index]
		reads[index] = decisionLinkRead{
			FromBlock: link.FromBlock, To: graphNodeRead{GraphNode: link.To},
			CreatedVersion: link.CreatedVersion, CreatedAt: link.CreatedAt, Stale: link.Stale,
			ChangedSinceTie: link.ChangedSinceTie, Event: link.Event,
			TextChangedEvent: link.TextChangedEvent, TextChangedAt: link.TextChangedAt,
		}
	}
	return reads
}

// decisionReads is a read's decisions shaped for the dashboard, an absent list staying absent.
// It runs after the request's reader has resolved, so each decision's own tree
// (displaymodel.Decision.TextTree) is already filled where the read registered it and the rows
// here carry it. The block a link reaches carries no text of its own (shapeNodeRead), so its tree
// is read where it stands (shapeBuilt) and asked of no table.
func decisionReads(decisions []displaymodel.Decision, trees bool) []decisionRead {
	if decisions == nil {
		return nil
	}
	reads := make([]decisionRead, len(decisions))
	for index := range decisions {
		reads[index] = decisionRead{Decision: decisions[index], Links: decisionLinkReads(decisions[index].Links)}
	}
	shapeBuilt(trees, func(reader *displayTreeReader) {
		for index := range reads {
			for at := range reads[index].Links {
				shapeNodeRead(&reads[index].Links[at].To, decisions[index].Links[at].To, reader)
			}
		}
	})
	return reads
}

// outgoingReferenceRead is one item a document cites as the dashboard reads it: the edge, with
// the cited document carrying the tree of its approval's reason. It declares
// model.OutgoingReference's fields in that row's own order, as graphEdgeRead declares the
// edge's, so an answer without the trees header is the bytes model.OutgoingReference writes.
type outgoingReferenceRead struct {
	Kind     string        `json:"kind"`
	ToID     string        `json:"to_id"`
	Artifact *artifactRead `json:"artifact,omitempty"`
}

// artifactReferencesRead is what GET /api/v1/artifacts/{id}/references answers: the items the
// document cites, each cited document carrying the tree of its approval's reason, and the items
// that cite it, each carrying the tree of its excerpt (displaymodel.ReferencedByWithTree).
type artifactReferencesRead struct {
	Outgoing     []outgoingReferenceRead             `json:"outgoing"`
	ReferencedBy []displaymodel.ReferencedByWithTree `json:"referenced_by"`
}

// outgoingReferenceReads is the cited items shaped for the dashboard, each cited document's
// approval reason registered with the request's reader: the reason is a stored text, whose tree
// the review that wrote it stored.
func outgoingReferenceReads(outgoing []model.OutgoingReference, reader *displayTreeReader) []outgoingReferenceRead {
	reads := make([]outgoingReferenceRead, len(outgoing))
	for index := range outgoing {
		edge := &outgoing[index]
		reads[index] = outgoingReferenceRead{Kind: edge.Kind, ToID: edge.ToID}
		if edge.Artifact == nil {
			continue
		}
		reads[index].Artifact = &artifactRead{Artifact: *edge.Artifact}
		reads[index].Artifact.shape(reader)
	}
	return reads
}

// registerBacklinkExcerpts registers each backlink's excerpt with reader. An excerpt is a cut of
// a stored text - the head of the citing item's text or of the block holding the mention
// (refs.ReferencedBy) - which no writer stores a tree of, so it is read where it stands
// (shapeBuilt) and stored nowhere, as an edge's excerpt is (graphEdgeReads). Each is read in the
// mode of the item it was cut from, the kind the row itself names (texttrees.ModeOfKind), so the
// head of a comment that ends in an agent's footer draws as that comment draws it.
func registerBacklinkExcerpts(rows []displaymodel.ReferencedByWithTree, trees bool) {
	shapeBuilt(trees, func(reader *displayTreeReader) {
		for index := range rows {
			reader.textIn(texttrees.ModeOfKind(rows[index].Kind), &rows[index].ExcerptTree, rows[index].Excerpt)
		}
	})
}

// graphExcerptRead is the excerpt an edge shows, with the tree of its text. Every excerpt that
// has a text carries one, a name's as well as a body's head: the head of a block, of an ask, a
// comment or a message, or a document's mention at the block holding it, is drawn through the
// renderer from this tree, and an issue's title, a document's name and a component's title
// (refs.Edges) are drawn as the characters they are, so their tree is sent and never read. One
// rule for every excerpt keeps the answer's own promise that a text with a `_tree` beside it
// always has it, which the dashboard's recordings hold every answer to.
type graphExcerptRead struct {
	model.GraphExcerpt
	TextTree displaymodel.DisplayTree `json:"text_tree,omitempty"`
}

// graphEdgeRead is one edge of a reference-graph read as the dashboard reads it: the edge, with
// its excerpt carrying the tree of the excerpt's text. It declares model.GraphEdge's fields in
// the edge's own order rather than embedding the edge and shadowing its excerpt, which would
// write `excerpt` after `created_at` and `source_seq` for every caller (the read shapes above):
// so an answer without the trees header is the bytes model.GraphEdge writes, and one with it
// differs only by the `text_tree` inside each excerpt.
type graphEdgeRead struct {
	Kind      string            `json:"kind"`
	Direction string            `json:"direction"`
	Node      graphNodeRead     `json:"node"`
	Block     *graphNodeRead    `json:"block,omitempty"`
	Excerpt   *graphExcerptRead `json:"excerpt,omitempty"`
	CreatedAt time.Time         `json:"created_at"`
	SourceSeq *int64            `json:"source_seq"`
}

// graphEdgeReads is a read's edges shaped for the dashboard, an absent list staying absent, each
// excerpt's tree read where it stands for a caller that asked for the trees (shapeBuilt). An
// excerpt is a cut - the head of a block's or a node's text (refs.BlockExcerpt, refs.Edges) - or
// a name, which no writer stores a tree of: registered with the request's reader it would be
// asked of the table and stored there, one row for every distinct excerpt that no reader of a
// stored text ever takes. An excerpt of a document's block is read with the footnotes it calls
// that its document defines outside the block, its source in excerpts under the edge's index
// (graphFootnotes, registerBlockTree). Being a cut, such an excerpt can stop inside a block whose
// end the cut leaves out, a fenced code block among them, which then holds the stand-in
// definitions read after it: that excerpt keeps the tree of its text alone (registerBlockTree),
// so every excerpt with a text carries a tree (graphExcerptRead). Each excerpt is read in the mode
// of the node it was cut from, the edge's node (graphTextMode): one cut from a document's block
// or from a block of a comment's or a message's body as a piece, and the head of a node's own
// text and a name as the whole text it starts (registerGraphText). An excerpt whose index hidden
// names leaves out of its tree the task-form comments at the Starts it lists
// (graph_excerpt_comments.go): its tree is read where it stands, a piece spelled as one, with
// those nodes taken out (excerptTreeWithout), and its text keeps every byte.
func graphEdgeReads(edges []refs.Edge, trees bool, excerpts map[int]blockTreeSource, hidden map[int][]int) []graphEdgeRead {
	if edges == nil {
		return nil
	}
	reads := make([]graphEdgeRead, len(edges))
	shapeBuilt(trees, func(reader *displayTreeReader) {
		for index := range edges {
			edge, read := &edges[index], &reads[index]
			*read = graphEdgeRead{
				Kind: edge.Kind, Direction: edge.Direction,
				CreatedAt: edge.CreatedAt, SourceSeq: edge.SourceSeq,
			}
			shapeNodeRead(&read.Node, edge.Node, reader)
			read.Block = newGraphNodePointerRead(edge.Block, reader)
			if edge.Excerpt == nil {
				continue
			}
			read.Excerpt = &graphExcerptRead{GraphExcerpt: *edge.Excerpt}
			if left := hidden[index]; reader != nil && len(left) > 0 {
				read.Excerpt.TextTree = excerptTreeWithout(graphTextMode(edge.Node), edge.Excerpt.Text,
					graphTextPiece(edge.Node, edge.Excerpt.BlockID), excerpts[index], left)
				continue
			}
			registerGraphText(reader, edge.Node, edge.Excerpt.BlockID, &read.Excerpt.TextTree, edge.Excerpt.Text, excerpts[index])
		}
	})
	return reads
}

// graphReferencesRead is what GET /api/v1/references answers, and the read GET /api/v2/references
// pages (readReferences, referencesV2): the queried node and every edge shaped to carry their
// trees.
type graphReferencesRead struct {
	Node  graphNodeRead   `json:"node"`
	Edges []graphEdgeRead `json:"edges"`
	// UnknownKinds is model.GraphReferences' own member, kept here because this shape answers
	// that route now: the edge kinds this build does not know, which a newer build wrote while
	// two builds serve one database.
	UnknownKinds []string `json:"unknown_kinds,omitempty"`
}

// referenceLinkRead is one row of an issue's references read as the dashboard reads it: the row,
// with the tree of its name. It declares model.ReferenceLink's fields in the row's own order, as
// graphEdgeRead declares the edge's, and the tree after them, so an answer without the trees
// header is the bytes model.ReferenceLink writes, and one with it differs only by the `name_tree`
// that closes each row.
type referenceLinkRead struct {
	Node     graphNodeRead            `json:"node"`
	Name     string                   `json:"name"`
	Kinds    []string                 `json:"kinds"`
	Via      model.ReferenceVia       `json:"via"`
	NameTree displaymodel.DisplayTree `json:"name_tree,omitempty"`
}

// referenceMemberRead is one document of an issue's references read as the dashboard reads it:
// the row, with the document carrying the tree of its approval's reason. It declares
// model.ReferenceMember's fields in the row's own order, as referenceLinkRead declares the
// link's.
type referenceMemberRead struct {
	Artifact artifactRead       `json:"artifact"`
	Kind     string             `json:"kind,omitempty" enum:"artifact,lens"`
	Address  string             `json:"address,omitempty"`
	Depth    int                `json:"depth"`
	Via      model.ReferenceVia `json:"via"`
}

// issueReferencesRead is what GET /api/v1/issues/{key}/references answers: model.IssueReferences'
// fields in its own order, each member's document carrying the tree of its approval's reason and
// each row of links and linked_from the tree of its name.
type issueReferencesRead struct {
	Members    []referenceMemberRead `json:"members"`
	Truncated  bool                  `json:"truncated"`
	Links      []referenceLinkRead   `json:"links"`
	LinkedFrom []referenceLinkRead   `json:"linked_from"`
}

// referenceMemberReads is the members shaped to carry each document's approval reason, an absent
// list staying absent. The list is made whole before any reason is registered, since each tree
// field must stand where it will still stand when reader resolves.
func referenceMemberReads(members []model.ReferenceMember, reader *displayTreeReader) []referenceMemberRead {
	if members == nil {
		return nil
	}
	reads := make([]referenceMemberRead, len(members))
	for index := range members {
		reads[index] = referenceMemberRead{
			Artifact: artifactRead{Artifact: members[index].Artifact},
			Kind:     members[index].Kind,
			Address:  members[index].Address,
			Depth:    members[index].Depth,
			Via:      members[index].Via,
		}
	}
	for index := range reads {
		reads[index].Artifact.shape(reader)
	}
	return reads
}

// newIssueReferencesRead is an issue's references read shaped for the dashboard. Each row's name
// is read into its tree where it stands for a caller that asked for the trees (shapeBuilt): a
// name is the words the graph read shows for the far node (refs.Closure) - a document's name, an
// issue's title, or the head of an item's text - a cut no writer stores a tree of, so it is read
// as graphEdgeReads reads an excerpt, in the mode of its node, and stored nowhere. Each member's
// approval reason is a stored text instead, whose tree the review that wrote it stored, so it
// goes through the request's own reader.
func newIssueReferencesRead(references model.IssueReferences, reader *displayTreeReader, trees bool) issueReferencesRead {
	read := issueReferencesRead{Members: referenceMemberReads(references.Members, reader), Truncated: references.Truncated}
	shapeBuilt(trees, func(built *displayTreeReader) {
		read.Links = referenceLinkReads(references.Links, built)
		read.LinkedFrom = referenceLinkReads(references.LinkedFrom, built)
	})
	return read
}

// referenceLinkReads is rows shaped to carry each name's tree, an absent list staying absent and
// an empty one empty. A block's name is its excerpt, a piece of the text the block is cut from
// where the block is a document's, a comment's or a message's, and every other name is read as
// the whole text it is (registerGraphText). The list is made whole before any name is
// registered, since each tree field must stand where it will still stand when reader resolves.
func referenceLinkReads(rows []model.ReferenceLink, reader *displayTreeReader) []referenceLinkRead {
	if rows == nil {
		return nil
	}
	reads := make([]referenceLinkRead, len(rows))
	for index, row := range rows {
		reads[index] = referenceLinkRead{Name: row.Name, Kinds: row.Kinds, Via: row.Via}
	}
	for index := range reads {
		shapeNodeRead(&reads[index].Node, rows[index].Node, reader)
		registerGraphText(reader, rows[index].Node, "", &reads[index].NameTree, reads[index].Name, blockTreeSource{})
	}
	return reads
}

// architectureComponentRead is one component of the model with the tree of the prose its
// source's files declare it with.
type architectureComponentRead struct {
	model.ArchitectureTreeComponent
	ProseTree displaymodel.DisplayTree `json:"prose_tree,omitempty"`
}

// architectureTreeRead is what GET /api/v1/projects/{key}/architecture and GET
// /api/v2/projects/{key}/architecture answer (getArchitectureTreeV2): the tree, with every
// component shaped to carry the tree of its prose and every Not architectural row the tree
// of its reason (architectureTreeNoneRead). The other side lists name issues and carry no text.
// It embeds model.ArchitectureTree, so the document still declares the model's own component and
// row beside the shaped ones, which a client of the model imports. The three shadows are
// declared in the order the route has always written them - the Not architectural rows, the
// retired links, then the components, which the first shaping already moved to the end - so an
// answer to a caller that asked for no trees keeps its bytes. RetiredLinks carries no text of its
// own: it is shadowed only to keep its place after the rows.
type architectureTreeRead struct {
	model.ArchitectureTree
	NotArchitectural []architectureTreeNoneRead      `json:"not_architectural"`
	RetiredLinks     []model.ArchitectureTreeRetired `json:"retired_links"`
	Components       []architectureComponentRead     `json:"components"`
}

// handoffRead is a handoff as the dashboard reads it: the handoff, with the tree of every text
// its card draws from the body.
type handoffRead struct {
	model.Handoff
	// FieldTrees is the tree of each string the card draws from the body, keyed by that string's
	// JSON Pointer into the body (RFC 6901): `/summary` for a top-level field, `/proof/0` for the
	// first entry of a `proof` list, a `~` or a `/` in a field's name written `~0` or `~1` - the
	// rows handoffFields splits the body into (web/src/features/conversation/conversation-model.ts).
	// So a field named `proof.0` (`/proof.0`) and the first proof entry (`/proof/0`) never share a
	// key. A value that is no string - a number, a boolean, null, an object, a list other than
	// proof, or an entry of proof that is no string - is drawn as the JSON it is and has none, as
	// an empty string has none. The root's pointer "" is the whole body, sent only when the body
	// is not a JSON object, which the card then draws whole; the API refuses such a body
	// (createHandoff), so one is a body written before that rule.
	FieldTrees map[string]displaymodel.DisplayTree `json:"field_trees,omitempty"`
}

// handoffProofField is the body field whose list the card splits into one row per entry.
const handoffProofField = "proof"

// handoffPointerToken writes a field's name as one reference token of a JSON Pointer (RFC 6901):
// each `~` as `~0` and each `/` as `~1`, in one pass, so the `~` an escape writes is never escaped
// again.
var handoffPointerToken = strings.NewReplacer("~", "~0", "/", "~1")

// shape registers each string of the body with reader, each filling its own key of FieldTrees
// (shapeHandoffBody).
func (h *handoffRead) shape(reader *displayTreeReader) {
	shapeHandoffBody(reader, h.Body, &h.FieldTrees)
}

// shapeHandoffBody registers each string of body, a handoff's body, with reader, each filling its
// own key of *trees, which it empties first: the field trees of a handoff read whole (handoffRead)
// and of each row of GET /api/v2/issues/{key}/handoffs that carries its body (handoffV2). With no
// reader the body is not decoded at all: only a caller that asked for the trees pays for reading
// it.
func shapeHandoffBody(reader *displayTreeReader, body string, trees *map[string]displaymodel.DisplayTree) {
	*trees = nil
	if reader == nil {
		return
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &fields); err != nil || fields == nil {
		registerHandoffText(reader, trees, "", body)
		return
	}
	for name, value := range fields {
		pointer := "/" + handoffPointerToken.Replace(name)
		if name == handoffProofField && len(value) > 0 && value[0] == '[' {
			var entries []json.RawMessage
			if json.Unmarshal(value, &entries) == nil {
				for index, entry := range entries {
					registerHandoffString(reader, trees, pointer+"/"+strconv.Itoa(index), entry)
				}
			}
			continue
		}
		registerHandoffString(reader, trees, pointer, value)
	}
}

// registerHandoffString registers the text value holds to fill *trees under pointer, when value is
// a JSON string.
func registerHandoffString(reader *displayTreeReader, trees *map[string]displaymodel.DisplayTree, pointer string, value json.RawMessage) {
	if len(value) == 0 || value[0] != '"' {
		return
	}
	var text string
	if json.Unmarshal(value, &text) == nil {
		registerHandoffText(reader, trees, pointer, text)
	}
}

// registerHandoffText registers text to fill *trees under pointer. A map's values have no
// address, so the tree is handed over rather than pointed at (displayTreeReader.textInto).
func registerHandoffText(reader *displayTreeReader, trees *map[string]displaymodel.DisplayTree, pointer, text string) {
	reader.textInto(func(tree json.RawMessage) {
		if *trees == nil {
			*trees = make(map[string]displaymodel.DisplayTree)
		}
		(*trees)[pointer] = displaymodel.DisplayTree(tree)
	}, text)
}

// newAskAnswerWithTree is an answer a read gives with the trees of its text and of the labels it
// chose, nil where nobody answered. A search hit's ask reads one. An ask read shapes its own
// answer through askAnswerWithTree instead and registers that text with
// the rest of the ask's (shapedAsk.shape), so the one walk names every text of an ask exactly
// once.
func newAskAnswerWithTree(answer *model.AskAnswer, reader *displayTreeReader) *displaymodel.AskAnswerWithTree {
	read := askAnswerWithTree(answer)
	if read != nil {
		reader.textOf(&read.TextTree, answer.Text)
		registerChosenLabels(reader, read)
	}
	return read
}

// askAnswerWithTree is that same shape with no tree registered, for a caller that registers the
// answer's texts itself.
func askAnswerWithTree(answer *model.AskAnswer) *displaymodel.AskAnswerWithTree {
	if answer == nil {
		return nil
	}
	return &displaymodel.AskAnswerWithTree{AskAnswer: *answer}
}

func artifactApprovalWithTree(approval *model.ArtifactApproval) *displaymodel.ArtifactApprovalWithTree {
	if approval == nil {
		return nil
	}
	return &displaymodel.ArtifactApprovalWithTree{ArtifactApproval: *approval}
}

// newAskResolutionWithTree is why an ask no longer needs an answer, with the tree of that
// reason, and nil where no resolution settled it. A search hit's ask reads one. An ask read
// shapes its own resolution and registers that reason with the rest of the ask's texts
// (shapedAsk.shape), so the one walk names every text of an ask exactly once.
// Dispatch's own words on a decline are no stored text and carry no tree.
func newAskResolutionWithTree(resolution *model.AskResolution, reader *displayTreeReader) *displaymodel.AskResolutionWithTree {
	if resolution == nil {
		return nil
	}
	read := &displaymodel.AskResolutionWithTree{AskResolution: *resolution}
	reader.text(&read.ReasonTree, resolution.Reason)
	return read
}

// registerChosenLabels registers each label answer chose with reader, each filling the entry of
// SelectedTrees at its own index, so the page draws a chosen option from the tree of exactly the
// label beside it and never parses one.
//
// The reader is the request's own, the one that copies a stored text's tree from the table and
// stores what the table did not hold, because a label is a stored text and no cut of one: it is
// the whole label of an option the ask held when it was answered (selectedOptions), and an
// option's label is a text the table keeps a tree of - stored by the API's write of the ask
// (texttrees.AskWrittenTexts, at its creation and at each edit) and by the background fill of
// every ask's row (texttreefill). So the read copies the bytes the option's own tree was read
// from, and a label of an option the ask has since renamed or removed, which a reader of an
// earlier answer has no other tree for, is read the same way. The label is no text of the walk
// (texttrees.VisitAskTexts): the walk names the option it is the label of.
//
// Every answer a read gives carries the list, the ask's own current answer too, so a reader of an
// answer is never handed a chosen label without its tree. With no reader the list stays nil and
// is left out, so a caller that asked for no trees reads the bytes it read before; it is made
// whole before any entry is registered, because each entry must stand where it will stand when
// the reader resolves.
func registerChosenLabels(reader *displayTreeReader, answer *displaymodel.AskAnswerWithTree) {
	if answer == nil {
		return
	}
	registerSelectedLabels(reader, answer.Selected, &answer.SelectedTrees)
}

// registerSelectedLabels registers each label of selected with reader, each filling the entry
// of *trees at its own index: the labels one answer chose, wherever the read carries them - an
// answer a read gives (registerChosenLabels), an ask entry of a document's text (shapeTextAsks)
// and a row of the session answers (shapeSessionAnswers). Each is a stored text, read as
// registerChosenLabels says.
//
// With no reader, and for an answer that chose nothing, the list stays as it stood, so a caller
// that asked for no trees reads the bytes it read before. It is made whole before any entry is
// registered, because each entry must stand where it will stand when the reader resolves.
func registerSelectedLabels(reader *displayTreeReader, selected []string, trees *[]displaymodel.DisplayTree) {
	if reader == nil || len(selected) == 0 {
		return
	}
	*trees = make([]displaymodel.DisplayTree, len(selected))
	for index, label := range selected {
		reader.text(&(*trees)[index], label)
	}
}
