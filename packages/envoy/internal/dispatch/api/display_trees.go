package api

import (
	"context"
	"encoding/json"
	"log/slog"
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
	displayTreeBuilds     = make(map[pmdoc.DisplayGrammar]*singleflight.Group)
	bodyDisplayTreeBuilds = make(map[pmdoc.DisplayGrammar]*singleflight.Group)
	displayTreeBuildsMu   sync.Mutex
)

// builtDisplayTree is the tree of a text whose sum its caller already holds, read in mode once
// however many goroutines want it. The version mode is read outside the singleflight: its one
// reader is a past version's own text, which no list repeats and no second shaper asks for at the
// same moment.
func builtDisplayTree(sum [32]byte, markdown string, mode pmdoc.DisplayMode, grammar pmdoc.DisplayGrammar) json.RawMessage {
	var groups map[pmdoc.DisplayGrammar]*singleflight.Group
	switch mode {
	case pmdoc.DisplayLatest:
		groups = displayTreeBuilds
	case pmdoc.DisplayBody:
		groups = bodyDisplayTreeBuilds
	default:
		return grammar.DisplayJSONOf(sum, markdown, mode)
	}
	displayTreeBuildsMu.Lock()
	builds := groups[grammar]
	if builds == nil {
		builds = &singleflight.Group{}
		groups[grammar] = builds
	}
	displayTreeBuildsMu.Unlock()
	built, _, _ := builds.Do(markdown, func() (any, error) {
		return grammar.DisplayJSONOf(sum, markdown, mode), nil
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
// stores the tree of, and a cut or a piece of a stored text a read answers - an ambiguous id's
// candidate first line, a string inside a handoff's body - which no writer stores a tree of. The
// shaping is the shaping every read uses, over a reader of its own that is resolved before the row
// is handed back (builtDisplayTrees). A row that may hold a copy of a block ask's question or
// answer part, as an edge's excerpt and an Inbox row's subject may, is shaped by shapeSourced.
func shapeBuilt(trees bool, shape func(reader *displayTreeReader)) {
	reader := builtDisplayTrees(trees)
	shape(reader)
	// This built-only reader has no authoritative source service that can fail.
	_ = reader.resolve()
}

// sourcedDisplayTrees is builtDisplayTrees for a row whose texts may hold a copy of a block ask's
// question or answer part, which draws from the ask's row, its document and the label renderings
// its answer stored (askCopy): a reader of those sources that reads no table and stores none, nil
// where trees is false. A failed read of those sources is logged and draws each copy as the flat
// text it is, but where the request has ended, which fails the read (drawsFromRows).
func (s *server) sourcedDisplayTrees(ctx context.Context, trees bool) *displayTreeReader {
	if !trees {
		return nil
	}
	return &displayTreeReader{sources: s, ctx: ctx, mode: pmdoc.DisplayLatest}
}

// shapeSourced is shapeBuilt over a reader of the sources of a block ask's texts
// (sourcedDisplayTrees), answering that reader's failure.
func (s *server) shapeSourced(ctx context.Context, trees bool, shape func(reader *displayTreeReader)) error {
	reader := s.sourcedDisplayTrees(ctx, trees)
	shape(reader)
	return reader.resolve()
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

// askResolutionRead is why an ask no longer needs an answer, with the tree of that reason.
type askResolutionRead struct {
	model.AskResolution
	ReasonTree displaymodel.DisplayTree `json:"reason_tree,omitempty"`
}

// shapedAsk is an ask as the dashboard reads it: the ask, with the trees of its question, of
// each option, of its answer's text and of its resolution's reason. It is not called askRead,
// which is main's own name for the body GET /api/v1/asks/{id} answers (asks.go), exactly as
// shapedMessage is not called messageRead.
type shapedAsk struct {
	model.Ask
	QuestionTree displaymodel.DisplayTree        `json:"question_tree,omitempty"`
	Options      []askOptionRead                 `json:"options"`
	Answer       *displaymodel.AskAnswerWithTree `json:"answer"`
	Resolution   *askResolutionRead              `json:"resolution,omitempty"`
}

// shape rebuilds the shadowing fields from the ask they stand in front of, and registers each of
// its texts with the request's reader. The texts are texttrees.VisitAskTexts, the one walk this
// read, the event path and the background fill of the trees all make, and treeField says where
// each of them lands here: a text the walk gains that this shape has no field for is registered
// nowhere, which is what the agreement test refuses (ask_texts_test.go). Each field must stand
// where it will still stand when the reader resolves, which is why every shadowing field is built
// before the walk and none of them is appended to afterwards. The labels the answer chose are
// registered beside the walk (registerChosenLabels), since each is an option's label the walk
// already names, and so are a block ask's question and options (blockAsk).
func (a *shapedAsk) shape(reader *displayTreeReader) {
	a.Options = askOptionReads(a.Ask.Options)
	a.Answer = askAnswerWithTree(a.Ask.Answer)
	a.Resolution = nil
	if a.Ask.Resolution != nil {
		a.Resolution = &askResolutionRead{AskResolution: *a.Ask.Resolution}
	}
	if a.InBlock() {
		document := a.BlockArtifactID
		if !blockMayReadMath(a.Ask) && !pmdoc.WritesMath(nil) {
			// The stamp read beside the ask says its document reads no math, so every text draws
			// from its row (readAskRenderings), with no read of the stamp again. That stamp was
			// read at the start of the write's transaction, and a settlement may have stamped a
			// version since, so a build that creates math reads the stamp again, as a read does.
			document = nil
		}
		reader.blockAskFields(document, *a.BlockID, &a.QuestionTree, a.Question, a.Options)
	}
	texttrees.VisitAskTexts(texttrees.AskContentOf(a.Ask), func(text texttrees.AskText) {
		if field := a.treeField(text); field != nil {
			reader.text(field, pmdoc.InputText(text.Text))
		}
	})
	registerChosenLabels(reader, a.ID, a.InBlock(), a.BlockReadsMath, a.Answer)
}

// treeField is the field of this read that carries the tree of text, and nil for a text this
// read shows nowhere or whose tree comes from elsewhere: a block ask's question and options,
// whose trees its document's block gives (blockAsk) rather than its row's flat text alone.
func (a *shapedAsk) treeField(text texttrees.AskText) *displaymodel.DisplayTree {
	switch text.Field {
	case texttrees.AskQuestionText:
		if a.InBlock() {
			return nil
		}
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
		if a.InBlock() {
			return nil
		}
		return askOptionTreeField(a.Options, text)
	}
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
// an empty list. The trees themselves are registered by the walk over the ask (shapedAsk.shape)
// or over the content an edit replaced (askEditReads).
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
// texts where they stand, as main's does, and reads no display-tree cache row and stores none
// (sourcedDisplayTrees), beside the chosen-label renderings and the block's question and option
// lines the write has committed. A read of several asks shapes them through shapedAsks, over the request's own reader.
func (s *server) newShapedAsk(ctx context.Context, ask model.Ask, trees bool) (shapedAsk, error) {
	read := shapedAsk{Ask: ask}
	if err := s.shapeSourced(ctx, trees, read.shape); err != nil {
		return shapedAsk{}, err
	}
	return read, nil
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
// chose. An earlier answer can name an option the ask no longer holds, so each label's tree is
// read from the rendering that answer stored, else from the label's own text, never from an
// option of the row (resolveLabelSources).
func askAnswerReads(askID string, block bool, answers []model.AskAnswer, reader *displayTreeReader) []displaymodel.AskAnswerWithTree {
	if answers == nil {
		return nil
	}
	reads := make([]displaymodel.AskAnswerWithTree, len(answers))
	for index := range answers {
		reads[index] = displaymodel.AskAnswerWithTree{AskAnswer: answers[index]}
		reader.textOf(&reads[index].TextTree, answers[index].Text, pmdoc.InputText)
		registerChosenLabels(reader, askID, block, nil, &reads[index])
	}
	return reads
}

// replyBlockRead is the block a reply answers, with the tree of the excerpt it stored.
type replyBlockRead struct {
	model.ReplyBlock
	TextTree displaymodel.DisplayTree `json:"text_tree,omitempty"`
}

// newReplyBlockRead is the block a reply answers shaped for the dashboard, nil for a reply that
// names none. The block is one of a comment, a message or an ask (replyBlockOwner), and its
// excerpt is read in the mode of that item (texttrees.ModeOfKind). The excerpt is a cut of the
// block's text: a copy of a block ask's question or a head of it draws as every such copy does
// (askRef.head), and one of a block ask's answer part piece by piece (askAnswerPart). Any
// other excerpt is read as the cut it is of an unstamped text (unstampedText), a block
// ask's option's as flat text (model.ReplyBlock.FlatText); the excerpt of a block of a comment's
// or a message's body is a piece of that body, so a U+FEFF it starts with is read as text
// (pmdoc.Text.Piece), and that of a part of an ask is read as the whole text it is
// (itemBodyBlock).
func newReplyBlockRead(block *model.ReplyBlock, reader *displayTreeReader) *replyBlockRead {
	if block == nil {
		return nil
	}
	read := &replyBlockRead{ReplyBlock: *block}
	owner, excerpt := replyBlockOwner(block.Node), block.Text
	mode := texttrees.ModeOfKind(string(owner))
	switch {
	case block.QuestionOf != "":
		reader.askCopy(mode, askRef{ask: block.QuestionOf, part: askQuestionPart, block: true, head: true}, excerpt, fieldText(&read.TextTree, excerpt).assign)
	case block.AnswerOf != "":
		reader.askCopy(mode, askRef{ask: block.AnswerOf, part: askAnswerPart}, excerpt, fieldText(&read.TextTree, excerpt).assign)
	default:
		text := unstampedText(excerpt, block.FlatText)
		if itemBodyBlock(owner) {
			text = text.Piece()
		}
		reader.textIn(mode, &read.TextTree, text.Cut())
	}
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
	reader.body(&c.BodyTree, pmdoc.InputText(c.Comment.Body))
}

// newShapedComment is one comment shaped for a response of its own, its texts read where they
// stand (sourcedDisplayTrees): the body in the body mode, the tree the write beside it stored, and
// the excerpt of the block it answers, which a part of a block ask draws from the ask's sources
// (newReplyBlockRead). Its route answers once its write has committed, so the shaping answers no
// failure: a failed read of those sources draws the excerpt as the flat text it is
// (sourcedDisplayTrees), and a failure the reader answers - a read whose request ended among them -
// is logged and the comment shaped again with no sources. The answer still says the write was
// made, which a client that read a failure would make again.
func (s *server) newShapedComment(ctx context.Context, comment model.Comment, trees bool) shapedComment {
	read := shapedComment{Comment: comment}
	if err := s.shapeSourced(ctx, trees, read.shape); err != nil {
		slog.Warn("dispatch: read the texts of a written comment failed; drawing its reply block from its row",
			"comment", comment.ID, "error", err)
		read = shapedComment{Comment: comment}
		shapeBuilt(trees, read.shape)
	}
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
	reader.body(&m.BodyTree, pmdoc.InputText(m.Message.Body))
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

// artifactReviewReads is a document's reviews shaped for the dashboard.
func artifactReviewReads(reviews []model.ArtifactReview, reader *displayTreeReader) []artifactReviewRead {
	if reviews == nil {
		return nil
	}
	reads := make([]artifactReviewRead, len(reviews))
	for index := range reviews {
		reads[index] = artifactReviewRead{ArtifactReview: reviews[index]}
		reader.textOf(&reads[index].ReasonTree, reviews[index].Reason, pmdoc.InputText)
	}
	return reads
}

// artifactApprovalRead is a document's approval with the tree of the reason its latest review
// gave. The tree stands here rather than on model.ArtifactApproval because that approval is part
// of the artifact an event payload carries, and no payload gains a tree field.
type artifactApprovalRead struct {
	model.ArtifactApproval
	ReasonTree displaymodel.DisplayTree `json:"reason_tree,omitempty"`
}

// artifactRead is a document as the dashboard reads it: the document, with its approval carrying
// the tree of that approval's reason.
type artifactRead struct {
	model.Artifact
	Approval *artifactApprovalRead `json:"approval,omitempty"`
}

// shape rebuilds the shadowing approval from the document it stands in front of and registers
// its reason with the request's reader. It runs where a route answers a reader rather than in
// attachApprovals, which every read of a document goes through, request or not: only a reader is
// shown the reason, and only one that asked for the trees.
func (a *artifactRead) shape(reader *displayTreeReader) {
	a.Approval = nil
	if approval := a.Artifact.Approval; approval != nil {
		a.Approval = &artifactApprovalRead{ArtifactApproval: *approval}
		reader.textOf(&a.Approval.ReasonTree, approval.Reason, pmdoc.InputText)
	}
}

// newArtifactApprovalRead is one approval shaped for a response of its own: the answer of the
// call that wrote it, which reads its reason where it stands (shapeBuilt).
func newArtifactApprovalRead(approval model.ArtifactApproval, trees bool) artifactApprovalRead {
	read := artifactApprovalRead{ArtifactApproval: approval}
	shapeBuilt(trees, func(reader *displayTreeReader) {
		reader.textOf(&read.ReasonTree, approval.Reason, pmdoc.InputText)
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
type graphNodeRead struct {
	model.GraphNode
	TextTree displaymodel.DisplayTree `json:"text_tree,omitempty"`
	Pin      *blockPinRead            `json:"pin,omitempty"`
}

// shape rebuilds the shadowing pin from the node and registers both texts with the request's
// reader, each with the footnotes it calls that its document defines outside it where the node is
// a document's block (graphFootnotes, registerBlockTree). Such a node's text and its pin's are the
// block's stored texts, each read in the grammar of the version its bytes were cut from
// (graphTextSource, model.GraphNode.TextMath and model.BlockPin.TextMath), whatever this build's
// input grammar is, and whether or not the text calls a note. Their lines after the first carry
// the prefix of the block's containers, a list item's indentation or a quote's `>`: each is
// registered with its prefix in prefixes taken off (withoutPrefix), which its read learned from
// the blocks holding the block (readGraphPrefixes), the node's from those the block stands in now
// and the pin's from those it stood in at the pinned version, so the tree is the one the block's
// document draws for it, or, where the read does not learn those blocks, from a typed block's
// closing fence, as the coverage and the results reads learn it (documentBlockPrefix). A block
// whose bytes stand at two or more starts that container syntax allows in its outermost
// container's text, where two of those starts write different prefixes, a block whose placement in
// that text passed what the request had left of placementWorkMax (containerIndex.place), and a pin
// at a version older than the graph store's parent tuples, which state none of the blocks that
// held it then, have their prefix from their document's parse instead, where the request reads
// that document (readGraphFootnotes). The footnotes are read from the texts as stored, which call
// the same labels. Every other node's prefixes are empty (readGraphPrefixes), and withoutPrefix
// answers a text with no prefix as it stands, so its texts are registered as they stand, each as
// registerGraphText draws a text of the node. Both texts are read in the node's mode
// (graphTextMode), as the piece a block's text is or as the whole text any other text is
// (graphTextPiece). Whether the node is a document's block is read off its parent
// (graphDocumentBlock), and its texts are drawn by shapeTexts.
func (n *graphNodeRead) shape(reader *displayTreeReader, footnotes graphFootnotes, prefixes graphPrefixes) {
	_, document := graphDocumentBlock(n.GraphNode, "")
	n.shapeTexts(reader, document, footnotes, prefixes)
}

// shapeTexts is shape with the origin of the node's texts stated by its caller: document, whether
// they are the stored texts of a document's block, which graphTextSource reads in the grammar of
// the version their bytes were cut from (model.GraphNode.TextMath and model.BlockPin.TextMath).
// The text of a part of a block ask and its pin's, a text that revision of the same ask's parts
// recorded, draw as registerGraphText draws a copy of that part, an option's as the flat text it
// is (model.GraphNode.FlatText); every other text is read in this build's input grammar. A node of
// the reference graph's read names its parent, which shape reads that origin off; a decision's
// link names none, and states it from the read that answered the link (shapeDecisionLinks).
func (n *graphNodeRead) shapeTexts(reader *displayTreeReader, document bool, footnotes graphFootnotes, prefixes graphPrefixes) {
	mode := graphTextMode(n.GraphNode)
	piece := graphTextPiece(n.GraphNode, document)
	footnotes.node.piece, footnotes.pin.piece = piece, piece
	n.Pin = nil
	if pin := n.GraphNode.Pin; pin != nil {
		n.Pin = &blockPinRead{BlockPin: *pin}
		registerGraphText(reader, n.GraphNode, mode, &n.Pin.TextTree, false,
			graphTextSource(footnotes.pin, withoutPrefix(pin.Text, prefixes.pin), document, n.FlatText, pin.TextMath))
	}
	registerGraphText(reader, n.GraphNode, mode, &n.TextTree, false,
		graphTextSource(footnotes.node, withoutPrefix(n.GraphNode.Text, prefixes.node), document, n.FlatText, n.GraphNode.TextMath))
}

// registerGraphText registers with reader, into field, source's text: a text of node that a read
// of the graph draws in mode - its own text or its pin's, or, where head says it may be a head of
// one, an edge's excerpt at it or its name. A copy of a block ask's question draws as every copy
// of that question does (askQuestionPart, askRef.head), and a copy of a block ask's answer part
// piece by piece (askAnswerPart); any other text is read with source (registerBlockTree).
func registerGraphText(reader *displayTreeReader, node model.GraphNode, mode pmdoc.DisplayMode, field *displaymodel.DisplayTree, head bool, source blockTreeSource) {
	text := source.text.Markdown()
	into := fieldText(field, text).assign
	switch {
	case node.QuestionOf != "" && head:
		reader.askCopy(mode, askRef{ask: node.QuestionOf, part: askQuestionPart, block: true, head: true}, text, into)
	case node.QuestionOf != "":
		reader.askCopy(mode, askRef{ask: node.QuestionOf, part: askQuestionPart, block: true}, text, into)
	case node.AnswerOf != "":
		reader.askCopy(mode, askRef{ask: node.AnswerOf, part: askAnswerPart}, text, into)
	default:
		registerBlockTree(reader, mode, field, source)
	}
}

// graphTextSource is source, the footnotes one text calls that its document defines outside it (its
// labels, none for a text that calls no note or whose document is not read), with text, that text,
// in the origin it has. A text of a document's block (document) is a rendering, read in the grammar
// math names: the grammar of the version its bytes were cut from, for the block's stored text or a
// cut of it (graphDocumentBlock; the text's TextMath, read with it from that version's renderer
// stamp), as the batched reference read reads a block's stored text (blockTrees), or the grammar of
// the render that wrote it, for a `decision` block's own words, which decisionread renders alone
// (displaymodel.Decision.TextMath). Every other text is unstamped (unstampedText): a copy
// of a block ask's option's flat text where flat - its text, its pin's or an excerpt cut from it -
// and else another ask's question or part, a comment's or a message's block, a run's words, or
// an excerpt that is an item's head or a name.
func graphTextSource(source blockTreeSource, text string, document, flat, math bool) blockTreeSource {
	source.text = unstampedText(text, flat)
	if document {
		source.text = pmdoc.RenderedText(text, math)
	}
	return source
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

// decisionLinkRead is one link of a decision (model.DecisionLink) as the dashboard reads it: the
// link, with the spec node it reaches carrying the tree of that node's text (graphNodeRead), which
// is the node's stored excerpt. It declares model.DecisionLink's fields in the link's own order
// rather than embedding the link and shadowing its node, which would write `to` after
// `text_changed_at` for every caller, as graphEdgeRead declares the edge's: so an answer without
// the trees header is the bytes model.DecisionLink writes, and one with it differs only by the
// `text_tree` inside each `to`. The Decisions read answers it in each entry's shaped and in each
// link of its old decisions member (decisionRead), so both read one statement the same way.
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

// decisionLinkReads is links, a decision's links as decisionread.Decisions answers them, in the
// dashboard's shape, an absent list staying absent. No spec node carries a tree yet:
// shapeDecisionLinks registers them.
func decisionLinkReads(links []model.DecisionLink) []decisionLinkRead {
	if links == nil {
		return nil
	}
	reads := make([]decisionLinkRead, len(links))
	for index := range links {
		link := &links[index]
		reads[index] = decisionLinkRead{
			FromBlock: link.FromBlock, To: graphNodeRead{GraphNode: link.To}, CreatedVersion: link.CreatedVersion,
			CreatedAt: link.CreatedAt, Stale: link.Stale, ChangedSinceTie: link.ChangedSinceTie,
			Event: link.Event, TextChangedEvent: link.TextChangedEvent, TextChangedAt: link.TextChangedAt,
		}
	}
	return reads
}

// shapeDecisionLinks registers with reader the tree of each link's spec node text, which is the
// node's stored excerpt. reader reads where it stands (shapeBuilt), nil for a caller that asked
// for no trees: an excerpt is a cut of its block's stored text, which no writer stores a tree of,
// as an edge's excerpt is (graphEdgeReads).
//
// Every spec node a link reaches is a document's block: decisionread follows a `shaped` tuple only
// to a block node and reads its text only from that block's row of the block index, beside the
// renderer stamp of the version the excerpt was cut from (model.GraphNode.TextMath). The node
// names no parent, so that origin is stated here (graphNodeRead.shapeTexts) rather than read off
// one (graphDocumentBlock), and the excerpt is read in the grammar of that version, whatever this
// build's input grammar and the stamp of the decision's own document are; a version with no stamp
// is the base grammar. The link names no document the read parses, so the excerpt is read from its
// text alone, with no footnote its document defines and no prefix of its containers taken off, as
// a text whose document is not read is (registerBlockTree).
func shapeDecisionLinks(links []decisionLinkRead, reader *displayTreeReader) {
	for index := range links {
		links[index].To.shapeTexts(reader, true, graphFootnotes{}, graphPrefixes{})
	}
}

// graphTextPiece reports whether a text of node that a read of the graph draws - its own text, its
// pin's, an excerpt of it or its name - is a piece (blockTreeSource.piece): a text of a document's
// block (document, graphDocumentBlock), cut from its document's markdown, and of a block of a
// comment's or a message's body (itemBodyBlock), whose parent is that item. Every other text such
// a read draws is a whole text read from its start, whose leading U+FEFF is the byte order mark a
// read drops: a part of an ask, a finding of a lens, a run's words, the head of an item's text and
// a name.
func graphTextPiece(node model.GraphNode, document bool) bool {
	return document || node.Kind == "block" && node.Parent != nil && itemBodyBlock(refs.ItemKind(node.Parent.Kind))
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
	Node      model.GraphNode   `json:"node"`
	Block     *model.GraphNode  `json:"block,omitempty"`
	Excerpt   *graphExcerptRead `json:"excerpt,omitempty"`
	CreatedAt time.Time         `json:"created_at"`
	SourceSeq *int64            `json:"source_seq"`
}

// graphEdgeReads is a read's edges shaped for the dashboard, an absent list staying absent, each
// excerpt's tree registered with reader, nil for a caller that asked for no trees
// (registerGraphExcerpt), in the mode of the edge's node, with the footnotes in excerpts under the
// edge's index (graphFootnotes). An excerpt is a cut no writer stores a tree of, so reader reads
// where it stands (sourcedDisplayTrees), and its caller resolves it. An excerpt whose index hidden
// names leaves out of its tree the task-form comments at the Starts it lists
// (graph_excerpt_comments.go): its tree is read where it stands, from the source
// registerGraphExcerpt reads it with (graphExcerptSource), with those nodes taken out
// (excerptTreeWithout), and its text keeps every byte. An excerpt of a block ask's question or of
// its answer part is read as every copy of that text is, the comments left out of whatever it
// draws from the bytes they were found in (askRef.hidden): a question's flat text holds the comment
// where its document writes it as escaped text.
func graphEdgeReads(edges []refs.Edge, reader *displayTreeReader, excerpts map[int]blockTreeSource, hidden map[int][]int) []graphEdgeRead {
	if edges == nil {
		return nil
	}
	reads := make([]graphEdgeRead, len(edges))
	for index := range edges {
		edge, read := &edges[index], &reads[index]
		*read = graphEdgeRead{
			Kind: edge.Kind, Direction: edge.Direction, Node: edge.Node, Block: edge.Block,
			CreatedAt: edge.CreatedAt, SourceSeq: edge.SourceSeq,
		}
		if edge.Excerpt == nil {
			continue
		}
		read.Excerpt = &graphExcerptRead{GraphExcerpt: *edge.Excerpt}
		if left := hidden[index]; reader != nil && len(left) > 0 {
			mode, into := graphTextMode(edge.Node), fieldText(&read.Excerpt.TextTree, edge.Excerpt.Text).assign
			switch {
			case edge.Node.QuestionOf != "":
				reader.askCopy(mode, askRef{ask: edge.Node.QuestionOf, part: askQuestionPart, block: true, head: true, hidden: left}, edge.Excerpt.Text, into)
			case edge.Node.AnswerOf != "":
				reader.askCopy(mode, askRef{ask: edge.Node.AnswerOf, part: askAnswerPart, hidden: left}, edge.Excerpt.Text, into)
			default:
				read.Excerpt.TextTree = excerptTreeWithout(mode, graphExcerptSource(edge.Node, *edge.Excerpt, excerpts[index]), left)
			}
			continue
		}
		registerGraphExcerpt(reader, edge.Node, *edge.Excerpt, &read.Excerpt.TextTree, excerpts[index])
	}
	return reads
}

// registerGraphExcerpt registers with reader the tree of excerpt's text into field, where excerpt
// is the excerpt of node that a read of the graph answers: an edge's at the node it points at, or
// a proposed node's own. reader reads where it stands (sourcedDisplayTrees): an excerpt is a cut -
// the head of a block's or a node's text (refs.BlockExcerpt, refs.Edges) - or a name, which no
// writer stores a tree of, so registered with the request's reader it would be asked of the table
// and stored there, one row for every distinct excerpt that no reader of a stored text ever takes.
// The tree is read in the mode of node (graphTextMode). An excerpt of a block ask or of a part of
// one draws as registerGraphText draws a head of that part's text, an option's as the flat text it
// is (model.GraphNode.FlatText). An excerpt of a document's block, a block node's stored excerpt
// or the one stored on a document's mention, is read in the grammar of the version it was cut from
// (graphTextSource, model.GraphExcerpt.TextMath), with footnotes, the footnotes it calls that its
// document defines outside the block (registerBlockTree); every other excerpt is read from its text
// alone, in the input grammar. Being a cut, such an excerpt can stop inside a block whose end the
// cut leaves out, a fenced code block among them, which then holds the stand-in definitions read
// after it: that excerpt keeps the tree of its text alone (registerBlockTree), so every excerpt
// with a text carries a tree (graphExcerptRead).
func registerGraphExcerpt(reader *displayTreeReader, node model.GraphNode, excerpt model.GraphExcerpt, field *displaymodel.DisplayTree, footnotes blockTreeSource) {
	registerGraphText(reader, node, graphTextMode(node), field, true, graphExcerptSource(node, excerpt, footnotes))
}

// graphExcerptSource is the source excerpt of node is read with (registerGraphExcerpt): its text
// in the origin it has (graphTextSource), footnotes' labels, and whether it is a piece
// (graphTextPiece).
func graphExcerptSource(node model.GraphNode, excerpt model.GraphExcerpt, footnotes blockTreeSource) blockTreeSource {
	_, document := graphDocumentBlock(node, excerpt.BlockID)
	source := graphTextSource(footnotes, excerpt.Text, document, node.FlatText, excerpt.TextMath)
	source.piece = graphTextPiece(node, document)
	return source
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
	Node     model.GraphNode          `json:"node"`
	Name     string                   `json:"name"`
	Kinds    []string                 `json:"kinds"`
	Via      model.ReferenceVia       `json:"via"`
	NameTree displaymodel.DisplayTree `json:"name_tree,omitempty"`
}

// issueReferencesRead is what GET /api/v1/issues/{key}/references answers: model.IssueReferences'
// fields in its own order, each row of links and linked_from shaped to carry its name's tree.
type issueReferencesRead struct {
	Members    []model.ReferenceMember `json:"members"`
	Truncated  bool                    `json:"truncated"`
	Links      []referenceLinkRead     `json:"links"`
	LinkedFrom []referenceLinkRead     `json:"linked_from"`
}

// newIssueReferencesRead is an issue's references read shaped for the dashboard, each row's name
// registered with reader, nil for a caller that asked for no trees. A name is the words the graph
// read shows for the far node (refs.Closure): a document's name, an issue's title, or the head of
// an item's text, a cut no writer stores a tree of. So it is read as graphEdgeReads reads an
// excerpt, in the mode of its node, by a reader that reads where it stands
// (sourcedDisplayTrees), which its caller resolves (registerReferenceName).
func newIssueReferencesRead(references model.IssueReferences, reader *displayTreeReader) issueReferencesRead {
	return issueReferencesRead{
		Members: references.Members, Truncated: references.Truncated,
		Links:      referenceLinkReads(references.Links, reader),
		LinkedFrom: referenceLinkReads(references.LinkedFrom, reader),
	}
}

// referenceLinkReads is rows shaped to carry each name's tree (registerReferenceName), an absent
// list staying absent and an empty one empty. The list is made whole before any name is
// registered, since each tree field must stand where it will still stand when reader resolves.
func referenceLinkReads(rows []model.ReferenceLink, reader *displayTreeReader) []referenceLinkRead {
	if rows == nil {
		return nil
	}
	reads := make([]referenceLinkRead, len(rows))
	for index, row := range rows {
		reads[index] = referenceLinkRead{Node: row.Node, Name: row.Name, Kinds: row.Kinds, Via: row.Via}
		registerReferenceName(reader, row, &reads[index].NameTree)
	}
	return reads
}

// registerReferenceName registers with reader the tree of row's name into field, as both versions
// of an issue's references read draw it (referenceLinkReads, referenceRowsV2). A name is a cut,
// read as an edge's excerpt is (registerGraphText), unstamped (unstampedText): a block
// ask's, the head of its question, draws as every copy of that question does. Each is read as
// the whole text it is, or as a piece where it is a block of a document, a comment or a message
// (graphTextPiece). refs.Closure names no block: it names each link's end by the node it reduces
// it to, a document's block to its document and a block of an item to the item, so no name is a
// document block's excerpt, which its version's stamp reads.
func registerReferenceName(reader *displayTreeReader, row model.ReferenceLink, field *displaymodel.DisplayTree) {
	_, document := graphDocumentBlock(row.Node, "")
	source := blockTreeSource{text: unstampedText(row.Name, row.Node.FlatText), piece: graphTextPiece(row.Node, document)}
	registerGraphText(reader, row.Node, graphTextMode(row.Node), field, true, source)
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
	}, pmdoc.InputText(text))
}

// newAskAnswerWithTree is an answer a read gives with the trees of its text and of the labels it
// chose, nil where nobody answered. A search hit's ask reads one. An ask read shapes its own
// answer through askAnswerWithTree instead and registers that text with
// the rest of the ask's (shapedAsk.shape), so the one walk names every text of an ask exactly
// once.
func newAskAnswerWithTree(ask model.Ask, answer *model.AskAnswer, reader *displayTreeReader) *displaymodel.AskAnswerWithTree {
	read := askAnswerWithTree(answer)
	if read != nil {
		reader.textOf(&read.TextTree, answer.Text, pmdoc.InputText)
		registerChosenLabels(reader, ask.ID, ask.InBlock(), ask.BlockReadsMath, read)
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

// registerChosenLabels registers each label answer chose with reader, each filling the entry of
// SelectedTrees at its own index, so the page draws a chosen option from the tree of exactly the
// label beside it and never parses one. The tree is read from the rendering the answer's own
// transaction stored (queueChosenLabelSources), so a later rename, reorder or removal of the
// option changes nothing the answer shows; an answer that stored none reads the label's own
// text, a block ask's as the flat text it is (resolveLabelSources).
//
// Every answer a read gives carries the list, the ask's own current answer too, so a reader of an
// answer is never handed a chosen label without its tree. With no reader the list stays nil and
// is left out, so a caller that asked for no trees reads the bytes it read before; it is made
// whole before any entry is registered, because each entry must stand where it will stand when
// the reader resolves.
func registerChosenLabels(reader *displayTreeReader, askID string, block bool, readsMath *bool, answer *displaymodel.AskAnswerWithTree) {
	if reader == nil || answer == nil || len(answer.Selected) == 0 {
		return
	}
	answer.SelectedTrees = make([]displaymodel.DisplayTree, len(answer.Selected))
	reader.chosenLabels(reader.mode, askID, block, readsMath, answer.AskAnswer, func(index int, tree json.RawMessage) {
		answer.SelectedTrees[index] = displaymodel.DisplayTree(tree)
	})
}
