package documentkit

import (
	"context"
	"encoding/json"
	"iter"
	"maps"

	"slices"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

type ArtifactReviewRead struct {
	model.ArtifactReview
	ReasonTree displaymodel.DisplayTree `json:"reason_tree,omitempty"`
}

func (a *ArtifactReviewRead) Shape(reader *texttrees.Reader) {
	reader.TextOf(&a.ReasonTree, a.Reason)
}

type ArtifactRead struct {
	model.Artifact
	Approval     *displaymodel.ArtifactApprovalWithTree `json:"approval,omitempty"`
	VersionCount *int                                   `json:"version_count,omitempty"`
}

func (a *ArtifactRead) Shape(reader *texttrees.Reader) {
	a.Approval = ArtifactApprovalWithTree(a.Artifact.Approval)
	if a.Approval != nil {
		reader.TextOf(&a.Approval.ReasonTree, a.Approval.Reason)
	}
}

func ArtifactReadsWithVersionCounts(ctx context.Context, artifacts []model.Artifact, counts map[string]int, reader *texttrees.Reader) []ArtifactRead {
	if artifacts == nil {
		return nil
	}
	reads := make([]ArtifactRead, len(artifacts))
	for index := range artifacts {
		reads[index].Artifact = core.VisibleArtifactAttribution(ctx, artifacts[index])
		if counts != nil {
			count := counts[artifacts[index].ID]
			reads[index].VersionCount = &count
		}
		reads[index].Shape(reader)
	}
	return reads
}

type HandoffRead struct {
	model.Handoff
	FieldTrees map[string]displaymodel.DisplayTree `json:"field_trees,omitempty"`
}

const handoffProofField = "proof"

var handoffPointerToken = strings.NewReplacer("~", "~0", "/", "~1")

func (h *HandoffRead) Shape(reader *texttrees.Reader) {
	ShapeHandoffBody(reader, h.Body, &h.FieldTrees)
}

func ShapeHandoffBody(reader *texttrees.Reader, body string, trees *map[string]displaymodel.DisplayTree) {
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

func registerHandoffText(reader *texttrees.Reader, trees *map[string]displaymodel.DisplayTree, pointer, text string) {
	reader.TextInto(func(tree json.RawMessage) {
		if *trees == nil {
			*trees = make(map[string]displaymodel.DisplayTree)
		}
		(*trees)[pointer] = displaymodel.DisplayTree(tree)
	}, text)
}

func ArtifactApprovalWithTree(approval *model.ArtifactApproval) *displaymodel.ArtifactApprovalWithTree {
	if approval == nil {
		return nil
	}
	return &displaymodel.ArtifactApprovalWithTree{ArtifactApproval: *approval}
}

func NewAskResolutionWithTree(resolution *model.AskResolution, reader *texttrees.Reader) *displaymodel.AskResolutionWithTree {
	read := texttrees.AskResolutionWithTree(resolution)
	if read != nil {
		reader.Text(&read.ReasonTree, resolution.Reason)
	}
	return read
}
