package core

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

const DisplayTreesHeader = "Dispatch-Trees"

func WantsDisplayTrees(r *http.Request) bool {
	return r.Header.Get(DisplayTreesHeader) == "1"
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

func ShapeBuilt(trees bool, shape func(reader *DisplayTreeReader)) {
	reader := BuiltDisplayTrees(trees)
	shape(reader)
	reader.Resolve()
}

type AskOptionRead struct {
	model.AskOption
	LabelTree       displaymodel.DisplayTree `json:"label_tree,omitempty"`
	DescriptionTree displaymodel.DisplayTree `json:"description_tree,omitempty"`
}

type AskEditPreviousRead struct {
	model.AskEditPrevious
	QuestionTree displaymodel.DisplayTree `json:"question_tree,omitempty"`
	Options      []AskOptionRead          `json:"options"`
}

type AskEditRead struct {
	model.AskEdit
	Previous AskEditPreviousRead `json:"previous"`
}

type RewriteWordingRead struct {
	Title    string                   `json:"title,omitempty"`
	Body     string                   `json:"body"`
	BodyTree displaymodel.DisplayTree `json:"body_tree,omitempty"`
	Options  []AskOptionRead          `json:"options,omitempty"`
	Multiple bool                     `json:"multiple,omitempty"`
}

func (w *RewriteWordingRead) treeField(text texttrees.AskText) *displaymodel.DisplayTree {
	return AskWordingTreeField(&w.BodyTree, w.Options, text)
}

type AskRewriteRead struct {
	State        string             `json:"state"`
	By           string             `json:"by"`
	At           time.Time          `json:"at"`
	Original     RewriteWordingRead `json:"original"`
	Reason       string             `json:"reason,omitempty"`
	Instructions string             `json:"instructions,omitempty"`
}

func AskRewriteReadOf(rewrite model.TextRewrite) AskRewriteRead {
	original := rewrite.Original
	return AskRewriteRead{
		State: rewrite.State, By: rewrite.By, At: rewrite.At, Reason: rewrite.Reason,
		Original: RewriteWordingRead{
			Title: original.Title, Body: original.Body,
			Options: AskOptionReads(original.Options), Multiple: original.Multiple,
		},
		Instructions: rewrite.Instructions,
	}
}

func (read *AskRewriteRead) Register(reader *DisplayTreeReader, original model.TextWording) {
	RegisterAskTexts(reader, texttrees.AskContent{Question: original.Body, Options: original.Options}, read.Original.treeField)
}

func newAskRewriteRead(rewrite *model.TextRewrite, reader *DisplayTreeReader) *AskRewriteRead {
	if rewrite == nil {
		return nil
	}
	read := AskRewriteReadOf(*rewrite)
	read.Register(reader, rewrite.Original)
	return &read
}

type ShapedAsk struct {
	model.Ask
	Rewrite      *AskRewriteRead                     `json:"rewrite,omitempty"`
	QuestionTree displaymodel.DisplayTree            `json:"question_tree,omitempty"`
	Options      []AskOptionRead                     `json:"options"`
	Answer       *displaymodel.AskAnswerWithTree     `json:"answer"`
	Resolution   *displaymodel.AskResolutionWithTree `json:"resolution,omitempty"`
	model.NamedDocument
}

func (a *ShapedAsk) Shape(reader *DisplayTreeReader) {
	a.Options = AskOptionReads(a.Ask.Options)
	a.Answer = askAnswerWithTree(a.Ask.Answer)
	a.Resolution = AskResolutionWithTree(a.Ask.Resolution)
	a.Rewrite = newAskRewriteRead(a.Ask.Rewrite, reader)
	a.NamedDocument = model.NamedDocumentOf(a.Scope)
	RegisterAskTexts(reader, texttrees.AskContentOf(a.Ask), a.treeField)
	RegisterChosenLabels(reader, a.Answer)
}

func (a *ShapedAsk) treeField(text texttrees.AskText) *displaymodel.DisplayTree {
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
		return AskOptionTreeField(a.Options, text)
	}
}

func RegisterAskTexts(
	reader *DisplayTreeReader,
	content texttrees.AskContent,
	fieldOf func(texttrees.AskText) *displaymodel.DisplayTree,
) {
	texttrees.VisitAskTexts(content, func(text texttrees.AskText) {
		if field := fieldOf(text); field != nil {
			reader.Text(field, text.Text)
		}
	})
}

func AskOptionTreeField(reads []AskOptionRead, text texttrees.AskText) *displaymodel.DisplayTree {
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

func AskOptionReads(options []model.AskOption) []AskOptionRead {
	if options == nil {
		return nil
	}
	reads := make([]AskOptionRead, len(options))
	for index, option := range options {
		reads[index] = AskOptionRead{AskOption: option}
	}
	return reads
}

func NewShapedAsk(ask model.Ask, trees bool) ShapedAsk {
	read := ShapedAsk{Ask: ask}
	ShapeBuilt(trees, read.Shape)
	return read
}

func AskAnswerReads(answers []model.AskAnswer, reader *DisplayTreeReader) []displaymodel.AskAnswerWithTree {
	if answers == nil {
		return nil
	}
	reads := make([]displaymodel.AskAnswerWithTree, len(answers))
	for index := range answers {
		reads[index] = displaymodel.AskAnswerWithTree{AskAnswer: answers[index]}
		reader.TextOf(&reads[index].TextTree, answers[index].Text)
		RegisterChosenLabels(reader, &reads[index])
	}
	return reads
}

func AskEditReads(edits []model.AskEdit, reader *DisplayTreeReader) []AskEditRead {
	if edits == nil {
		return nil
	}
	reads := make([]AskEditRead, len(edits))
	for index, edit := range edits {
		reads[index] = AskEditRead{AskEdit: edit, Previous: AskEditPreviousRead{
			AskEditPrevious: edit.Previous,
			Options:         AskOptionReads(edit.Previous.Options),
		}}
		previous := &reads[index].Previous
		RegisterAskTexts(reader, texttrees.AskEditPreviousContent(edit.Previous), previous.treeField)
	}
	return reads
}

func (p *AskEditPreviousRead) treeField(text texttrees.AskText) *displaymodel.DisplayTree {
	return AskWordingTreeField(&p.QuestionTree, p.Options, text)
}

func AskWordingTreeField(question *displaymodel.DisplayTree, options []AskOptionRead, text texttrees.AskText) *displaymodel.DisplayTree {
	if text.Field == texttrees.AskQuestionText {
		return question
	}
	return AskOptionTreeField(options, text)
}

type ReplyBlockRead struct {
	model.ReplyBlock
	TextTree      displaymodel.DisplayTree `json:"text_tree,omitempty"`
	QuoteWithheld bool                     `json:"quote_withheld,omitempty" description:"True where the reply quotes words that this answer leaves out, because the post they are of was deleted or because the caller does not see the project that they name. The thread is then one that a list of threads with person=in holds."`
	model.NamedDocument
}

func newReplyBlockRead(block *model.ReplyBlock, reader *DisplayTreeReader) *ReplyBlockRead {
	if block == nil {
		return nil
	}
	read := &ReplyBlockRead{ReplyBlock: *block, QuoteWithheld: block.QuoteWithheld, NamedDocument: model.NamedDocumentOf(block.Scope)}
	owner, excerpt := ReplyBlockOwner(block.Node), block.Text
	if itemBodyBlock(owner) {
		excerpt = pmdoc.PieceMarkdown(excerpt)
	}
	reader.TextIn(texttrees.ModeOfKind(string(owner)), &read.TextTree, excerpt)
	return read
}

type MentionRead struct {
	model.Mention
	AddedAt *time.Time `json:"added_at,omitempty"`
}

type ShapedComment struct {
	model.Comment
	Moved       bool                     `json:"moved,omitempty" description:"True on a comment that was a message: a reply in its thread goes to the mentions it was written with, those with no added_at."`
	AddressedTo string                   `json:"addressed_to,omitempty" description:"The one session or role that the comment was sent to as a message is: one a message route wrote or carried, or a person's comment on an issue, with no ask and no anchor, whose request gave one entry in mentions and a delivery. A reply that names nobody goes there. Left out where there is none."`
	Mentions    []MentionRead            `json:"mentions"`
	BodyTree    displaymodel.DisplayTree `json:"body_tree,omitempty"`
	ReplyBlock  *ReplyBlockRead          `json:"reply_block"`
	model.NamedDocument
}

func (c *ShapedComment) Shape(reader *DisplayTreeReader) {
	c.Moved = c.Comment.Moved
	c.AddressedTo = c.Comment.AddressedTo()
	c.Mentions = make([]MentionRead, len(c.Comment.Mentions))
	for index, mention := range c.Comment.Mentions {
		c.Mentions[index] = MentionRead{Mention: mention, AddedAt: mention.AddedAt}
	}
	c.ReplyBlock = newReplyBlockRead(c.Comment.ReplyBlock, reader)
	c.NamedDocument = model.NamedDocumentOf(c.Scope)
	reader.Body(&c.BodyTree, c.Comment.Body)
}

func NewShapedComment(comment model.Comment, trees bool) ShapedComment {
	read := ShapedComment{Comment: comment}
	ShapeBuilt(trees, read.Shape)
	return read
}

func ShapedComments(comments []model.Comment, reader *DisplayTreeReader) []ShapedComment {
	if comments == nil {
		return nil
	}
	reads := make([]ShapedComment, len(comments))
	for index := range comments {
		reads[index].Comment = comments[index]
		reads[index].Shape(reader)
	}
	return reads
}

type ShapedMessage struct {
	model.Message
	BodyTree   displaymodel.DisplayTree `json:"body_tree,omitempty"`
	ReplyBlock *ReplyBlockRead          `json:"reply_block"`
	model.NamedDocument
}

func (m *ShapedMessage) Shape(reader *DisplayTreeReader) {
	m.ReplyBlock = newReplyBlockRead(m.Message.ReplyBlock, reader)
	m.NamedDocument = model.NamedDocumentOf(m.Scope)
	reader.Body(&m.BodyTree, m.Message.Body)
}

func NewShapedMessage(message model.Message, trees bool) ShapedMessage {
	read := ShapedMessage{Message: message}
	ShapeBuilt(trees, read.Shape)
	return read
}

type ArtifactReviewRead struct {
	model.ArtifactReview
	ReasonTree displaymodel.DisplayTree `json:"reason_tree,omitempty"`
}

func (a *ArtifactReviewRead) Shape(reader *DisplayTreeReader) {
	reader.TextOf(&a.ReasonTree, a.Reason)
}

type ArtifactRead struct {
	model.Artifact
	Approval     *displaymodel.ArtifactApprovalWithTree `json:"approval,omitempty"`
	VersionCount *int                                   `json:"version_count,omitempty"`
}

func (a *ArtifactRead) shape(reader *DisplayTreeReader) {
	a.Approval = ArtifactApprovalWithTree(a.Artifact.Approval)
	if a.Approval != nil {
		reader.TextOf(&a.Approval.ReasonTree, a.Approval.Reason)
	}
}

func ArtifactReads(ctx context.Context, artifacts []model.Artifact, reader *DisplayTreeReader) []ArtifactRead {
	return ArtifactReadsWithVersionCounts(ctx, artifacts, nil, reader)
}

func ArtifactReadsWithVersionCounts(ctx context.Context, artifacts []model.Artifact, counts map[string]int, reader *DisplayTreeReader) []ArtifactRead {
	if artifacts == nil {
		return nil
	}
	reads := make([]ArtifactRead, len(artifacts))
	for index := range artifacts {
		reads[index].Artifact = VisibleArtifactAttribution(ctx, artifacts[index])
		if counts != nil {
			count := counts[artifacts[index].ID]
			reads[index].VersionCount = &count
		}
		reads[index].shape(reader)
	}
	return reads
}

type ArchitectureComponentRead struct {
	model.ArchitectureTreeComponent
	ProseTree displaymodel.DisplayTree `json:"prose_tree,omitempty"`
}

type ArchitectureTreeRead struct {
	model.ArchitectureTree
	NotArchitectural []ArchitectureTreeNoneRead      `json:"not_architectural"`
	RetiredLinks     []model.ArchitectureTreeRetired `json:"retired_links"`
	Components       []ArchitectureComponentRead     `json:"components"`
}

type HandoffRead struct {
	model.Handoff
	FieldTrees map[string]displaymodel.DisplayTree `json:"field_trees,omitempty"`
}

const handoffProofField = "proof"

var handoffPointerToken = strings.NewReplacer("~", "~0", "/", "~1")

func (h *HandoffRead) Shape(reader *DisplayTreeReader) {
	ShapeHandoffBody(reader, h.Body, &h.FieldTrees)
}

func ShapeHandoffBody(reader *DisplayTreeReader, body string, trees *map[string]displaymodel.DisplayTree) {
	*trees = nil
	if reader == nil {
		return
	}
	for pointer, text := range HandoffTexts(body) {
		registerHandoffText(reader, trees, pointer, text)
	}
}

func HandoffTexts(body string) iter.Seq2[string, string] {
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

func registerHandoffText(reader *DisplayTreeReader, trees *map[string]displaymodel.DisplayTree, pointer, text string) {
	reader.textInto(func(tree json.RawMessage) {
		if *trees == nil {
			*trees = make(map[string]displaymodel.DisplayTree)
		}
		(*trees)[pointer] = displaymodel.DisplayTree(tree)
	}, text)
}

func NewAskAnswerWithTree(answer *model.AskAnswer, reader *DisplayTreeReader) *displaymodel.AskAnswerWithTree {
	read := askAnswerWithTree(answer)
	if read != nil {
		reader.TextOf(&read.TextTree, answer.Text)
		RegisterChosenLabels(reader, read)
	}
	return read
}

func askAnswerWithTree(answer *model.AskAnswer) *displaymodel.AskAnswerWithTree {
	if answer == nil {
		return nil
	}
	return &displaymodel.AskAnswerWithTree{AskAnswer: *answer}
}

func ArtifactApprovalWithTree(approval *model.ArtifactApproval) *displaymodel.ArtifactApprovalWithTree {
	if approval == nil {
		return nil
	}
	return &displaymodel.ArtifactApprovalWithTree{ArtifactApproval: *approval}
}

func NewAskResolutionWithTree(resolution *model.AskResolution, reader *DisplayTreeReader) *displaymodel.AskResolutionWithTree {
	read := AskResolutionWithTree(resolution)
	if read != nil {
		reader.Text(&read.ReasonTree, resolution.Reason)
	}
	return read
}

func AskResolutionWithTree(resolution *model.AskResolution) *displaymodel.AskResolutionWithTree {
	if resolution == nil {
		return nil
	}
	return &displaymodel.AskResolutionWithTree{AskResolution: *resolution}
}

func RegisterChosenLabels(reader *DisplayTreeReader, answer *displaymodel.AskAnswerWithTree) {
	if answer == nil {
		return
	}
	RegisterSelectedLabels(reader, answer.Selected, &answer.SelectedTrees)
}

func RegisterSelectedLabels(reader *DisplayTreeReader, selected []string, trees *[]displaymodel.DisplayTree) {
	if reader == nil || len(selected) == 0 {
		return
	}
	*trees = make([]displaymodel.DisplayTree, len(selected))
	for index, label := range selected {
		reader.Text(&(*trees)[index], label)
	}
}
