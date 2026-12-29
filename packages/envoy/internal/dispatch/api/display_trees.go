package api

import (
	"context"
	"encoding/json"
	"iter"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func varyOnDisplayTrees(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", texttrees.Header)
		handler(w, r)
	}
}

type shapedMessage struct {
	model.Message
	BodyTree   displaymodel.DisplayTree     `json:"body_tree,omitempty"`
	ReplyBlock *displaymodel.ReplyBlockRead `json:"reply_block"`
	model.NamedDocument
}

func (m *shapedMessage) shape(reader *texttrees.Reader) {
	m.ReplyBlock = texttrees.NewReplyBlockRead(m.Message.ReplyBlock, reader)
	m.NamedDocument = model.NamedDocumentOf(m.Scope)
	reader.Body(&m.BodyTree, m.Message.Body)
}

func newShapedMessage(message model.Message, trees bool) shapedMessage {
	read := shapedMessage{Message: message}
	texttrees.ShapeBuilt(trees, read.shape)
	return read
}

func shapedMessages(messages []model.Message, reader *texttrees.Reader) []shapedMessage {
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

func (a *artifactReviewRead) shape(reader *texttrees.Reader) {
	reader.TextOf(&a.ReasonTree, a.Reason)
}

func artifactReviewReads(reviews []model.ArtifactReview, reader *texttrees.Reader) []artifactReviewRead {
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

func (a *artifactRead) shape(reader *texttrees.Reader) {
	a.Approval = artifactApprovalWithTree(a.Artifact.Approval)
	if a.Approval != nil {
		reader.TextOf(&a.Approval.ReasonTree, a.Approval.Reason)
	}
}

func newArtifactApprovalRead(approval model.ArtifactApproval, trees bool) displaymodel.ArtifactApprovalWithTree {
	read := displaymodel.ArtifactApprovalWithTree{ArtifactApproval: approval}
	texttrees.ShapeBuilt(trees, func(reader *texttrees.Reader) {
		reader.TextOf(&read.ReasonTree, approval.Reason)
	})
	return read
}

func artifactReads(ctx context.Context, artifacts []model.Artifact, reader *texttrees.Reader) []artifactRead {
	return artifactReadsWithVersionCounts(ctx, artifacts, nil, reader)
}

func artifactReadsWithVersionCounts(ctx context.Context, artifacts []model.Artifact, counts map[string]int, reader *texttrees.Reader) []artifactRead {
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

func (h *handoffRead) shape(reader *texttrees.Reader) {
	shapeHandoffBody(reader, h.Body, &h.FieldTrees)
}

func shapeHandoffBody(reader *texttrees.Reader, body string, trees *map[string]displaymodel.DisplayTree) {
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

func registerHandoffText(reader *texttrees.Reader, trees *map[string]displaymodel.DisplayTree, pointer, text string) {
	reader.TextInto(func(tree json.RawMessage) {
		if *trees == nil {
			*trees = make(map[string]displaymodel.DisplayTree)
		}
		(*trees)[pointer] = displaymodel.DisplayTree(tree)
	}, text)
}

func artifactApprovalWithTree(approval *model.ArtifactApproval) *displaymodel.ArtifactApprovalWithTree {
	if approval == nil {
		return nil
	}
	return &displaymodel.ArtifactApprovalWithTree{ArtifactApproval: *approval}
}

func newAskResolutionWithTree(resolution *model.AskResolution, reader *texttrees.Reader) *displaymodel.AskResolutionWithTree {
	read := texttrees.AskResolutionWithTree(resolution)
	if read != nil {
		reader.Text(&read.ReasonTree, resolution.Reason)
	}
	return read
}
