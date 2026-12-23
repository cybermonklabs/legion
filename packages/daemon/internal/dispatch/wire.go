package dispatch

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

type issueSummaryResponse struct {
	Key      string  `json:"key"`
	Title    string  `json:"title"`
	Status   string  `json:"status"`
	Parent   *string `json:"parent"`
	Rank     string  `json:"rank"`
	Priority *int    `json:"priority"`
	// ResolvedPriority is raw so that an absent field, a Dispatch release that resolves no
	// priority, reads apart from a present null (resolvedPriority).
	ResolvedPriority json.RawMessage   `json:"resolved_priority"`
	PriorityFrom     *string           `json:"priority_from"`
	Labels           []string          `json:"labels"`
	LastSeq          int64             `json:"last_seq"`
	RankRevision     *int64            `json:"rank_revision"`
	CreatedAt        IssueCreationTime `json:"created_at"`
	ResolvedRepo     *string           `json:"resolved_repo"`
	BlockedBy        []string          `json:"blocked_by"`
	Claim            *claimResponse    `json:"claim"`
	// PrimaryArtifactID is the issue's spec, "" for an issue that holds none.
	PrimaryArtifactID string `json:"primary_artifact_id"`
}

// summary is the row as IssueSummary: one issue of Dispatch's listing.
func (r issueSummaryResponse) summary() IssueSummary {
	return IssueSummary{
		Key:               r.Key,
		CreatedAt:         r.CreatedAt.Time,
		Title:             r.Title,
		Status:            r.Status,
		Parent:            r.Parent,
		Rank:              r.Rank,
		Priority:          r.Priority,
		Resolved:          resolvedPriority(r.ResolvedPriority, r.PriorityFrom),
		HandedOver:        CarriesLegionLabel(r.Labels),
		Labels:            r.Labels,
		PrimaryArtifactID: r.PrimaryArtifactID,
		LastSeq:           r.LastSeq,
		RankRevision:      r.RankRevision,
		ResolvedRepo:      deref(r.ResolvedRepo),
		BlockedBy:         r.BlockedBy,
		ClaimedBy:         r.Claim.holder(),
		ClaimUnread:       r.Claim.unread(),
	}
}

type issueResponse struct {
	Key                    string            `json:"key"`
	Project                string            `json:"project"`
	CreatedAt              IssueCreationTime `json:"created_at"`
	Title                  string            `json:"title"`
	Status                 string            `json:"status"`
	Parent                 *string           `json:"parent"`
	Rank                   string            `json:"rank"`
	Priority               *int              `json:"priority"`
	ResolvedPriority       json.RawMessage   `json:"resolved_priority"`
	PriorityFrom           *string           `json:"priority_from"`
	Labels                 []string          `json:"labels"`
	PrimaryArtifactID      string            `json:"primary_artifact_id"`
	VerificationArtifactID string            `json:"verification_artifact_id"`
	LastSeq                int64             `json:"last_seq"`
	RankRevision           *int64            `json:"rank_revision"`
	ResolvedRepo           *string           `json:"resolved_repo"`
	BlockedBy              []string          `json:"blocked_by"`
	Claim                  *claimResponse    `json:"claim"`
	// ExternalLinks is nil where the answer carries no `external_links`, or a null, and a slice,
	// empty for an issue with none, where it carries a list (Issue.LinksKnown).
	ExternalLinks []IssueLink `json:"external_links"`
}

// issue is the response as Issue: the issue as Dispatch's row read of one issue answers it
// (IssueRow's GET /api/v2/issues/{key}?exclude=artifacts), as the detail reads IssueRow falls
// back to answer it, and as Dispatch's PATCH of an issue answers it.
func (r issueResponse) issue() Issue {
	return Issue{
		Key:                    r.Key,
		Project:                r.Project,
		CreatedAt:              r.CreatedAt.Time,
		Title:                  r.Title,
		Status:                 r.Status,
		Parent:                 r.Parent,
		Rank:                   r.Rank,
		Priority:               r.Priority,
		Resolved:               resolvedPriority(r.ResolvedPriority, r.PriorityFrom),
		Labels:                 r.Labels,
		HandedOver:             CarriesLegionLabel(r.Labels),
		PrimaryArtifactID:      r.PrimaryArtifactID,
		VerificationArtifactID: r.VerificationArtifactID,
		LastSeq:                r.LastSeq,
		RankRevision:           r.RankRevision,
		ResolvedRepo:           deref(r.ResolvedRepo),
		BlockedBy:              r.BlockedBy,
		Claim:                  r.Claim.claim(),
		ClaimUnread:            r.Claim.unread(),
		Links:                  r.ExternalLinks,
		LinksKnown:             r.ExternalLinks != nil,
	}
}

// IssueCreationTime decodes an unreadable date as unknown so it cannot enroll an
// issue in a hash experiment or prevent ordinary admission.
type IssueCreationTime struct{ time.Time }

func (t *IssueCreationTime) UnmarshalJSON(data []byte) error {
	var at time.Time
	if at.UnmarshalJSON(data) != nil {
		at = time.Time{}
	}
	t.Time = at.UTC()
	return nil
}

// resolvedPriority is a read's `resolved_priority` and `priority_from`: nil where the read carries no
// `resolved_priority`, and else its level, nil for a present null, and the issue it comes from. A
// value that is no integer at all reads as a present null: Dispatch writes none, and the issue's own
// fields are still read. A `priority_from` that is no issue key reads as none, as null and empty do:
// the state serves it as `priorityFrom`, which its readers take for an issue key (the plugin's
// schema refuses the whole state for one that is not), and these reads have no channel to name it
// on, as they have none for the level that is no integer.
func resolvedPriority(raw json.RawMessage, from *string) *ResolvedPriority {
	if raw == nil {
		return nil
	}
	resolved := &ResolvedPriority{}
	if key := deref(from); claim.IsIssueKey(key) {
		resolved.From = key
	}
	if err := json.Unmarshal(raw, &resolved.Priority); err != nil {
		resolved.Priority = nil
	}
	return resolved
}

// claimResponse is an issue's claim as Dispatch's issue reads serve it (null for none).
type claimResponse struct {
	Actor actor `json:"actor"`
}

func (c *claimResponse) claim() *Claim {
	if c == nil || c.unread() {
		return nil
	}
	return &Claim{Kind: c.Actor.Kind, ID: c.Actor.ID}
}

// unread says the read showed a claim that names no actor: not nobody, but a claim the daemon
// cannot name, as intake's decoder takes the same claim on an issue event.
func (c *claimResponse) unread() bool {
	return c != nil && (c.Actor.Kind == "" || c.Actor.ID == "")
}

func (c *claimResponse) holder() string {
	return c.claim().Holder()
}

type issueEventResponse struct {
	Seq       int64           `json:"seq"`
	Type      string          `json:"type"`
	CreatedAt time.Time       `json:"created_at"`
	Payload   json.RawMessage `json:"payload"`
}

type artifactResponse struct {
	IssueKey *string           `json:"issue_key"`
	Slug     string            `json:"slug"`
	Primary  bool              `json:"primary"`
	Role     string            `json:"role"`
	Approval *approvalResponse `json:"approval"`
}

// issueArtifactResponse is one entry of an issue's artifact list as Dispatch answers it, with the
// number of each version it lists and none of the rest of the version.
type issueArtifactResponse struct {
	ID       string `json:"id"`
	Slug     string `json:"slug"`
	Kind     string `json:"kind"`
	Primary  bool   `json:"primary"`
	Role     string `json:"role"`
	Versions []struct {
		Number int `json:"number"`
	} `json:"versions"`
}

// reviewResponse is one review of a document's review list as Dispatch answers it, the request it
// answered and its content digests left undecoded. Kind and CarriesVersion are each the raw value
// of their key, nil where the review holds no such key, so an absent key reads apart from a
// present null (DecodeReviewKind, DecodeCarriesVersion).
type reviewResponse struct {
	Version        int             `json:"version"`
	State          string          `json:"state"`
	Kind           json.RawMessage `json:"kind"`
	CarriesVersion json.RawMessage `json:"carries_version"`
	Actor          actor           `json:"actor"`
	Reason         *string         `json:"reason"`
	CreatedAt      time.Time       `json:"created_at"`
}

// versionBlocksResponse is a document version as GET …/versions/{n}?blocks=true answers it: its
// markdown, its number, and its typed blocks, nil when Dispatch sent no blocks key.
type versionBlocksResponse struct {
	Markdown string                `json:"markdown"`
	Number   int                   `json:"number"`
	Blocks   *[]versionBlockAnswer `json:"blocks"`
}

// versionBlockAnswer is one block of that answer: its id, type, byte range in the answer's
// markdown and attributes, each a name and the value its opening line writes.
type versionBlockAnswer struct {
	ID         string `json:"id"`
	BlockID    string `json:"block_id"`
	Type       string `json:"type"`
	From       int    `json:"from"`
	To         int    `json:"to"`
	Attributes []struct {
		Name  string         `json:"name"`
		Value attributeValue `json:"value"`
	} `json:"attributes"`
}

// attributeValue is a typed block attribute's value as Dispatch serves it: a JSON string for
// every kind but `minutes`, whose value Dispatch serves as the JSON number of whole minutes it
// holds (a plan task's size). The daemon holds either as text: the string itself, or the number's
// decimal text as the plan document writes it. An absent value or a null is "", as a string field
// reads it; any other JSON value is an error, which fails the read.
type attributeValue string

func (v *attributeValue) UnmarshalJSON(data []byte) error {
	var text string
	if err := json.Unmarshal(data, &text); err == nil {
		*v = attributeValue(text)
		return nil
	}
	var number json.Number
	if err := json.Unmarshal(data, &number); err != nil {
		return fmt.Errorf("attribute value %s is neither a JSON string nor a JSON number", data)
	}
	*v = attributeValue(number.String())
	return nil
}

type approvalResponse struct {
	State         string  `json:"state"`
	LatestVersion int     `json:"latest_version"`
	Version       *int    `json:"version"`
	Reason        *string `json:"reason"`
	// AskID and WaitingOn name the open approval request and whose turn it waits on, sent while
	// State is awaiting.
	AskID     *string `json:"ask_id"`
	WaitingOn string  `json:"waiting_on"`
	// At is the latest review's created_at and Seq its event's sequence on the issue; a Dispatch
	// that predates the sequence, or a review recorded before it kept one, sends no seq.
	At  *string `json:"at"`
	Seq *int64  `json:"seq"`
	// By is who gave the review State shows, and is absent where Dispatch names nobody.
	By *actor `json:"by"`
	// CurrentSHA256 and DigestOwed are Dispatch's hash-gate verdict on the latest version, each nil
	// where Dispatch sends none or null: DigestOwed is a pointer so that an absent digest_owed reads
	// apart from false.
	CurrentSHA256 *string `json:"current_sha256"`
	DigestOwed    *bool   `json:"digest_owed"`
	// Kind and CarriesVersion are the latest review's, each the raw value of its key, nil where
	// the approval holds no such key: Dispatch leaves kind out while no review stands.
	Kind           json.RawMessage `json:"kind"`
	CarriesVersion json.RawMessage `json:"carries_version"`
}

// DecodeReviewKind is a review's `kind` as Dispatch's record holds it, raw the value of the key:
// nil where the record holds no `kind` key, a pointer to the string it holds, and a pointer to the
// empty string for a present null or a value that is no string, which no rule reads as a
// person's. The reads of a review (the reviews list, the approval read and the payload of a review
// event) take it alike.
func DecodeReviewKind(raw json.RawMessage) *string {
	if raw == nil {
		return nil
	}
	var kind string
	if json.Unmarshal(raw, &kind) != nil {
		kind = ""
	}
	return &kind
}

// DecodeCarriesVersion is a review's `carries_version` as Dispatch's record holds it, raw the value
// of the key: known is whether the record holds the key at all, and version is nil for a present
// null, a review that is no carry, and the version of the person's approval the review is
// Dispatch's carry of for a version of 1 or more. Any other value is an error: no Dispatch writes
// one, and a read that took it as no carry could let a carry's approval queue a parked root.
func DecodeCarriesVersion(raw json.RawMessage) (version *int, known bool, err error) {
	if raw == nil {
		return nil, false, nil
	}
	if err = json.Unmarshal(raw, &version); err != nil {
		return nil, true, fmt.Errorf("carries_version %s is no version: %w", raw, err)
	}
	if version != nil && *version < 1 {
		return nil, true, fmt.Errorf("carries_version %d is no version: a version is 1 or more", *version)
	}
	return version, true, nil
}

// askReadResponse is one ask as GET /api/v1/asks/{id} answers it, its thread left undecoded: the
// ask's state, the login of the person its answer names (no answer for an ask nobody answered),
// and the actor its resolution names (no resolution for an open or answered ask).
type askReadResponse struct {
	Ask struct {
		State  string `json:"state"`
		Answer *struct {
			User string `json:"user"`
		} `json:"answer"`
		Resolution *struct {
			Actor actor `json:"actor"`
		} `json:"resolution"`
	} `json:"ask"`
}

// handoffResponse is a handoff record as Dispatch answers its write or a read of it. Body is the
// record's text, which a read of one record answers (the latest and the by-id routes) and a write's
// answer leaves empty: what it says is the next role's to read, and the daemon reads it for one
// thing only, to tell its own record from another of the same phase and session
// (HTTPClient.WriteHandoff's recovery of a lost answer). CheckStatesSerial is absent on every
// record but a test record Dispatch stored a serial on, and handoff keeps it absent: a test record
// that carries none is told from one whose serial is 0.
type handoffResponse struct {
	ID       string `json:"id"`
	IssueKey string `json:"issue_key"`
	Phase    string `json:"phase"`
	Version  int    `json:"version"`
	Author   actor  `json:"author"`
	Body     string `json:"body"`
	// StepSession is the session of the step the record reports, which Dispatch answers on a record
	// the issue's own Legion daemon wrote and leaves out of one a session wrote of its own step.
	StepSession       string `json:"step_session"`
	CheckStatesSerial *int64 `json:"check_states_serial"`
}

func (r handoffResponse) handoff() Handoff {
	return Handoff{
		ID:                r.ID,
		IssueKey:          r.IssueKey,
		Phase:             r.Phase,
		Version:           r.Version,
		Author:            HandoffAuthor{Kind: r.Author.Kind, ID: r.Author.ID},
		StepSession:       r.StepSession,
		CheckStatesSerial: r.CheckStatesSerial,
	}
}

// handoffWriteBody is the body of a handoff write (HTTPClient.WriteHandoff): the session of the
// step the record reports, which the daemon names because its own token cannot prove that session,
// and the record's body, one JSON object as text. The record's author is the session the daemon's
// own broker token proves, so the body names no actor.
type handoffWriteBody struct {
	StepSession string `json:"step_session"`
	Body        string `json:"body"`
}

type actor struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type daemonWrite struct {
	Status                    string   `json:"status,omitempty"`
	Labels                    []string `json:"labels,omitempty"`
	LabelsAdd                 []string `json:"labels_add,omitempty"`
	ExpectedSequence          int64    `json:"expected_sequence,omitempty"`
	RefuseOpenForeignChildren bool     `json:"refuse_open_foreign_children,omitempty"`
	Body                      string   `json:"body,omitempty"`
	Actor                     actor    `json:"actor"`
}

// markedStatusWrite is the body of the marked status write (HTTPClient.SetStatusMarked). Each
// member is sent whatever its value, since the route requires status, expected_sequence and
// write_id: daemonWrite leaves out a zero expected_sequence.
type markedStatusWrite struct {
	Status           string `json:"status"`
	ExpectedSequence int64  `json:"expected_sequence"`
	WriteID          string `json:"write_id"`
	Actor            actor  `json:"actor"`
}

// artifactUpload is the body of a document upload: its name, its markdown, the daemon's actor and,
// where the upload replaces a version it read, the token of that version, all fields Dispatch's
// JSON upload reads.
type artifactUpload struct {
	Name         string              `json:"name"`
	Content      string              `json:"content"`
	Actor        actor               `json:"actor"`
	Precondition *uploadPrecondition `json:"precondition,omitempty"`
}

// uploadPrecondition is the precondition of an upload that replaces a version it read: that
// version's whole-document token.
type uploadPrecondition struct {
	Document string `json:"document"`
}

type gatedStepsWrite struct {
	Steps []string `json:"steps"`
	Actor actor    `json:"actor"`
}

type designGatesWrite struct {
	Gates []DesignGateDocument `json:"gates"`
	Open  *bool                `json:"open"`
	Actor actor                `json:"actor"`
}

// roleHoldersWrite is the body of the role-holder publication: the issue's whole set and the
// daemon's actor.
type roleHoldersWrite struct {
	Holders []RoleHolder `json:"holders"`
	Actor   actor        `json:"actor"`
}

type stepWrite struct {
	StepWrite
	Actor actor `json:"actor"`
}

type stepRatingWrite struct {
	StepWrite
	PlanRating
	Actor actor `json:"actor"`
}

type stepExperimentWrite struct {
	StepWrite
	StepExperiment
	Actor actor `json:"actor"`
}

// stepCommitsWrite is the body of a run's commits write: the run's identity, its commits and the
// daemon's actor.
type stepCommitsWrite struct {
	StepWrite
	StepCommits
	Actor actor `json:"actor"`
}

type planWrite struct {
	PlanWrite
	Actor actor `json:"actor"`
}

type attestationWrite struct {
	AttestationWrite
	Actor actor `json:"actor"`
}
