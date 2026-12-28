package record

import (
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

type ForwardRead struct {
	ForwardMergeRead
	Answer *dispatch.ForwardMergeAnswer `json:"answer,omitempty"`
	Clean  bool                         `json:"clean,omitempty"`
}

// AttestationRead returns the carry read of this pull request and generation.
func (pr *PullRequest) AttestationRead(generation uint64) *ForwardRead {
	read := pr.ForwardRead
	if read == nil || !read.Carry || read.Generation != generation || read.Head != pr.HeadSHA ||
		read.Repo != pr.Repo || read.Number != pr.Number || read.Task != pr.Task || read.From == "" {
		return nil
	}
	return read
}

// AttestationForward supplies the answered pair to the attestation decision.
func (r *ForwardRead) AttestationForward() core.AttestationForward {
	if r == nil || r.Answer == nil || r.Answer.From != r.From || r.Answer.To != r.Head {
		return core.AttestationForward{}
	}
	carries, decided := r.Answer.Carries()
	if !decided {
		return core.AttestationForward{}
	}
	return core.AttestationForward{From: r.From, To: r.Head, Carries: carries}
}

// DeliveredAttestationCarry reports whether verifying still needs this pull request's carry read.
func (pr *PullRequest) DeliveredAttestationCarry(generation uint64) bool {
	return IssueMerged(pr) && pr.AttestationRead(generation).AttestationForward().Carries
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
