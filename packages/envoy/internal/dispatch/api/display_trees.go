package api

import (
	"context"
	"encoding/json"
	"iter"
	"maps"
	"net/http"
	"runtime"
	"slices"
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

const displayTreesHeader = "Dispatch-Trees"

func wantsDisplayTrees(r *http.Request) bool {
	return r.Header.Get(displayTreesHeader) == "1"
}

func varyOnDisplayTrees(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", displayTreesHeader)
		handler(w, r)
	}
}

var (
	displayTreeBuilds     singleflight.Group
	bodyDisplayTreeBuilds singleflight.Group
)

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

var displayExactJudgements singleflight.Group

func judgedDisplayExact(sum [32]byte, markdown string) bool {
	judged, _, _ := displayExactJudgements.Do(string(sum[:]), func() (any, error) {
		return pmdoc.DisplayExact(sum, markdown), nil
	})
	exact, _ := judged.(bool)
	return exact
}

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

func shapeBuilt(trees bool, shape func(reader *displayTreeReader)) {
	reader := builtDisplayTrees(trees)
	shape(reader)
	reader.resolve()
}

type askOptionRead struct {
	model.AskOption
	LabelTree       displaymodel.DisplayTree `json:"label_tree,omitempty"`
	DescriptionTree displaymodel.DisplayTree `json:"description_tree,omitempty"`
}

type askEditPreviousRead struct {
	model.AskEditPrevious
	QuestionTree displaymodel.DisplayTree `json:"question_tree,omitempty"`
	Options      []askOptionRead          `json:"options"`
}

type askEditRead struct {
	model.AskEdit
	Previous askEditPreviousRead `json:"previous"`
}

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

type askRewriteRead struct {
	State        string             `json:"state"`
	By           string             `json:"by"`
	At           time.Time          `json:"at"`
	Original     rewriteWordingRead `json:"original"`
	Reason       string             `json:"reason,omitempty"`
	Instructions string             `json:"instructions,omitempty"`
}

func askRewriteReadOf(rewrite model.TextRewrite) askRewriteRead {
	original := rewrite.Original
	return askRewriteRead{
		State: rewrite.State, By: rewrite.By, At: rewrite.At, Reason: rewrite.Reason,
		Original: rewriteWordingRead{
			Title: original.Title, Body: original.Body,
			Options: askOptionReads(original.Options), Multiple: original.Multiple,
		},
		Instructions: rewrite.Instructions,
	}
}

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

type shapedAsk struct {
	model.Ask
	Rewrite      *askRewriteRead                     `json:"rewrite,omitempty"`
	QuestionTree displaymodel.DisplayTree            `json:"question_tree,omitempty"`
	Options      []askOptionRead                     `json:"options"`
	Answer       *displaymodel.AskAnswerWithTree     `json:"answer"`
	Resolution   *displaymodel.AskResolutionWithTree `json:"resolution,omitempty"`
	model.NamedDocument
}

func (a *shapedAsk) shape(reader *displayTreeReader) {
	a.Options = askOptionReads(a.Ask.Options)
	a.Answer = askAnswerWithTree(a.Ask.Answer)
	a.Resolution = askResolutionWithTree(a.Ask.Resolution)
	a.Rewrite = newAskRewriteRead(a.Ask.Rewrite, reader)
	a.NamedDocument = model.NamedDocumentOf(a.Scope)
	registerAskTexts(reader, texttrees.AskContentOf(a.Ask), a.treeField)
	registerChosenLabels(reader, a.Answer)
}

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

func newShapedAsk(ask model.Ask, trees bool) shapedAsk {
	read := shapedAsk{Ask: ask}
	shapeBuilt(trees, read.shape)
	return read
}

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

func (p *askEditPreviousRead) treeField(text texttrees.AskText) *displaymodel.DisplayTree {
	return askWordingTreeField(&p.QuestionTree, p.Options, text)
}

func askWordingTreeField(question *displaymodel.DisplayTree, options []askOptionRead, text texttrees.AskText) *displaymodel.DisplayTree {
	if text.Field == texttrees.AskQuestionText {
		return question
	}
	return askOptionTreeField(options, text)
}

type replyBlockRead struct {
	model.ReplyBlock
	TextTree      displaymodel.DisplayTree `json:"text_tree,omitempty"`
	QuoteWithheld bool                     `json:"quote_withheld,omitempty" description:"True where the reply quotes words that this answer leaves out, because the post they are of was deleted or because the caller does not see the project that they name. The thread is then one that a list of threads with person=in holds."`
	model.NamedDocument
}

func newReplyBlockRead(block *model.ReplyBlock, reader *displayTreeReader) *replyBlockRead {
	if block == nil {
		return nil
	}
	read := &replyBlockRead{ReplyBlock: *block, QuoteWithheld: block.QuoteWithheld, NamedDocument: model.NamedDocumentOf(block.Scope)}
	owner, excerpt := replyBlockOwner(block.Node), block.Text
	if itemBodyBlock(owner) {
		excerpt = pmdoc.PieceMarkdown(excerpt)
	}
	reader.textIn(texttrees.ModeOfKind(string(owner)), &read.TextTree, excerpt)
	return read
}

type mentionRead struct {
	model.Mention
	AddedAt *time.Time `json:"added_at,omitempty"`
}

type shapedComment struct {
	model.Comment
	Moved       bool                     `json:"moved,omitempty" description:"True on a comment that was a message: a reply in its thread goes to the mentions it was written with, those with no added_at."`
	AddressedTo string                   `json:"addressed_to,omitempty" description:"The one session or role that the comment was sent to as a message is: one a message route wrote or carried, or a person's comment on an issue, with no ask and no anchor, whose request gave one entry in mentions and a delivery. A reply that names nobody goes there. Left out where there is none."`
	Mentions    []mentionRead            `json:"mentions"`
	BodyTree    displaymodel.DisplayTree `json:"body_tree,omitempty"`
	ReplyBlock  *replyBlockRead          `json:"reply_block"`
	model.NamedDocument
}

func (c *shapedComment) shape(reader *displayTreeReader) {
	c.Moved = c.Comment.Moved
	c.AddressedTo = c.Comment.AddressedTo()
	c.Mentions = make([]mentionRead, len(c.Comment.Mentions))
	for index, mention := range c.Comment.Mentions {
		c.Mentions[index] = mentionRead{Mention: mention, AddedAt: mention.AddedAt}
	}
	c.ReplyBlock = newReplyBlockRead(c.Comment.ReplyBlock, reader)
	c.NamedDocument = model.NamedDocumentOf(c.Scope)
	reader.body(&c.BodyTree, c.Comment.Body)
}

func newShapedComment(comment model.Comment, trees bool) shapedComment {
	read := shapedComment{Comment: comment}
	shapeBuilt(trees, read.shape)
	return read
}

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

type shapedMessage struct {
	model.Message
	BodyTree   displaymodel.DisplayTree `json:"body_tree,omitempty"`
	ReplyBlock *replyBlockRead          `json:"reply_block"`
	model.NamedDocument
}

func (m *shapedMessage) shape(reader *displayTreeReader) {
	m.ReplyBlock = newReplyBlockRead(m.Message.ReplyBlock, reader)
	m.NamedDocument = model.NamedDocumentOf(m.Scope)
	reader.body(&m.BodyTree, m.Message.Body)
}

func newShapedMessage(message model.Message, trees bool) shapedMessage {
	read := shapedMessage{Message: message}
	shapeBuilt(trees, read.shape)
	return read
}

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

type artifactReviewRead struct {
	model.ArtifactReview
	ReasonTree displaymodel.DisplayTree `json:"reason_tree,omitempty"`
}

func (a *artifactReviewRead) shape(reader *displayTreeReader) {
	reader.textOf(&a.ReasonTree, a.Reason)
}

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

type artifactRead struct {
	model.Artifact
	Approval     *displaymodel.ArtifactApprovalWithTree `json:"approval,omitempty"`
	VersionCount *int                                   `json:"version_count,omitempty"`
}

func (a *artifactRead) shape(reader *displayTreeReader) {
	a.Approval = artifactApprovalWithTree(a.Artifact.Approval)
	if a.Approval != nil {
		reader.textOf(&a.Approval.ReasonTree, a.Approval.Reason)
	}
}

func newArtifactApprovalRead(approval model.ArtifactApproval, trees bool) displaymodel.ArtifactApprovalWithTree {
	read := displaymodel.ArtifactApprovalWithTree{ArtifactApproval: approval}
	shapeBuilt(trees, func(reader *displayTreeReader) {
		reader.textOf(&read.ReasonTree, approval.Reason)
	})
	return read
}

func artifactReads(ctx context.Context, artifacts []model.Artifact, reader *displayTreeReader) []artifactRead {
	return artifactReadsWithVersionCounts(ctx, artifacts, nil, reader)
}

func artifactReadsWithVersionCounts(ctx context.Context, artifacts []model.Artifact, counts map[string]int, reader *displayTreeReader) []artifactRead {
	if artifacts == nil {
		return nil
	}
	reads := make([]artifactRead, len(artifacts))
	for index := range artifacts {
		reads[index].Artifact = visibleArtifactAttribution(ctx, artifacts[index])
		if counts != nil {
			count := counts[artifacts[index].ID]
			reads[index].VersionCount = &count
		}
		reads[index].shape(reader)
	}
	return reads
}

type architectureComponentRead struct {
	model.ArchitectureTreeComponent
	ProseTree displaymodel.DisplayTree `json:"prose_tree,omitempty"`
}

type architectureTreeRead struct {
	model.ArchitectureTree
	NotArchitectural []architectureTreeNoneRead      `json:"not_architectural"`
	RetiredLinks     []model.ArchitectureTreeRetired `json:"retired_links"`
	Components       []architectureComponentRead     `json:"components"`
}

type handoffRead struct {
	model.Handoff
	FieldTrees map[string]displaymodel.DisplayTree `json:"field_trees,omitempty"`
}

const handoffProofField = "proof"

var handoffPointerToken = strings.NewReplacer("~", "~0", "/", "~1")

func (h *handoffRead) shape(reader *displayTreeReader) {
	shapeHandoffBody(reader, h.Body, &h.FieldTrees)
}

func shapeHandoffBody(reader *displayTreeReader, body string, trees *map[string]displaymodel.DisplayTree) {
	*trees = nil
	if reader == nil {
		return
	}
	for pointer, text := range handoffTexts(body) {
		registerHandoffText(reader, trees, pointer, text)
	}
}

func handoffTexts(body string) iter.Seq2[string, string] {
	return func(yield func(string, string) bool) {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(body), &fields); err != nil || fields == nil {
			yield("", body)
			return
		}
		yieldString := func(pointer string, value json.RawMessage) bool {
			if len(value) == 0 || value[0] != '"' {
				return true
			}
			var text string
			return json.Unmarshal(value, &text) != nil || yield(pointer, text)
		}
		for _, name := range slices.Sorted(maps.Keys(fields)) {
			value := fields[name]
			pointer := "/" + handoffPointerToken.Replace(name)
			if name == handoffProofField && len(value) > 0 && value[0] == '[' {
				var entries []json.RawMessage
				if json.Unmarshal(value, &entries) == nil {
					for index, entry := range entries {
						if !yieldString(pointer+"/"+strconv.Itoa(index), entry) {
							return
						}
					}
				}
			} else if !yieldString(pointer, value) {
				return
			}
		}
	}
}

func registerHandoffText(reader *displayTreeReader, trees *map[string]displaymodel.DisplayTree, pointer, text string) {
	reader.textInto(func(tree json.RawMessage) {
		if *trees == nil {
			*trees = make(map[string]displaymodel.DisplayTree)
		}
		(*trees)[pointer] = displaymodel.DisplayTree(tree)
	}, text)
}

func newAskAnswerWithTree(answer *model.AskAnswer, reader *displayTreeReader) *displaymodel.AskAnswerWithTree {
	read := askAnswerWithTree(answer)
	if read != nil {
		reader.textOf(&read.TextTree, answer.Text)
		registerChosenLabels(reader, read)
	}
	return read
}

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

func newAskResolutionWithTree(resolution *model.AskResolution, reader *displayTreeReader) *displaymodel.AskResolutionWithTree {
	read := askResolutionWithTree(resolution)
	if read != nil {
		reader.text(&read.ReasonTree, resolution.Reason)
	}
	return read
}

func askResolutionWithTree(resolution *model.AskResolution) *displaymodel.AskResolutionWithTree {
	if resolution == nil {
		return nil
	}
	return &displaymodel.AskResolutionWithTree{AskResolution: *resolution}
}

func registerChosenLabels(reader *displayTreeReader, answer *displaymodel.AskAnswerWithTree) {
	if answer == nil {
		return
	}
	registerSelectedLabels(reader, answer.Selected, &answer.SelectedTrees)
}

func registerSelectedLabels(reader *displayTreeReader, selected []string, trees *[]displaymodel.DisplayTree) {
	if reader == nil || len(selected) == 0 {
		return
	}
	*trees = make([]displaymodel.DisplayTree, len(selected))
	for index, label := range selected {
		reader.text(&(*trees)[index], label)
	}
}
