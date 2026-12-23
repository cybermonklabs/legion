package dispatch

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

type issueSummaryResponse struct {
	Key               string            `json:"key"`
	Title             string            `json:"title"`
	Status            string            `json:"status"`
	Parent            *string           `json:"parent"`
	Rank              string            `json:"rank"`
	Priority          *int              `json:"priority"`
	ResolvedPriority  json.RawMessage   `json:"resolved_priority"`
	PriorityFrom      *string           `json:"priority_from"`
	Labels            []string          `json:"labels"`
	LastSeq           int64             `json:"last_seq"`
	RankRevision      *int64            `json:"rank_revision"`
	CreatedAt         IssueCreationTime `json:"created_at"`
	ResolvedRepo      *string           `json:"resolved_repo"`
	BlockedBy         []string          `json:"blocked_by"`
	Claim             *claimResponse    `json:"claim"`
	PrimaryArtifactID string            `json:"primary_artifact_id"`
}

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
	ExternalLinks          []IssueLink       `json:"external_links"`
}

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

type claimResponse struct {
	Actor actor `json:"actor"`
}

func (c *claimResponse) claim() *Claim {
	if c == nil || c.unread() {
		return nil
	}
	return &Claim{Kind: c.Actor.Kind, ID: c.Actor.ID}
}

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

type reviewResponse struct {
	Version        int             `json:"version"`
	State          string          `json:"state"`
	Kind           json.RawMessage `json:"kind"`
	CarriesVersion json.RawMessage `json:"carries_version"`
	Actor          actor           `json:"actor"`
	Reason         *string         `json:"reason"`
	CreatedAt      time.Time       `json:"created_at"`
}

type versionBlocksResponse struct {
	Markdown string                `json:"markdown"`
	Number   int                   `json:"number"`
	Blocks   *[]versionBlockAnswer `json:"blocks"`
}

type versionBlockAnswer struct {
	ID         string `json:"id"`
	Type       string `json:"type"`
	From       int    `json:"from"`
	To         int    `json:"to"`
	Attributes []struct {
		Name  string         `json:"name"`
		Value attributeValue `json:"value"`
	} `json:"attributes"`
}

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
	State          string          `json:"state"`
	LatestVersion  int             `json:"latest_version"`
	Version        *int            `json:"version"`
	Reason         *string         `json:"reason"`
	AskID          *string         `json:"ask_id"`
	WaitingOn      string          `json:"waiting_on"`
	At             *string         `json:"at"`
	Seq            *int64          `json:"seq"`
	By             *actor          `json:"by"`
	CurrentSHA256  *string         `json:"current_sha256"`
	DigestOwed     *bool           `json:"digest_owed"`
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

type handoffResponse struct {
	ID          string `json:"id"`
	IssueKey    string `json:"issue_key"`
	Phase       string `json:"phase"`
	Version     int    `json:"version"`
	Author      actor  `json:"author"`
	Body        string `json:"body"`
	StepSession string `json:"step_session"`
}

func (r handoffResponse) handoff() Handoff {
	return Handoff{
		ID:          r.ID,
		IssueKey:    r.IssueKey,
		Phase:       r.Phase,
		Version:     r.Version,
		Author:      HandoffAuthor{Kind: r.Author.Kind, ID: r.Author.ID},
		StepSession: r.StepSession,
	}
}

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

type markedStatusWrite struct {
	Status           string `json:"status"`
	ExpectedSequence int64  `json:"expected_sequence"`
	WriteID          string `json:"write_id"`
	Actor            actor  `json:"actor"`
}

type artifactUpload struct {
	Name         string              `json:"name"`
	Content      string              `json:"content"`
	Actor        actor               `json:"actor"`
	Precondition *uploadPrecondition `json:"precondition,omitempty"`
}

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
