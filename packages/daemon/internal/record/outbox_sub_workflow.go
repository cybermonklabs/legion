package record

import (
	"crypto/sha256"
	"fmt"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

type SubWorkflowBindRequest struct {
	Issue      string `json:"issue"`
	Generation uint64 `json:"generation"`
	Task       string `json:"task"`
	BlockID    string `json:"block_id"`
	ArtifactID string `json:"artifact_id,omitempty"`
	Version    int    `json:"version,omitempty"`
}

func (SubWorkflowBindRequest) OutboxKind() OutboxKind { return OutboxKindSubWorkflowBind }

// RequestKey stays the same across a carry and fits Dispatch's header even when
// the occurrence ID contains characters the header does not accept.
func (r SubWorkflowBindRequest) RequestKey() string {
	digest := sha256.Sum256([]byte(r.Issue + "\x00" + r.BlockID))
	return fmt.Sprintf("sub-workflow-bind:%x", digest)
}

type SubWorkflowInclusionRequest struct {
	Issue       string   `json:"issue"`
	Generation  uint64   `json:"generation"`
	Repo        string   `json:"repo"`
	Number      int      `json:"number"`
	Head        string   `json:"head"`
	MergeCommit string   `json:"merge_commit"`
	Children    []string `json:"children"`
}

func (SubWorkflowInclusionRequest) OutboxKind() OutboxKind { return OutboxKindSubWorkflowInclusion }

func validateQueuedPayload(issue string, payload OutboxPayload) error {
	switch p := payload.(type) {
	case SubWorkflowBindRequest:
		if !claim.IsIssueKey(issue) || p.Issue != issue || p.Generation == 0 || p.Task == "" || p.BlockID == "" {
			return fmt.Errorf("a sub-workflow bind requires its declaring issue, generation, task and block")
		}
	case SubWorkflowInclusionRequest:
		if !claim.IsIssueKey(issue) || p.Issue != issue || p.Generation == 0 || p.Repo == "" || p.Number <= 0 ||
			!commitid.Valid(p.Head) || !commitid.Valid(p.MergeCommit) || len(p.Children) == 0 {
			return fmt.Errorf("a sub-workflow inclusion requires the declaring issue and generation, the merged pull request and its final head, the merge commit and the children")
		}
		for _, child := range p.Children {
			if !claim.IsIssueKey(child) || child == issue || claim.ProjectOfKey(child) != claim.ProjectOfKey(issue) {
				return fmt.Errorf("invalid sub-workflow inclusion child %q for %s", child, issue)
			}
		}
	default:
		return validateOutboxPayload(issue, payload)
	}
	return nil
}
