package record

import "github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"

type ForwardRead struct {
	ForwardMergeRead
	Answer *dispatch.ForwardMergeAnswer `json:"answer,omitempty"`
	Clean  bool                         `json:"clean,omitempty"`
}

// ReviewForward fences the observation to this base and head. Attestation reads can retry errors;
// only the one-shot observation may defer a stale-approval notice while its answer is pending.
func (pr *PullRequest) ReviewForward() (cleanFrom, pendingFrom string) {
	read := pr.ForwardRead
	if read == nil || pr.Base == "" || read.BaseBranch != pr.Base || read.Head != pr.HeadSHA ||
		read.Repo != pr.Repo || read.Number != pr.Number || read.Task != pr.Task || read.From == "" {
		return "", ""
	}
	if read.Clean && read.Answer != nil {
		return read.From, ""
	}
	if !read.Carry && read.Answer == nil {
		return "", read.From
	}
	return "", ""
}

type ForwardMergeRead struct {
	ID         string `json:"id"`
	Generation uint64 `json:"generation"`
	Task       string `json:"task"`
	Repo       string `json:"repo"`
	Number     int    `json:"number"`
	BaseBranch string `json:"baseBranch"`
	From       string `json:"from"`
	Head       string `json:"head"`
	Carry      bool   `json:"carry,omitempty"`
}

func (ForwardMergeRead) OutboxKind() OutboxKind { return OutboxKindForwardMergeRead }
