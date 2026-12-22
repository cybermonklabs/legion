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

// payloadCatchUp is a catch-up's keys as internal/record writes them: Kept is a list of decisions,
// read only for whether it names any.
type payloadCatchUp struct {
	Generation uint64          `json:"generation"`
	Launch     uint64          `json:"launch"`
	Kept       json.RawMessage `json:"kept"`
}

// IdentityOf is the identity of a raise of kind carrying payload. It reads only the keys kind's
// payload names, because one key name has a different type in different kinds (a hook prompt's
// pullRequest is the text "owner/repo#n", a merge forward's is a number).
func IdentityOf(kind string, payload []byte) (Identity, error) {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(payload, &keys); err != nil {
		return Identity{}, fmt.Errorf("read the record ids of a %s message: %w", kind, err)
	}
	var failed error
	read := func(key string, into any) {
		raw, ok := keys[key]
		if !ok || failed != nil || string(raw) == "null" {
			return
		}
		if err := json.Unmarshal(raw, into); err != nil {
			failed = fmt.Errorf("read the record ids of a %s message: %s: %w", kind, key, err)
		}
	}
	var id Identity
	read("role", &id.Role)
	read("claim", &id.Claim)
	switch kind {
	case "notice", "controller_notice":
		read("kind", &id.SubKind)
		read("ownerStep", &id.Refs.OwnerStep)
		read("resend_of", &id.Refs.ResendOf)
		read("decision", &id.Refs.Decision)
		var catchUp *payloadCatchUp
		read("catch_up", &catchUp)
		if catchUp != nil {
			kept := len(catchUp.Kept) != 0 && string(catchUp.Kept) != "null"
			id.Refs.CatchUp = &CatchUp{Generation: catchUp.Generation, Launch: catchUp.Launch, Kept: kept}
		}
	case "role_message":
		read("conflict", &id.Refs.Conflict)
	case "update_ask":
		read("round", &id.Refs.Round)
		read("pod", &id.Refs.Pod)
	case "merge_queue_removal":
		id.Role = "merger"
		read("repo", &id.Refs.Repo)
		read("number", &id.Refs.Number)
		read("head", &id.Refs.Head)
	case "merge_forward":
		read("step", &id.SubKind)
		read("repo", &id.Refs.Repo)
		read("pullRequest", &id.Refs.PullRequest)
		read("head", &id.Refs.Head)
	}
	if failed != nil {
		return Identity{}, failed
	}
	return id, nil
}
