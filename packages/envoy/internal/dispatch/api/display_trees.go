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
	registerAskTexts(reader, texttrees.AskContent[model.AskOption]{Question: original.Body, Options: original.Options}, read.Original.treeField)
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
	a.Resolution = askResolutionWithTree(a.Ask.Resolution)
	a.Rewrite = newAskRewriteRead(a.Ask.Rewrite, reader)
	registerAskTexts(reader, askContentOf(a.Ask), a.treeField)
	registerChosenLabels(reader, a.Answer)
}

// askContentOf is the content of ask that the walk of its stored texts reads: its question, its
// options, its answer's text and its resolution's reason.
func askContentOf(ask model.Ask) texttrees.AskContent[model.AskOption] {
	content := texttrees.AskContent[model.AskOption]{Question: ask.Question, Options: ask.Options}
	if ask.Answer != nil && ask.Answer.Text != nil {
		content.AnswerText = *ask.Answer.Text
	}
	if ask.Resolution != nil {
		content.ResolutionReason = ask.Resolution.Reason
	}
	return content
}

// askEditPreviousContent is the content an edit replaced: the question and the options as they
// stood, which the ask's row no longer holds and every read of its history is shown.
func askEditPreviousContent(previous model.AskEditPrevious) texttrees.AskContent[model.AskOption] {
	return texttrees.AskContent[model.AskOption]{Question: previous.Question, Options: previous.Options}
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
func registerAskTexts[O texttrees.AskOption](
	reader *displayTreeReader,
	content texttrees.AskContent[O],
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
		registerAskTexts(reader, askEditPreviousContent(edit.Previous), previous.treeField)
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
	read := askResolutionWithTree(resolution)
	if read != nil {
		reader.text(&read.ReasonTree, resolution.Reason)
	}
	return read
}

// askResolutionWithTree is that same shape with no tree registered, for a caller that registers
// the reason with the rest of the ask's texts (shapedAsk.shape, decisionEntry.treeField).
func askResolutionWithTree(resolution *model.AskResolution) *displaymodel.AskResolutionWithTree {
	if resolution == nil {
		return nil
	}
	return &displaymodel.AskResolutionWithTree{AskResolution: *resolution}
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
