package raises

import (
	"encoding/json"
	"fmt"
)

// Identity is what message_raises keeps of a raise beside its issue and kind: the word of what it is
// about (SubKind: a notice's kind, a merge forward's step, empty for the other kinds), the role and
// the claim it is for, as its payload names them, and the ids of the records it names (Refs). Each
// is what a reader of the store asks of a queued message: whether a message of this kind about
// this record to this recipient is queued (internal/record's ControllerNoticePending,
// OwnerStepPending, QueuedMergeForwardAsk, QueuedConflictNotice, OlderRoleMessageQueued;
// internal/store's QueuedUpdateAsks and its idle rule), which claim a pause holds it for, and what
// the fallback of a raise whose words were lost names. None of it is a message's words.
type Identity struct {
	SubKind string
	Role    string
	Claim   string
	Refs    Refs
}

// Refs is the record ids a raise names, under the keys of its payload that name them.
type Refs struct {
	// OwnerStep is an owner-step notice's run (record.NoticeStep).
	OwnerStep *OwnerStep `json:"ownerStep,omitempty"`
	// ResendOf is the raise a notice is a copy of (record.Notice.ResendOf).
	ResendOf int64 `json:"resend_of,omitempty"`
	// CatchUp is a catch-up's generation and launch, and whether it claimed kept decisions
	// (record.CatchUp).
	CatchUp *CatchUp `json:"catch_up,omitempty"`
	// Decision is the decision a parked-decision notice relays (record.Notice.Decision).
	Decision string `json:"decision,omitempty"`
	// Conflict is the conflict a conflict notice applies to (record.ConflictDelivery).
	Conflict *Conflict `json:"conflict,omitempty"`
	// Repo, Number and Head are the pull request and head a merge-queue or merge-forward message is
	// of; PullRequest is a merge forward's number.
	Repo        string `json:"repo,omitempty"`
	Number      int    `json:"number,omitempty"`
	PullRequest int    `json:"pullRequest,omitempty"`
	Head        string `json:"head,omitempty"`
	// Round and Pod are the update round and pod an update ask is of (record.UpdateAsk).
	Round string `json:"round,omitempty"`
	Pod   string `json:"pod,omitempty"`
}

// OwnerStep is record.NoticeStep's ids.
type OwnerStep struct {
	Task   string `json:"task"`
	Kind   string `json:"kind"`
	Place  int    `json:"place"`
	Starts int64  `json:"starts"`
}

// CatchUp is record.CatchUp's ids: Kept says it names kept decisions, which parked_decisions and
// readmitted_approvals name it back by (claimed_by).
type CatchUp struct {
	Generation uint64 `json:"generation"`
	Launch     uint64 `json:"launch"`
	Kept       bool   `json:"kept,omitempty"`
}

// Conflict is record.ConflictDelivery's ids.
type Conflict struct {
	Generation uint64 `json:"generation"`
	Phase      string `json:"phase"`
	Repo       string `json:"repo"`
	Number     int    `json:"number"`
	Head       string `json:"head"`
}

// payloadIDs is every key of a message payload Identity reads, as internal/record writes them.
type payloadIDs struct {
	Kind        string          `json:"kind"`
	Role        string          `json:"role"`
	Claim       string          `json:"claim"`
	Step        string          `json:"step"`
	Head        string          `json:"head"`
	Repo        string          `json:"repo"`
	Number      int             `json:"number"`
	PullRequest int             `json:"pullRequest"`
	Round       string          `json:"round"`
	Pod         string          `json:"pod"`
	Decision    string          `json:"decision"`
	ResendOf    int64           `json:"resend_of"`
	OwnerStep   *OwnerStep      `json:"ownerStep"`
	Conflict    *Conflict       `json:"conflict"`
	CatchUp     *payloadCatchUp `json:"catch_up"`
}

type payloadCatchUp struct {
	Generation uint64          `json:"generation"`
	Launch     uint64          `json:"launch"`
	Kept       json.RawMessage `json:"kept"`
}

// IdentityOf is the identity of a raise of kind carrying payload.
func IdentityOf(kind string, payload []byte) (Identity, error) {
	var p payloadIDs
	if err := json.Unmarshal(payload, &p); err != nil {
		return Identity{}, fmt.Errorf("read the record ids of a %s message: %w", kind, err)
	}
	id := Identity{Role: p.Role, Claim: p.Claim}
	switch kind {
	case "notice", "controller_notice":
		id.SubKind = p.Kind
		id.Refs.OwnerStep, id.Refs.ResendOf, id.Refs.Decision = p.OwnerStep, p.ResendOf, p.Decision
		if p.CatchUp != nil {
			kept := len(p.CatchUp.Kept) != 0 && string(p.CatchUp.Kept) != "null"
			id.Refs.CatchUp = &CatchUp{Generation: p.CatchUp.Generation, Launch: p.CatchUp.Launch, Kept: kept}
		}
	case "role_message":
		id.Refs.Conflict = p.Conflict
	case "update_ask":
		id.Refs.Round, id.Refs.Pod = p.Round, p.Pod
	case "merge_queue_removal":
		id.Role = "merger"
		id.Refs.Repo, id.Refs.Number, id.Refs.Head = p.Repo, p.Number, p.Head
	case "merge_forward":
		id.SubKind = p.Step
		id.Refs.Repo, id.Refs.PullRequest, id.Refs.Head = p.Repo, p.PullRequest, p.Head
	}
	return id, nil
}
