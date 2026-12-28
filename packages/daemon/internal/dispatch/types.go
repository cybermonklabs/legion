package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/httpoutage"
)

type Client interface {
	ListIssues(ctx context.Context, project string, statuses []string) ([]IssueSummary, error)
	ListChildren(ctx context.Context, parent string) ([]IssueSummary, error)
	DeliveryRank(ctx context.Context, project string, returned, starting, holding, waiting []string) (DeliveryRankAnswer, error)
	ForwardMerges(ctx context.Context, repo, base, from, to string) (ForwardMergeAnswer, error)
	ParkedLabelled(ctx context.Context, project string) ([]IssueSummary, error)
	IssueRow(ctx context.Context, key string) (Issue, error)
	IssueChildren(ctx context.Context, key string) ([]IssueChild, error)
	IssueResults(ctx context.Context, key string) (IssueResults, error)
	IssueResultsAt(ctx context.Context, key, commit string) (IssueResults, error)
	SetStatusAt(ctx context.Context, issue Issue, status string) (Issue, error)
	SetStatusAtKeyed(ctx context.Context, issue Issue, status, key string) (Issue, error)
	ReleaseClaim(ctx context.Context, key string) error
	HandOver(ctx context.Context, issue Issue, status string) error
	PostComment(ctx context.Context, key, body, idempotencyKey string) error
	NoticeBodiesSince(ctx context.Context, key string, since time.Time) ([]NoticeBody, error)
	Artifacts(ctx context.Context, key string) ([]Artifact, error)
	UploadArtifact(ctx context.Context, key, name, content string) (slug string, err error)
	ArtifactToken(ctx context.Context, key, slug string) (DocumentToken, error)
	UploadArtifactOver(ctx context.Context, key, name, content string, over DocumentToken) (slug string, err error)
	EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error)
	EventsPage(ctx context.Context, key string, after int64) (EventPage, error)
	IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error)
	ProjectEvent(ctx context.Context, project string, id int64) (json.RawMessage, bool, error)
	Approval(ctx context.Context, artifactID string) (Approval, error)
	Ask(ctx context.Context, id string) (Ask, error)
	Reviews(ctx context.Context, artifactID string) ([]Review, error)
	VersionBlocks(ctx context.Context, artifactID string, version int) ([]DocumentBlock, error)
	PlanDocument(ctx context.Context, artifactID string, version int) (DocumentVersion, error)
	ArtifactChanges(ctx context.Context, artifactID string, from, to int) (ArtifactChanges, error)
	ApprovedVersionBefore(ctx context.Context, artifactID string, version int) (int, []Review, error)
	WriteHandoff(ctx context.Context, write HandoffWrite) (Handoff, error)
	PutGatedSteps(ctx context.Context, project string, steps []string) error
	PutDesignGates(ctx context.Context, key string, gates []DesignGateDocument, open *bool) error
	PutRoleHolders(ctx context.Context, key string, holders []RoleHolder) error
	PutStep(ctx context.Context, key, id string, write StepWrite) error
	PutStepRating(ctx context.Context, key, id string, write StepWrite, rating PlanRating) error
	PutStepExperiment(ctx context.Context, key, id string, write StepWrite, experiment StepExperiment) error
	PutStepCommits(ctx context.Context, key, id string, write StepWrite, commits StepCommits) error
	PutPlan(ctx context.Context, key, id string, plan PlanWrite) error
	PutAttestation(ctx context.Context, issue string, key AttestationKey, write AttestationWrite) error
	WebhookAppInstalled(ctx context.Context, repo string) (bool, error)
	OutageJoin(ctx context.Context, join OutageJoin) (string, error)
	OutageEnd(ctx context.Context, project string, item, effect int64) error
}

type DesignGateDocument struct {
	Step       string `json:"step"`
	ArtifactID string `json:"artifact_id"`
	Holds      *bool  `json:"holds"`
}

type RoleHolder struct {
	Role      string `json:"role"`
	Session   string `json:"session"`
	Claim     string `json:"claim,omitempty"`
	WorksStep bool   `json:"works_step,omitempty"`
}

type StepWrite struct {
	Task       string        `json:"task"`
	Step       int           `json:"step"`
	Kind       string        `json:"kind"`
	Role       string        `json:"role"`
	Type       string        `json:"type"`
	Agent      string        `json:"agent"`
	Generation uint64        `json:"generation"`
	Session    *string       `json:"session,omitempty"`
	Model      *string       `json:"model,omitempty"`
	SetModel   *string       `json:"set_model,omitempty"`
	Answers    *[]ModelCalls `json:"answers,omitempty"`
	Profile    *string       `json:"profile,omitempty"`
	StartedAt  *time.Time    `json:"started_at,omitempty"`
	EndedAt    *time.Time    `json:"ended_at,omitempty"`
	Result     *string       `json:"result,omitempty"`
	ReturnedTo *int          `json:"returned_to,omitempty"`
	Report     *string       `json:"report,omitempty"`
	*StepPullRequest
}

func (w StepWrite) identity() StepWrite {
	return StepWrite{Task: w.Task, Step: w.Step, Kind: w.Kind, Role: w.Role, Type: w.Type, Agent: w.Agent, Generation: w.Generation}
}

type ModelCalls struct {
	Model string `json:"model"`
	Calls uint64 `json:"calls"`
}

type PlanRating struct {
	Rating int    `json:"rating"`
	Reason string `json:"rating_reason"`
}

type StepExperiment struct {
	Experiment string `json:"experiment"`
	Variant    string `json:"variant"`
}

type StepPullRequest struct {
	Repo   string `json:"repo"`
	Number int    `json:"pull_request"`
}

type StepCommits struct {
	StartCommit string `json:"start_commit,omitempty"`
	EndCommit   string `json:"end_commit,omitempty"`
}

type PlanWrite struct {
	Generation uint64 `json:"generation"`
	Source     string `json:"source"`
	*PlanDocument
	Tasks []PlanTask `json:"tasks"`
}

type PlanDocument struct {
	ArtifactID string `json:"artifact_id"`
	Version    int    `json:"version"`
}

type PlanTask struct {
	ID        string          `json:"id"`
	BlockID   string          `json:"block_id,omitempty"`
	Steps     []string        `json:"steps"`
	Needs     *[]string       `json:"needs,omitempty"`
	Attesters *[]PlanAttester `json:"attesters,omitempty"`
}

type PlanAttester struct {
	Task  string `json:"task"`
	Place int    `json:"place"`
}

type AttestationWrite struct {
	Step            string `json:"step"`
	TaskBlockID     string `json:"task_block_id,omitempty"`
	AttesterBlockID string `json:"attester_block_id,omitempty"`
	Entry           int64  `json:"entry"`
	Attempt         int    `json:"attempt"`
	SourceHead      string `json:"source_head"`
	ReadHead        string `json:"read_head"`
	Verdict         string `json:"verdict"`
	Report          string `json:"report,omitempty"`
}

type AttestationKey struct {
	Generation     uint64
	Task, Attester string
	Place          int
}

const LegionLabel = "legion"

var ParkedStatuses = []string{"backlog", "icebox"}

func Parked(status string) bool { return slices.Contains(ParkedStatuses, status) }

func CarriesLegionLabel(labels []string) bool {
	for _, label := range labels {
		if strings.EqualFold(label, LegionLabel) {
			return true
		}
	}
	return false
}

// LabelHandover is what one read of an issue says of a person's handover of it by the legion label,
// decided by the facts Dispatch keeps on the issue's row: the event that last moved its status, and
// the event, and the kind of actor, that last added the label.
type LabelHandover uint8

const (
	// LabelUnknown is a read of a labelled triage issue that does not say when its status last moved,
	// which event added the label or who added it: a label from before Dispatch kept these facts, a
	// history Dispatch could not read whole, or a Dispatch older than the facts. No door hands it over
	// and nobody is told; a person who sets the label again gives Dispatch fresh facts.
	LabelUnknown LabelHandover = iota
	// LabelOwed is a label a person added to a triage issue whose status has not moved since.
	LabelOwed
	// LabelAnswered is a person's label that a later status move answered, or a read that shows the
	// label off or the issue out of triage.
	LabelAnswered
	// LabelNotAPersons is a label a session or Dispatch itself added: no person handed the issue over.
	LabelNotAPersons
)

// LegionLabelByUnknown is the legion_label_by Dispatch serves where the issue carries the legion
// label and Dispatch does not know which event added it.
const LegionLabelByUnknown = "unknown"

func (h LabelHandover) String() string {
	switch h {
	case LabelOwed:
		return "owed"
	case LabelAnswered:
		return "answered"
	case LabelNotAPersons:
		return "not-a-person"
	}
	return "unknown"
}

func labelHandoverOf(status string, labels []string, facts HandoverFacts) LabelHandover {
	switch {
	case status != "triage" || !CarriesLegionLabel(labels):
		return LabelAnswered
	case facts.Unknown() != "":
		return LabelUnknown
	case !(Actor{Kind: facts.LegionLabelBy}).Person():
		return LabelNotAPersons
	case facts.StatusSeq <= facts.LegionLabelSeq:
		return LabelOwed
	}
	return LabelAnswered
}

// HandoverFacts are the three facts Dispatch serves on an issue's read and listing row: the seq of the
// event that last moved its status, and the seq and actor kind of the event that added the legion
// label it carries. A zero seq or an empty kind is a null Dispatch served; LegionLabelBy is
// LegionLabelByUnknown where the label stands and Dispatch does not know which event added it.
type HandoverFacts struct {
	StatusSeq      int64
	LegionLabelSeq int64
	LegionLabelBy  string
}

// Unknown names the facts a labelled issue's read leaves unknown, comma-separated, or "" when it
// gives all three.
func (f HandoverFacts) Unknown() string {
	var unknown []string
	if f.StatusSeq == 0 {
		unknown = append(unknown, "status_seq")
	}
	if f.LegionLabelSeq == 0 {
		unknown = append(unknown, "legion_label_seq")
	}
	if f.LegionLabelBy == "" || f.LegionLabelBy == LegionLabelByUnknown {
		unknown = append(unknown, "legion_label_by")
	}
	return strings.Join(unknown, ",")
}

func statusUnmovedSince(statusSeq, seq int64) bool { return statusSeq > 0 && statusSeq < seq }

type IssueSummary struct {
	Key               string
	CreatedAt         time.Time
	Title             string
	Status            string
	Parent            *string
	Rank              string
	HandedOver        bool
	Priority          *int
	Resolved          *ResolvedPriority
	Labels            []string
	PrimaryArtifactID string
	LastSeq           int64
	RankRevision      *int64
	ResolvedRepo      string
	BlockedBy         []string
	ClaimedBy         string
	ClaimUnread       bool
	StatusSeq         int64
	LegionLabelSeq    int64
	LegionLabelBy     string
}

func (s IssueSummary) HandoverFacts() HandoverFacts {
	return HandoverFacts{StatusSeq: s.StatusSeq, LegionLabelSeq: s.LegionLabelSeq, LegionLabelBy: s.LegionLabelBy}
}

func (s IssueSummary) LabelHandover() LabelHandover {
	return labelHandoverOf(s.Status, s.Labels, s.HandoverFacts())
}

func (s IssueSummary) Issue() Issue {
	var claim *Claim
	if kind, id, ok := strings.Cut(s.ClaimedBy, ":"); ok {
		claim = &Claim{Kind: kind, ID: id}
	}
	return Issue{Key: s.Key, CreatedAt: s.CreatedAt, Title: s.Title, Status: s.Status, Parent: s.Parent, Rank: s.Rank, Priority: s.Priority, Resolved: s.Resolved, Labels: s.Labels, HandedOver: s.HandedOver,
		PrimaryArtifactID: s.PrimaryArtifactID, LastSeq: s.LastSeq, RankRevision: s.RankRevision, ResolvedRepo: s.ResolvedRepo, BlockedBy: s.BlockedBy, Claim: claim, ClaimUnread: s.ClaimUnread,
		StatusSeq: s.StatusSeq, LegionLabelSeq: s.LegionLabelSeq, LegionLabelBy: s.LegionLabelBy}
}

type Issue struct {
	Key                    string
	Project                string
	CreatedAt              time.Time
	Title                  string
	Status                 string
	Parent                 *string
	Rank                   string
	Labels                 []string
	HandedOver             bool
	PrimaryArtifactID      string
	VerificationArtifactID string
	LastSeq                int64
	RankRevision           *int64
	Priority               *int
	Resolved               *ResolvedPriority
	ResolvedRepo           string
	BlockedBy              []string
	Claim                  *Claim
	ClaimUnread            bool
	Links                  []IssueLink
	LinksKnown             bool
	StatusSeq              int64
	LegionLabelSeq         int64
	LegionLabelBy          string
}

func (i Issue) HandoverFacts() HandoverFacts {
	return HandoverFacts{StatusSeq: i.StatusSeq, LegionLabelSeq: i.LegionLabelSeq, LegionLabelBy: i.LegionLabelBy}
}

func (i Issue) LabelHandover() LabelHandover {
	return labelHandoverOf(i.Status, i.Labels, i.HandoverFacts())
}

// StatusUnmovedSince says Dispatch served the event that last moved the issue's status, and that it
// came before seq.
func (i Issue) StatusUnmovedSince(seq int64) bool { return statusUnmovedSince(i.StatusSeq, seq) }

type IssueChild struct {
	Key    string `json:"key"`
	Status string `json:"status"`
}

type IssueLink struct {
	URL  string `json:"url"`
	Kind string `json:"kind"`
}

type ResolvedPriority struct {
	Priority *int
	From     string
}

type Claim struct {
	Kind string
	ID   string
}

func (c *Claim) Holder() string {
	if c == nil {
		return ""
	}
	return c.Kind + ":" + c.ID
}

type IssueResults struct {
	Issue                  string       `json:"issue"`
	VerificationArtifactID string       `json:"verification_artifact_id"`
	Checks                 []CheckBlock `json:"checks"`
}

type CheckBlock struct {
	BlockID         string       `json:"block_id"`
	ArtifactID      string       `json:"artifact_id"`
	When            string       `json:"when"`
	Branches        []string     `json:"branches,omitempty"`
	CICheck         string       `json:"ci_check,omitempty"`
	CIRepo          string       `json:"ci_repo,omitempty"`
	Subject         string       `json:"subject,omitempty"`
	Program         string       `json:"program,omitempty"`
	ComparedWith    []CheckBasis `json:"compared_with"`
	ComparedNothing string       `json:"compared_nothing,omitempty"`
	PassStands      PassStands   `json:"pass_stands"`
}

type CheckBasis struct {
	Kind        string `json:"kind"`
	Repo        string `json:"repo,omitempty"`
	Commit      string `json:"commit,omitempty"`
	Branch      string `json:"branch,omitempty"`
	MergeCommit string `json:"merge_commit,omitempty"`
	PullRequest *int   `json:"pull_request,omitempty"`
	Merged      bool   `json:"merged,omitempty"`
}

type PassStands struct {
	Answer   string              `json:"answer"`
	Reason   string              `json:"reason,omitempty"`
	Subjects []PassStandsSubject `json:"subjects,omitempty"`
	Results  []string            `json:"results,omitempty"`
	Commit   string              `json:"commit,omitempty"`
	Deploy   *CheckDeploy        `json:"deploy,omitempty"`
}

type CheckDeploy struct {
	Program    string    `json:"program"`
	Commit     string    `json:"commit"`
	DeployedAt time.Time `json:"deployed_at"`
}

type PassStandsSubject struct {
	Basis   CheckBasis `json:"basis"`
	Answer  string     `json:"answer"`
	Reason  string     `json:"reason,omitempty"`
	Results []string   `json:"results,omitempty"`
}

const (
	PassStandsYes     = "yes"
	PassStandsNo      = "no"
	PassStandsUnknown = "unknown"
)

const (
	PassStandsReasonFail                    = "fail"
	PassStandsReasonNoResult                = "no_result"
	PassStandsReasonPassAndFail             = "pass_and_fail"
	PassStandsReasonNotPlaced               = "not_placed"
	PassStandsReasonSameRecordedTime        = "same_recorded_time"
	PassStandsReasonReadFailed              = "read_failed"
	PassStandsReasonProgramNotNamed         = "program_not_named"
	PassStandsReasonNoDeploy                = "no_deploy"
	PassStandsReasonDeployNotMerged         = "deploy_not_merged"
	PassStandsReasonNoResultFromDeploy      = "no_result_from_deploy"
	PassStandsReasonNoPullRequestOnBranches = "no_pull_request_on_branches"
)

// ReadsAsReadFailed reports whether the daemon reads a check unknown for reason as one unknown for PassStandsReasonReadFailed:
// true for that reason and for every non-empty reason that no PassStandsReason constant names.
func ReadsAsReadFailed(reason string) bool {
	switch reason {
	case "", PassStandsReasonFail, PassStandsReasonNoResult, PassStandsReasonPassAndFail, PassStandsReasonNotPlaced,
		PassStandsReasonProgramNotNamed, PassStandsReasonNoDeploy, PassStandsReasonDeployNotMerged,
		PassStandsReasonNoResultFromDeploy, PassStandsReasonNoPullRequestOnBranches:
		return false
	}
	return true
}

const (
	CheckBasisNamed       = "named"
	CheckBasisPullRequest = "pull_request"
	CheckBasisBranch      = "branch"
)

const (
	CheckBeforeMerge       = "before_merge"
	CheckAfterMerge        = "after_merge"
	CheckDefaultBranch     = "default_branch"
	CheckSubjectCode       = "code"
	CheckSubjectProduction = "production"
	CheckSubjectGraph      = "graph"
)

type Actor struct {
	Kind string
	ID   string
}

func (a Actor) Person() bool { return a.Kind == "user" }

func ByPerson(actor Actor, kind *string) bool {
	return actor.Kind == "user" && actor.ID != "" && (kind == nil || *kind == "person")
}

func ReviewKindNamed(kind *string) string {
	switch {
	case kind == nil:
		return "person"
	case *kind == "":
		return "none"
	}
	return *kind
}

func (a Actor) Name() string {
	if a == (Actor{}) {
		return ""
	}
	return a.Kind + ":" + a.ID
}

var SettlementActor = Actor{Kind: "system", ID: "document-settlement"}

type Approval struct {
	IssueKey       string
	State          string
	LatestVersion  int
	Version        *int
	Reason         *string
	AskID          string
	WaitingOn      string
	At             time.Time
	Seq            int64
	By             Actor
	Primary        bool
	Role           string
	Slug           string
	CurrentSHA256  *string
	DigestOwed     *bool
	Kind           *string
	CarriesVersion *int
	CarryKnown     bool
}

const (
	ArtifactRoleVerification = "verification"
	VerificationSlug         = "verification-md"
)

func DocumentRef(issue string, primary bool, slug string) string {
	if primary {
		return "dispatch://" + issue + "/spec"
	}
	return "dispatch://" + issue + "/artifact/" + slug
}

func (a Approval) ApprovedLatest() int {
	if a.State == "approved" && a.Version != nil && *a.Version == a.LatestVersion {
		return *a.Version
	}
	return 0
}

func (a Approval) Stands() bool {
	if a.DigestOwed != nil {
		return a.State == "approved" && !*a.DigestOwed
	}
	return a.ApprovedLatest() != 0
}

func (a Approval) ByPerson() bool {
	return ByPerson(a.By, a.Kind)
}

func (a Approval) Shows(review Review) bool {
	return a.Version != nil && *a.Version == review.Version && a.State == review.State && a.By == review.Actor &&
		equalPointed(a.Kind, review.Kind) && equalPointed(a.CarriesVersion, review.CarriesVersion) && a.At.Equal(review.At)
}

func equalPointed[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func CarryOpens(approval Approval, reviews []Review, version int) (opens bool, passed []Review) {
	if !personsCarryAbove(approval, version) {
		return false, nil
	}
	origin := *approval.CarriesVersion
	switch {
	case origin == version:
		return true, nil
	case origin > version:
		return false, nil
	}
	after := slices.IndexFunc(reviews, approval.Shows) + 1
	if after == 0 {
		return false, nil
	}
	for _, review := range reviews[after:] {
		if review.State != "approved" {
			continue
		}
		if !review.ByPerson() {
			passed = append(passed, review)
			continue
		}
		if review.Version == version && review.Actor == approval.By {
			return review.CarriesVersion != nil && *review.CarriesVersion == origin, passed
		}
	}
	return false, passed
}

func personsCarryAbove(approval Approval, version int) bool {
	return approval.Stands() && approval.CarriesVersion != nil && approval.ByPerson() && approval.Version != nil && *approval.Version > version
}

func CarryReadsReviews(approval Approval, version int) bool {
	return personsCarryAbove(approval, version) && *approval.CarriesVersion < version
}

func (a Approval) OwesDigest() bool {
	return a.DigestOwed != nil && *a.DigestOwed
}

func (a Approval) DigestFound() string {
	if a.DigestOwed == nil {
		return ""
	}
	found := ":digest-owed:" + strconv.FormatBool(*a.DigestOwed)
	if a.CurrentSHA256 != nil {
		found += ":current:" + *a.CurrentSHA256
	}
	return found
}

func (a Approval) ChangesRequestedLatest() (int, string) {
	if a.State != "changes_requested" || a.Version == nil || *a.Version != a.LatestVersion {
		return 0, ""
	}
	reason := "Dispatch reports changes requested"
	if a.Reason != nil && *a.Reason != "" {
		reason = *a.Reason
	}
	return *a.Version, reason
}

type Ask struct {
	State    string
	ClosedBy Actor
}

type Review struct {
	Version        int
	State          string
	Actor          Actor
	At             time.Time
	Reason         string
	Kind           *string
	CarriesVersion *int
	CarryKnown     bool
}

func (r Review) ByPerson() bool {
	return ByPerson(r.Actor, r.Kind)
}

type Artifact struct {
	ID            string
	Slug          string
	Kind          string
	Primary       bool
	Role          string
	LatestVersion int
}

func (a Artifact) Document() bool { return a.Kind == "doc" }

type DocumentVersion struct {
	ArtifactID string
	IssueKey   string
	Version    int
	Blocks     []DocumentBlock
}

type DocumentBlock struct {
	ID         string
	BlockID    string
	Type       string
	Attributes map[string]string
	Text       string
}

const RequirementBlockType = "requirement"

func RequirementIDs(blocks []DocumentBlock) []string {
	var ids []string
	for _, block := range blocks {
		if block.Type == RequirementBlockType {
			ids = append(ids, block.ID)
		}
	}
	return ids
}

var ErrNoBlocks = errors.New("Dispatch answered the document version without its blocks: it predates the version read with ?blocks=true")

func WithoutBlocks(err error) (string, bool) {
	var refusal *Error
	switch {
	case errors.Is(err, ErrNoBlocks):
		return err.Error(), true
	case errors.As(err, &refusal) && refusal.Status == http.StatusConflict && (refusal.Code == "DOC_SCHEMA" || refusal.Code == "DOC_NEWER_CONTENT"):
		return strconv.Itoa(refusal.Status) + " " + refusal.Error(), true
	}
	return "", false
}

type ArtifactChanges struct {
	ArtifactID   string          `json:"artifact_id"`
	From         int             `json:"from"`
	To           int             `json:"to"`
	DecisionOnly bool            `json:"decision_only"`
	Unchanged    bool            `json:"unchanged"`
	Sections     []SectionChange `json:"sections"`
	Blocks       []BlockChange   `json:"blocks"`
}

type SectionChange struct {
	Heading         string `json:"heading"`
	Occurrence      int    `json:"occurrence"`
	Change          string `json:"change"`
	Place           string `json:"place,omitempty"`
	AfterHeading    string `json:"after_heading,omitempty"`
	AfterOccurrence int    `json:"after_occurrence,omitempty"`
}

const (
	PlaceBeforeFirstSection = "before_first_section"
	PlaceAfterSection       = "after_section"
)

type BlockChange struct {
	ID     string `json:"id"`
	Type   string `json:"type"`
	Change string `json:"change"`
}

const (
	ChangeChanged = "changed"
	ChangeAdded   = "added"
	ChangeRemoved = "removed"
	ChangeMoved   = "moved"
)

type RankOrderClient interface {
	RankOrder(ctx context.Context, project string) (RankOrder, error)
}

type RankOrder struct {
	Project  string   `json:"project"`
	Revision int64    `json:"revision"`
	Keys     []string `json:"keys"`
}

type DeliveryRankAnswer struct {
	Decision *RankDecision
	Unread   *RankUnread
}

type RankDecision struct {
	Project      string       `json:"project"`
	Setting      string       `json:"rank_order"`
	Bands        []RankBand   `json:"bands"`
	First        string       `json:"first"`
	Holders      []RankHolder `json:"holders"`
	ReadSet      RankReadSet  `json:"read_set"`
	Revisions    *RankReadSet `json:"rank_revisions,omitempty"`
	HiddenInputs bool         `json:"hidden_inputs"`
	ReadAt       time.Time    `json:"read_at"`
}

type RankBand struct {
	Band     string   `json:"band"`
	Returned []string `json:"returned"`
	Starting []string `json:"starting"`
}

type RankHolder struct {
	Issue      string `json:"issue"`
	BelowFirst bool   `json:"below_first"`
}

type RankReadSet struct {
	Issues   map[string]int64 `json:"issues"`
	Projects map[string]int64 `json:"projects"`
}

type deliveryRankResponse struct {
	RankDecision
	Unread *RankUnread `json:"unread"`
}

type RankUnread struct {
	Code   string `json:"code"`
	Reason string `json:"reason"`
}

var ErrNoDeliveryRankRoute = errors.New("dispatch has no delivery-rank route")

var ErrEventBeyondHorizon = errors.New("Dispatch's event log answered no event at or above the requested id within its safe horizon")

var ErrNoChangesRoute = errors.New("dispatch has no changes route")

var ErrDocumentNotFound = errors.New("dispatch holds no such document")

type DocumentToken struct {
	Token       string
	Version     int
	DeleteCount *int64
}

type StaleDocument struct {
	Current string
	Err     *Error
}

func (e *StaleDocument) Error() string { return e.Err.Error() }
func (e *StaleDocument) Unwrap() error { return e.Err }

const ArtifactNotFound = "ARTIFACT_NOT_FOUND"

func artifactNotFound(refusal *Error) bool {
	return refusal.Status == http.StatusNotFound && refusal.Code == ArtifactNotFound
}

const DocumentDeletedSinceRead = "DOCUMENT_DELETED_SINCE_READ"

type Handoff struct {
	ID          string
	IssueKey    string
	Phase       string
	Version     int
	Author      HandoffAuthor
	StepSession string
}

type HandoffAuthor struct {
	Kind string
	ID   string
}

type HandoffWrite struct {
	Issue   string
	Phase   string
	Session string
	Body    string
	Key     string
}

type Caller struct {
	Session *string `json:"session"`
	Project *string `json:"project"`
	Owner   *string `json:"owner"`
}

type Error struct {
	Status   int
	Code     string
	Message  string
	Echoed   bool
	Replayed bool
}

func Missing(err error) bool {
	var refusal *Error
	return errors.As(err, &refusal) && refusal.Status == http.StatusNotFound
}

func Claimed(err error) bool {
	var refusal *Error
	return errors.As(err, &refusal) && refusal.Status == http.StatusConflict && refusal.Code == IssueClaimed
}

func Contended(err error) bool {
	var refusal *Error
	return errors.As(err, &refusal) && refusal.Status == http.StatusConflict && refusal.Code == ClaimContended
}

const ParentContended = "PARENT_CONTENDED"

const (
	IssueClaimed   = "ISSUE_CLAIMED"
	ClaimContended = "CLAIM_CONTENDED"
)

type StatusKept struct {
	Asked string
	Issue Issue
}

func (k *StatusKept) Error() string {
	return fmt.Sprintf("Dispatch kept %s %s at sequence %d and wrote no %s", k.Issue.Key, k.Issue.Status, k.Issue.LastSeq, k.Asked)
}

func Kept(err error) bool {
	var kept *StatusKept
	return errors.As(err, &kept)
}

const IssueNotFound = "ISSUE_NOT_FOUND"

const ProjectNotFound = "PROJECT_NOT_FOUND"

func NoRoute(err error) bool {
	var refusal *Error
	return errors.As(err, &refusal) && refusal.Status == http.StatusNotFound &&
		(refusal.Code == noRouteCodeV1 || refusal.Code == noRouteCodeV2) &&
		strings.HasPrefix(refusal.Message, noRouteMessagePrefix)
}

func NoRouteAtV2(err error) bool {
	var refusal *Error
	return errors.As(err, &refusal) && refusal.Status == http.StatusNotFound && refusal.Code == noRouteCodeV2
}

const (
	noRouteCodeV1        = "NOT_FOUND"
	noRouteCodeV2        = "NO_ROUTE"
	noRouteMessagePrefix = "no route for "
)

func PermanentRefusal(err error) (*Error, bool) {
	var refusal *Error
	if !errors.As(err, &refusal) {
		return nil, false
	}
	switch {
	case refusal.Code == "ISSUE_CHANGED",
		refusal.Code == "",
		refusal.Status < 400 || httpoutage.Is(refusal.Status),
		refusal.Status == http.StatusUnauthorized,
		refusal.Status == http.StatusForbidden,
		refusal.Status == http.StatusConflict && refusal.Code == ParentContended,
		refusal.Status == http.StatusConflict && (refusal.Code == IdempotencyKeyInFlight || refusal.Code == IdempotencyKeyCommitted),
		refusal.Status == http.StatusBadRequest && refusal.Code == "INVALID_JSON" && unknownNewerField(refusal.Message):
		return nil, false
	}
	return refusal, true
}

var newerFields = []string{"labels_add", "expected_sequence"}

func unknownNewerField(message string) bool {
	for _, field := range newerFields {
		if strings.Contains(message, `unknown field "`+field+`"`) {
			return true
		}
	}
	return false
}

type TransientError struct{ Err error }

func (e *TransientError) Error() string { return e.Err.Error() }
func (e *TransientError) Unwrap() error { return e.Err }

func Unreachable(err error) bool {
	if TransportRefusal(err) {
		return false
	}
	var transient *TransientError
	if errors.As(err, &transient) {
		return true
	}
	var refusal *Error
	if !errors.As(err, &refusal) {
		return false
	}
	_, permanent := PermanentRefusal(err)
	return !permanent
}

func (e *Error) Error() string {
	if e.Code == "" {
		return e.Message
	}
	return e.Code + ": " + e.Message
}
