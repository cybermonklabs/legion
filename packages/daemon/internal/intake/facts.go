package intake

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type Fact interface{ namedIssue() (string, bool) }

type DispatchIssue struct {
	Key                   string
	CreatedAt             time.Time
	Seq                   int64
	RankRevision          *int64
	Type                  string
	Status                string
	Title                 string
	Parent                string
	Rank                  string
	HandedOver            bool
	Priority              record.Priority
	Resolved              record.Resolved
	ResolvedOnly          bool
	Labels                []string
	ActorSession          string
	DaemonActor           bool
	PersonActor           string
	WriteID               string
	WriteSeq              int64
	Requester             claim.Role
	ResolvedRepo          string
	Blockers              []string
	ResolvedRepoMissing   bool
	RepositoryRefusal     string
	RepositoryRefusalKind RepositoryRefusalKind
	RepositoryRead        *ghbranch.Repository
	PreparedAgainst       string
	Ancestry              []string
	Reread                map[string][]string
	ClaimedBy             string
	ClaimKnown            bool
	Links                 []PullRequestLink
	LinksKnown            bool
	Observed              bool
	Delivered             *DispatchIssue
	StatusMoveSeq         int64
	StatusChanged         bool
	LabelSetter           string
	OutdatedBy            int64
	Authority             *record.EngineIssue
}

type PullRequestLink struct {
	Repo   string
	Number int
}

type RepositoryRefusalKind uint8

const (
	RefusedNothing RepositoryRefusalKind = iota
	RefusedByGitHub
	RefusedName
)

func (i DispatchIssue) LabelledTriageRoot() bool {
	return i.Status == "triage" && topOfATree(i.Key, i.Parent) && i.HandedOver
}

func topOfATree(key, parent string) bool {
	return parent == "" || !claim.KeyOfProject(claim.ProjectOfKey(key), parent)
}

func (i DispatchIssue) UnderParentOfItsProject() bool {
	return !topOfATree(i.Key, i.Parent)
}

func (i DispatchIssue) AdmissionBound() bool {
	return i.Status == "todo" && (i.HandedOver || i.UnderParentOfItsProject())
}

func (i DispatchIssue) QueuesUnderParent(recorded *record.Issue) bool {
	return i.Status == "todo" && i.HandedOver && i.Parent != "" &&
		(recorded == nil || claim.IsTreeRoot(recorded.Key, recorded.Tree))
}

func ParentKey(parent *string) string { return deref(parent) }

func (i DispatchIssue) LabelSetByPerson() bool {
	return dispatch.Actor{Kind: i.LabelSetter}.Person()
}

func (i DispatchIssue) DispatchUser() string {
	if i.DaemonActor {
		return ""
	}
	return i.PersonActor
}

func IssueAuthority(issue dispatch.Issue) *record.EngineIssue {
	if (issue.Mode != "a1" && issue.Mode != "a2") || issue.Project == "" || !claim.KeyOfProject(issue.Project, issue.Key) ||
		issue.LastSeq <= 0 || issue.ModeEpoch <= 0 || issue.RunEpoch <= 0 || issue.Status == "" || issue.Labels == nil {
		return nil
	}
	return &record.EngineIssue{IssueKey: issue.Key, Project: issue.Project, Revision: issue.LastSeq, Mode: issue.Mode,
		ModeEpoch: issue.ModeEpoch, RunEpoch: issue.RunEpoch, Status: issue.Status, Legion: dispatch.CarriesLegionLabel(issue.Labels)}
}

func ObservedIssue(issue dispatch.Issue) DispatchIssue {
	parent := ""
	if issue.Parent != nil {
		parent = *issue.Parent
	}
	links, linksKnown := DetailLinks(issue)
	return DispatchIssue{Key: issue.Key, CreatedAt: issue.CreatedAt, Seq: issue.LastSeq, RankRevision: issue.RankRevision, Status: issue.Status, Title: issue.Title, Parent: parent,
		Rank: issue.Rank, Priority: dispatchPriority(issue.Priority), Resolved: dispatchResolved(issue.Resolved), HandedOver: issue.HandedOver,
		Labels: issue.Labels, ResolvedRepo: issue.ResolvedRepo, Blockers: issue.BlockedBy, ClaimedBy: issue.Claim.Holder(),
		ClaimKnown: !issue.ClaimUnread, Links: links, LinksKnown: linksKnown, Observed: true, Authority: IssueAuthority(issue)}
}

func DetailLinks(issue dispatch.Issue) ([]PullRequestLink, bool) {
	if !issue.LinksKnown {
		return nil, false
	}
	var links []PullRequestLink
	for _, link := range issue.Links {
		links = appendPullRequestLink(links, link.URL)
	}
	return links, true
}

func OwnStatusWrite(written dispatch.Issue, requester claim.Role, personActor string) DispatchIssue {
	event := ObservedIssue(written)
	event.Observed, event.DaemonActor, event.StatusMoveSeq, event.Type = false, true, event.Seq, "issue.updated"
	event.Requester, event.PersonActor = requester, personActor
	if written.Status == "done" {
		event.Type = "issue.closed"
	}
	return event
}

func ListedIssue(issue dispatch.IssueSummary) DispatchIssue {
	parent := ""
	if issue.Parent != nil {
		parent = *issue.Parent
	}
	return DispatchIssue{Key: issue.Key, CreatedAt: issue.CreatedAt, Seq: issue.LastSeq, RankRevision: issue.RankRevision, Status: issue.Status, Title: issue.Title, Parent: parent,
		Rank: issue.Rank, Priority: dispatchPriority(issue.Priority), Resolved: dispatchResolved(issue.Resolved), HandedOver: issue.HandedOver,
		ResolvedRepo: issue.ResolvedRepo, Blockers: issue.BlockedBy, ClaimedBy: issue.ClaimedBy, ClaimKnown: !issue.ClaimUnread}
}

func dispatchPriority(level *int) record.Priority {
	priority, _ := record.DispatchPriority(level)
	return priority
}

func dispatchResolved(resolved *dispatch.ResolvedPriority) record.Resolved {
	if resolved == nil {
		return record.Resolved{}
	}
	return record.Resolved{Priority: dispatchPriority(resolved.Priority), From: resolved.From, Known: true}
}

type Handover struct {
	Issue                 string
	Tree                  string
	Generation            uint64
	ResolvedRepo          string
	Seq                   int64
	RepositoryRead        *ghbranch.Repository
	RepositoryRefusal     string
	RepositoryRefusalKind RepositoryRefusalKind
	PreparedAgainst       string
}

func (f Handover) namedIssue() (string, bool) { return f.Issue, true }

type ChildAdoption struct {
	Tree     string
	Children []AdoptedChild
}

type AdoptedChild struct {
	Issue     string
	Parent    string
	Status    string
	BlockedBy []string
	Seq       int64
}

func (ChildAdoption) namedIssue() (string, bool) { return "", false }

func (f DispatchIssue) namedIssue() (string, bool) { return f.Key, true }

type DispatchArtifactKind string

const (
	DispatchArtifactApproved         DispatchArtifactKind = "approved"
	DispatchArtifactChangesRequested DispatchArtifactKind = "changes_requested"
	DispatchArtifactVersion          DispatchArtifactKind = "version"
	DispatchArtifactDigest           DispatchArtifactKind = "digest"
)

type DispatchArtifact struct {
	Key                 string
	ArtifactID          string
	Kind                DispatchArtifactKind
	Version             int
	Reason              string
	Mark                record.EventMark
	RequestWaitsOnAgent bool
	Actor               dispatch.Actor
	ReviewKind          *string
	CarriesVersion      *int
	CarryKnown          bool
	Issue               *dispatch.Issue
	StatusChangedSeq    int64
	DigestOwed          *bool
	Verdict             *bool
	VerdictMark         record.EventMark
	Latest              int
	ContentSHA256       string
	CurrentSHA256       string
	ApprovedSHA256      string
}

func (f DispatchArtifact) namedIssue() (string, bool) { return f.Key, true }

func (f DispatchArtifact) IsRead() bool { return f.Latest > 0 }

type ApprovalRead struct {
	Kind           DispatchArtifactKind
	Version        int
	Mark           record.EventMark
	Actor          dispatch.Actor
	Reason         string
	DigestOwed     *bool
	CurrentSHA256  string
	Verdict        *bool
	VerdictMark    record.EventMark
	ReviewKind     *string
	CarriesVersion *int
	CarryKnown     bool
	Refused        bool
}

func ReadApproval(approval dispatch.Approval, since int64, readAt time.Time, carried bool) ApprovalRead {
	read := ApprovalRead{Kind: DispatchArtifactVersion, Version: approval.LatestVersion, ReviewKind: approval.Kind,
		CarriesVersion: approval.CarriesVersion, CarryKnown: approval.CarryKnown, Refused: RefusedApproval(approval)}
	review := record.EventMark{Seq: approval.Seq, At: approval.At}
	changes, reason := approval.ChangesRequestedLatest()
	hash := approval.DigestOwed != nil
	person := approval.ByPerson()
	switch {
	case person && approval.State == "approved" && approval.Version != nil && (hash || approval.Stands()):
		read.Kind, read.Version, read.Mark, read.Actor = DispatchArtifactApproved, *approval.Version, review, approval.By
	case changes != 0:
		read.Kind, read.Version, read.Mark, read.Actor, read.Reason = DispatchArtifactChangesRequested, changes, review, approval.By, reason
	}
	if !hash {
		return read
	}
	read.DigestOwed = approval.DigestOwed
	if approval.CurrentSHA256 != nil {
		read.CurrentSHA256 = *approval.CurrentSHA256
	}
	if *approval.DigestOwed {
		return read
	}
	floor := max(since, approval.Seq)
	if carried {
		floor = approval.Seq
	}
	stands := person && approval.Stands()
	read.Verdict, read.VerdictMark = &stands, record.EventMark{Seq: floor, At: readAt}
	if approval.At.After(readAt) {
		read.VerdictMark.At = approval.At
	}
	return read
}

const NotAPersonsApprovalLine = "intake: an approval Dispatch does not record as a person's opens nothing"

func RefusedApproval(approval dispatch.Approval) bool {
	return (approval.State == "approved" || approval.State == "stale") && !approval.ByPerson()
}

func LogRefusedApproval(log *slog.Logger, artifact string, approval dispatch.Approval, attributes ...any) bool {
	if !RefusedApproval(approval) {
		return false
	}
	log.Info(NotAPersonsApprovalLine, append(ApprovalAttrs(artifact, approval), attributes...)...)
	return true
}

func LogRefusedReview(log *slog.Logger, issue, artifact string, review dispatch.Review, attributes ...any) {
	if review.State == "approved" && !review.ByPerson() {
		log.Info(NotAPersonsApprovalLine, append(reviewOnAttrs(issue, artifact, review), attributes...)...)
	}
}

func ReviewAttrs(review dispatch.Review) []any {
	return []any{"version", review.Version, "actor", review.Actor.Name(), "review_kind", pointedValue(review.Kind),
		"carries_version", pointedValue(review.CarriesVersion), "carry_known", review.CarryKnown}
}

func reviewOnAttrs(issue, artifact string, review dispatch.Review) []any {
	return append([]any{"issue", issue, "artifact", artifact}, ReviewAttrs(review)...)
}

func ApprovalAttrs(artifact string, approval dispatch.Approval) []any {
	version := 0
	if approval.Version != nil {
		version = *approval.Version
	}
	shown := dispatch.Review{Version: version, Actor: approval.By, Kind: approval.Kind, CarriesVersion: approval.CarriesVersion, CarryKnown: approval.CarryKnown}
	return append(reviewOnAttrs(approval.IssueKey, artifact, shown), "seq", approval.Seq)
}

func (a DispatchArtifact) NotAPersonsAttrs() []any {
	shown := dispatch.Review{Version: a.Version, Actor: a.Actor, Kind: a.ReviewKind, CarriesVersion: a.CarriesVersion, CarryKnown: a.CarryKnown}
	return append(reviewOnAttrs(a.Key, a.ArtifactID, shown), "seq", a.Mark.Seq)
}

func pointedValue[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

func (a DispatchArtifact) PersonApproval() bool {
	return a.OpensGate() && !a.Carry()
}

func (a DispatchArtifact) OpensGate() bool {
	return a.Kind == DispatchArtifactApproved && dispatch.ByPerson(a.Actor, a.ReviewKind)
}

func (a DispatchArtifact) Carry() bool {
	return a.CarriesVersion != nil
}

func (a DispatchArtifact) MayQueueHandover() bool {
	if a.Issue == nil || !a.PersonApproval() {
		return false
	}
	view := a.Issue
	parent := ""
	if view.Parent != nil {
		parent = *view.Parent
	}
	return topOfATree(a.Key, parent) && view.HandedOver && dispatch.Parked(view.Status) && view.PrimaryArtifactID == a.ArtifactID
}

type GateAboveDispatch struct {
	Generation uint64
	Above      int
	Read       DispatchArtifact
}

func (f GateAboveDispatch) namedIssue() (string, bool) { return f.Read.Key, true }

type BasisReview struct {
	Mark   record.EventMark
	Actor  dispatch.Actor
	Reason string
}

type AncestorRead struct {
	Status     string
	HandedOver bool
}

type BasisRead struct {
	Approval dispatch.Approval
	Ancestor AncestorRead
	Closed   *BasisClose
	Reviews  []dispatch.Review
}

type BasisClose struct {
	Actor dispatch.Actor
	State string
}

type PendingBasisRead struct {
	Issue           string
	Step            record.DesignStep
	Generation      uint64
	RegisteredAt    time.Time
	ArtifactID      string
	BasisArtifactID string
	BasisVersion    int
	Ask             string
	Read            BasisRead
}

func (f PendingBasisRead) namedIssue() (string, bool) { return f.Issue, true }

type BasisChangesRead struct {
	Issue           string
	Step            record.DesignStep
	Generation      uint64
	BasisArtifactID string
	BasisVersion    int
	Changes         BasisReview
}

func (f BasisChangesRead) namedIssue() (string, bool) { return f.Issue, true }

type ReparentRead struct {
	Issue        string
	Parent       string
	Tree         string
	Ran          string
	BasisVersion int
}

func (f ReparentRead) namedIssue() (string, bool) { return f.Issue, true }

type DispatchAskOpened struct {
	Key           string
	Ask           string
	Kind          string
	Artifact      string
	AuthorSession string
	Mark          record.EventMark
}

func (f DispatchAskOpened) namedIssue() (string, bool) { return f.Key, true }

type DispatchAskRestored struct {
	Key      string
	Ask      string
	Kind     string
	Artifact string
	Open     bool
	Mark     record.EventMark
}

func (f DispatchAskRestored) namedIssue() (string, bool) { return f.Key, true }

type DispatchAskClosed struct {
	Key      string
	Ask      string
	Kind     string
	Artifact string
	State    string
	Decline  *record.AskDecline
	Actor    dispatch.Actor
	Mark     record.EventMark
}

const ResolutionDeclined = "declined"

func (f DispatchAskClosed) namedIssue() (string, bool) { return f.Key, true }

type DispatchAskReply struct {
	Key       string
	Ask       string
	Kind      string
	Artifact  string
	WaitingOn string
	Actor     dispatch.Actor
	Mark      record.EventMark
	Comment   string
}

func (f DispatchAskReply) namedIssue() (string, bool) { return f.Key, true }

type DispatchApprovalMoved struct {
	Key      string
	Ask      string
	Artifact string
	Mark     record.EventMark
}

func (f DispatchApprovalMoved) namedIssue() (string, bool) { return f.Key, true }

type DispatchClaim struct {
	Key       string
	Seq       int64
	ClaimedBy string
}

func (f DispatchClaim) namedIssue() (string, bool) { return f.Key, true }

type DispatchCheckState struct {
	Key             string
	Mark            record.EventMark
	CheckArtifactID string
	Repo, Head      string
	PullRequests    []int
	Checks          []string
	Check           string
	CheckVersion    int
	State           string
	Reason          string
	Roles           []string
	Results         []string
	CICase          string
	Serial          int64
}

func (f DispatchCheckState) namedIssue() (string, bool) { return f.Key, true }

type DispatchResultChanged struct {
	Key      string
	Seq      int64
	ResultID string
	Check    string
	Verdict  string
	Commit   string `json:",omitempty"`
}

func (f DispatchResultChanged) namedIssue() (string, bool) { return f.Key, true }

type DispatchConsumerPosition struct {
	AckFloorStream int64
	Idle           bool
}

func (DispatchConsumerPosition) namedIssue() (string, bool) { return "", false }

func (p DispatchConsumerPosition) Reached(target int64) bool {
	return p.AckFloorStream >= target || p.Idle
}

type IssueStatus struct {
	Key          string
	Project      string
	Status       string
	Blockers     []string
	Seq          int64
	RankRevision *int64
	ClaimedBy    string
	ClaimKnown   bool
	Parent       string
	Labels       []string
	Rank         string
	Source       *TodoSource
}

type TodoSource struct {
	Reading    DispatchIssue
	LinksAfter int64
	Change     *StatusChange
}

type ControllerTick struct {
	Observed      []IssueStatus
	BlockerMerges []record.BlockerMerge
}

func (ControllerTick) namedIssue() (string, bool) { return "", false }

type EntrySweep struct{}

func (EntrySweep) namedIssue() (string, bool) { return "", false }

type LingerDeadline struct{}

func (LingerDeadline) namedIssue() (string, bool) { return "", false }

type OwedPass struct {
	Since time.Time
}

func (OwedPass) namedIssue() (string, bool) { return "", false }

type ProjectResumed struct{}

func (ProjectResumed) namedIssue() (string, bool) { return "", false }

type SignalDeadline struct {
	At time.Time
}

func (SignalDeadline) namedIssue() (string, bool) { return "", false }

type P0BoundChanged struct {
	Change store.P0BoundChange
}

func (P0BoundChanged) namedIssue() (string, bool) { return "", false }

type PullRequestOpened struct {
	Repo          string
	Number        int
	Branch        string
	HeadSHA       string
	Base          string
	Body          string
	URL           string
	UpdatedAt     time.Time
	Reopened      bool
	ForCompletion bool
	Draft         *bool
	StreamAt      StreamPoint
}

func (PullRequestOpened) namedIssue() (string, bool) { return "", false }

func OpenedOn(repo, branch string, pull githubrest.PullRequest) PullRequestOpened {
	return PullRequestOpened{Repo: repo, Number: pull.Number, Branch: branch, Base: pull.Base.Ref, HeadSHA: pull.Head.SHA, Body: pull.Body,
		URL: pull.HTMLURL, UpdatedAt: pull.UpdatedAt, Draft: &pull.Draft}
}

func OpenedRead(project, repo, branch string, pull githubrest.PullRequest, generation uint64, recorded *record.PullRequest) (PullRequestOpened, string) {
	fact := OpenedOn(repo, branch, pull)
	fact.Reopened, fact.ForCompletion = recorded != nil && recorded.Number == pull.Number, true
	against := "none"
	if recorded != nil {
		against = fmt.Sprintf("%d/%s/%s", recorded.Number, recorded.State, recorded.HeadUpdatedAt.UTC().Format(time.RFC3339Nano))
	}
	return fact, fmt.Sprintf("opened-read:%s:%s#%d:%s:%s:%d:%s", project, repo, pull.Number, pull.Head.SHA, pull.UpdatedAt.UTC().Format(time.RFC3339Nano), generation, against)
}

type PullRequestSynchronized struct {
	Repo              string
	Number            int
	Branch            string
	Before            string
	Sender            string
	HeadSHA           string
	Base              string
	Body              string
	UpdatedAt         time.Time
	ReadHeadSHA       string
	ReadHeadUpdatedAt time.Time
	Draft             *bool
}

func (PullRequestSynchronized) namedIssue() (string, bool) { return "", false }

type PullRequestReview struct {
	Repo           string
	Number         int
	ID             int64
	SubmittedAt    time.Time
	State          string
	CommitID       string
	HeadSHA        string
	Author         string
	AuthorCanWrite bool
	BodyTruncated  bool
	Body           string
	Submitted      *record.SubmittedReview
}

func (PullRequestReview) namedIssue() (string, bool) { return "", false }

func (r PullRequestReview) Decides() bool {
	state := strings.ToLower(r.State)
	return state == "approved" || state == "changes_requested"
}

func (r PullRequestReview) Order() record.ReviewOrder {
	return record.ReviewOrder{SubmittedAt: r.SubmittedAt, ID: r.ID}
}

type CheckRun = record.AttemptRun

type PullRequestChecks struct {
	Repo           string
	Number         int
	HeadSHA        string
	CheckRuns      []record.AttemptRun
	Generation     int64
	Snapshot       string
	Failing        []string
	Cancelled      []string
	Concluded      []record.AttemptRun
	Statuses       []record.CommitStatus
	StatusesUnread bool
}

func (PullRequestChecks) namedIssue() (string, bool) { return "", false }

type PullRequestMergeability struct {
	Repo             string
	Number           int
	Base             string
	BaseSHA          string
	HeadSHA          string
	Mergeable        record.Mergeability
	MergeState       record.MergeState
	ReviewsRequested *int
	HeadChecks       record.HeadChecks
	ReadAt           time.Time
	Rules            *record.BaseRules
}

func (PullRequestMergeability) namedIssue() (string, bool) { return "", false }

type PullRequestMergeStateUnread struct {
	Repo    string
	Number  int
	HeadSHA string
}

func (PullRequestMergeStateUnread) namedIssue() (string, bool) { return "", false }

type PullRequestReviewRequests struct {
	Repo    string
	Number  int
	HeadSHA string
}

func (PullRequestReviewRequests) namedIssue() (string, bool) { return "", false }

type PullRequestDraft struct {
	Repo      string
	Number    int
	HeadSHA   string
	Draft     bool
	UpdatedAt time.Time
}

func (PullRequestDraft) namedIssue() (string, bool) { return "", false }

type PullRequestMerged struct {
	Repo     string
	Number   int
	MergeSHA string
	HeadSHA  string
	Base     string
	MergedAt time.Time
}

func (PullRequestMerged) namedIssue() (string, bool) { return "", false }

type PullRequestClosed struct {
	Repo      string
	Number    int
	HeadSHA   string
	UpdatedAt time.Time
	ClosedAt  time.Time
}

func (PullRequestClosed) namedIssue() (string, bool) { return "", false }

type PullRequestDequeued struct {
	Repo    string
	Number  int
	HeadSHA string
	Reason  string
	Merge   *PullRequestMerged
}

func (PullRequestDequeued) namedIssue() (string, bool) { return "", false }

const DequeuedByMerge = "MERGE"

type PullRequestConflictSeen struct {
	Repo    string
	Number  int
	EventID string
	At      time.Time
}

func (PullRequestConflictSeen) namedIssue() (string, bool) { return "", false }

type PullRequestUnwatched struct {
	Repo   string
	Number int
	Reason string
	At     time.Time
}

func (PullRequestUnwatched) namedIssue() (string, bool) { return "", false }

type PullRequestStreamRead struct {
	Repo                             string
	Number                           int
	Why                              string
	ReadAt                           time.Time
	HeadSHA, BaseRef, BaseSHA, State string
	Merged, Draft                    bool
	Mergeable                        *bool
	MergeableState                   string
	ReviewsRequested                 *int
}

func (PullRequestStreamRead) namedIssue() (string, bool) { return "", false }

type MergeQueueReadDone struct {
	Issue  string
	Repo   string
	Number int
	Head   string
	Unread bool
}

func (f MergeQueueReadDone) namedIssue() (string, bool) { return f.Issue, true }

type CloseChecksRead struct {
	Issue                  string
	Generation             uint64
	ReadAt                 time.Time
	Failure                string
	Answer                 *record.CheckReadAnswer
	VerificationArtifactID string
}

func (f CloseChecksRead) namedIssue() (string, bool) { return f.Issue, true }

type MergeSnapshotRead struct {
	Issue      string
	Generation uint64
	Merged     bool
	Branch     string
	Merge      record.Merge
}

func (f MergeSnapshotRead) namedIssue() (string, bool) { return f.Issue, true }

type ForwardMergeComputed struct {
	Issue  string
	Read   record.ForwardMergeRead
	Answer dispatch.ForwardMergeAnswer
}

func (f ForwardMergeComputed) namedIssue() (string, bool) { return f.Issue, true }

type MergeRead struct {
	Issue      string
	Generation uint64
	Merge      record.Merge
}

func (f MergeRead) namedIssue() (string, bool) { return f.Issue, true }

type MergeUnread struct {
	Issue      string
	Generation uint64
	Cause      string
}

func (f MergeUnread) namedIssue() (string, bool) { return f.Issue, true }

type ConflictConfirmDone struct {
	Issue       string
	Repo        string
	Number      int
	Head        string
	FirstReadAt time.Time
	Unread      bool
}

func (f ConflictConfirmDone) namedIssue() (string, bool) { return f.Issue, true }

type PullRequestLinkReadDone struct {
	Issue     string
	Repo      string
	Number    int
	State     record.PullRequestState
	HeadSHA   string
	HeadRepo  string
	BaseRepo  string
	Branch    string
	Base      string
	MergeSHA  string
	MergedAt  time.Time
	ClosedAt  time.Time
	URL       string
	UpdatedAt time.Time
	Draft     bool
	NotFound  bool
	Unserved  string
	Cleared   bool
	StreamAt  StreamPoint
}

func (f PullRequestLinkReadDone) namedIssue() (string, bool) { return f.Issue, true }

func LinkRead(project, issue, repo string, pull githubrest.PullRequest) (PullRequestLinkReadDone, string) {
	state := record.PullRequestClosed
	switch {
	case pull.IsMerged():
		state = record.PullRequestMerged
	case pull.State == "open":
		state = record.PullRequestOpen
	}
	fact := PullRequestLinkReadDone{Issue: issue, Repo: repo, Number: pull.Number, State: state, HeadSHA: pull.Head.SHA, HeadRepo: pull.HeadRepository(),
		BaseRepo: pull.BaseRepository(), Branch: pull.Head.Ref, Base: pull.Base.Ref, URL: pull.HTMLURL, UpdatedAt: pull.UpdatedAt, Draft: pull.Draft}
	switch {
	case state == record.PullRequestMerged:
		fact.MergeSHA = pull.MergeCommitSHA
		if pull.MergedAt != nil {
			fact.MergedAt = pull.MergedAt.UTC()
		}
	case state == record.PullRequestClosed && pull.ClosedAt != nil:
		fact.ClosedAt = pull.ClosedAt.UTC()
	}
	id := fmt.Sprintf("link-read:%s:%s:%s#%d:%s:%s:%s", project, issue, repo, pull.Number, state, pull.Head.SHA, pull.UpdatedAt.UTC().Format(time.RFC3339Nano))
	if pull.Draft {
		id += ":draft"
	}
	return fact, id
}

func LinkUnserved(project, issue, repo string, number int, detail string) (PullRequestLinkReadDone, string) {
	return PullRequestLinkReadDone{Issue: issue, Repo: repo, Number: number, Unserved: detail},
		fmt.Sprintf("link-read:%s:%s:%s#%d:unserved", project, issue, repo, number)
}

func LinkNotFound(project, issue, repo string, number int) (PullRequestLinkReadDone, string) {
	return PullRequestLinkReadDone{Issue: issue, Repo: repo, Number: number, NotFound: true},
		fmt.Sprintf("link-read:%s:%s:%s#%d:not-found", project, issue, repo, number)
}

type PullRequestBranchReadDone struct {
	Issue      string
	Generation uint64
	Repo       string
	Number     int
	Open       []PullRequestOpened
	Unread     string
	StreamAt   StreamPoint
}

func (f PullRequestBranchReadDone) namedIssue() (string, bool) { return f.Issue, true }

type StackedCarryReadDone struct {
	Issue  string
	Repo   string
	Branch string
	Base   string
	After  time.Time
	Commit string
	Number int
	Head   string
	Status string
	Unread string
}

func (f StackedCarryReadDone) namedIssue() (string, bool) { return f.Issue, true }

type PullRequestMissing struct {
	Issue         string
	Repo          string
	Branch        string
	HandoffCommit string
}

func (f PullRequestMissing) namedIssue() (string, bool) { return f.Issue, true }

type Push struct {
	Repo     string
	Branch   string
	BaseRepo string
	Before   string
	After    string
	Pusher   string
	Sender   string
}

func (Push) namedIssue() (string, bool) { return "", false }

func (f Push) BaseRepository() string {
	if f.BaseRepo != "" {
		return f.BaseRepo
	}
	return f.Repo
}

type BasePush struct {
	Repo   string
	Branch string
	Before string
	After  string
}

func (BasePush) namedIssue() (string, bool) { return "", false }

type HandoffComplete struct {
	Issue           string
	Role            claim.Role
	Claim           claim.Token
	Task            string
	Place           int
	Generation      uint64
	Summary         string
	Verdict         string
	Commit          string
	GitHubUnread    bool
	HandoffRecord   string
	HandoffVersion  int
	Report          string
	Session         string
	PlanRating      *record.PlanRating
	ReturnTo        int
	Entry           int64
	FailedTasks     []string
	AttestationRead *AttestationRead
	Serving         uint64
	ClaimHolds      string
	OwnClaim        bool
	Received        time.Time
}

func (f HandoffComplete) namedIssue() (string, bool) { return f.Issue, true }

type BackwardMove struct {
	Issue      string
	Requester  claim.Role
	To         phase.Phase
	Reason     string
	By         claim.Token
	Generation uint64
	Entry      record.StepEntry
	ReturnTo   int
	Task       string
	PhaseEntry int64
}

func (f BackwardMove) namedIssue() (string, bool) { return f.Issue, true }

type RetryOrEscalateDecision string

const (
	RetryDecision    RetryOrEscalateDecision = "retry"
	EscalateDecision RetryOrEscalateDecision = "escalate"
)

type RetryOrEscalate struct {
	Issue      string
	Decision   RetryOrEscalateDecision
	Reason     string
	By         claim.Token
	Generation uint64
	Claim      claim.Token
	Task       string
}

func (f RetryOrEscalate) namedIssue() (string, bool) { return f.Issue, true }

type RestartPhase struct {
	Issue        string
	Role         claim.Role
	FreshSession bool
	Claim        claim.Token
}

func (f RestartPhase) namedIssue() (string, bool) { return f.Issue, true }

type SignOff struct {
	Issue      string
	By         claim.Token
	Generation uint64
	Entry      record.StepEntry
	Task       string
}

func (f SignOff) namedIssue() (string, bool) { return f.Issue, true }

type GateRegistered struct {
	Issue                   string
	Step                    record.DesignStep
	ArtifactID              string
	Version                 int
	ApprovedVersion         int
	ApprovedMark            record.EventMark
	ChangesRequestedVersion int
	ChangesReason           string
	ChangesRequestedMark    record.EventMark
	DispatchVersion         int
	Since                   record.EventMark
	RequestAsk              string
	RequestWaitsOnAgent     bool
	ReviewedBy              dispatch.Actor
	OlderApproval           *record.PersonApproval
	OlderChanges            *record.EventMark
	Basis                   *record.GateBasis
	ViewOf                  string
	DigestOwed              *bool
	Verdict                 *bool
	VerdictMark             record.EventMark
	CurrentSHA256           string
	By                      claim.Token
	Generation              uint64
}

func (f GateRegistered) namedIssue() (string, bool) { return f.Issue, true }

type PlanGiven struct {
	Issue      string
	Generation uint64
	Plan       plan.Plan
	GivenBy    claim.Token
	Held       HeldPlan
	Adopting   string
}

func (f PlanGiven) namedIssue() (string, bool) { return f.Issue, true }

type HeldPlan struct {
	ArtifactID string
	Version    int
	Tasks      []HeldBlock
}

type HeldBlock struct {
	ID, BlockID, PartOf, ParentRef, Owner string
}

func HeldPlanOf(read plan.Plan) HeldPlan {
	held := HeldPlan{ArtifactID: read.ArtifactID, Version: read.Version, Tasks: make([]HeldBlock, len(read.Tasks))}
	for i, task := range read.Tasks {
		held.Tasks[i] = HeldBlock{ID: task.ID, BlockID: task.BlockID, PartOf: task.PartOf, ParentRef: task.ParentRef, Owner: task.Owner}
	}
	return held
}

func (h HeldPlan) Reads(version record.PlanVersion) bool {
	return version.ArtifactID == "" || h.ArtifactID == version.ArtifactID && h.Version == version.Version
}

func (h HeldPlan) TaskOf(id string) (HeldBlock, bool) {
	at := slices.IndexFunc(h.Tasks, func(task HeldBlock) bool { return task.ID == id })
	if at < 0 {
		return HeldBlock{}, false
	}
	return h.Tasks[at], true
}

type TaskStopped struct {
	Issue, Task string
	By          claim.Token
	Generation  uint64
}

func (f TaskStopped) namedIssue() (string, bool) { return f.Issue, true }

type TaskJoined struct {
	Issue               string
	Generation          uint64
	Task                string
	Branch              string
	Needs               []string
	Conflicts           []string
	Unmerged            bool
	Attempt             int
	Head                string
	Inputs              map[string]string
	SourceHeads         map[string]string
	ReadAttestations    bool
	AttestationPosition int
	AttestationEntry    int64
}

func (f TaskJoined) namedIssue() (string, bool) { return f.Issue, true }

type AttestationRead struct {
	Task     string
	Position int
	Entry    int64
	Attempt  int
	Head     string
	Inputs   map[string]string
}

type ArchitectRequest interface {
	Fact
	Request() (request Request, ok bool)
	StaleGeneration(now uint64) *Refusal
}

type EnteredRequest interface {
	ArchitectRequest
	ReadEntry() record.StepEntry
	StaleEntry(now record.StepEntry) *Refusal
}

type Request struct {
	Issue      string
	By         claim.Token
	Generation uint64
	Owners     record.OwnerRule
	Operation  string
	Adopting   string
}

func (f PlanGiven) Request() (Request, bool) {
	return Request{Issue: f.Issue, By: f.GivenBy, Generation: f.Generation, Owners: record.OwnerOfTree, Operation: "register_plan",
		Adopting: f.Adopting}, true
}

func (f PlanGiven) StaleGeneration(now uint64) *Refusal {
	return PlanStaleGeneration(f.Issue, f.Generation, now)
}

func (f TaskStopped) Request() (Request, bool) {
	return Request{Issue: f.Issue, By: f.By, Generation: f.Generation, Owners: record.OwnerOfTree, Operation: "stop_task"}, true
}

func (f TaskStopped) StaleGeneration(now uint64) *Refusal {
	return TaskStaleGeneration(f.Issue, f.Generation, now)
}

func (f SignOff) Request() (Request, bool) {
	return Request{Issue: f.Issue, By: f.By, Generation: f.Generation, Owners: record.OwnerAbove, Operation: "sign_off"}, true
}

func (f SignOff) StaleGeneration(now uint64) *Refusal {
	return staleGeneration("SIGNOFF_STALE_GENERATION", "the sign-off", f.Issue, f.Generation, now, "Read the issue again before you sign it off. This sign-off changed nothing.")
}

func (f SignOff) ReadEntry() record.StepEntry { return f.Entry }

func (f SignOff) StaleEntry(now record.StepEntry) *Refusal {
	return staleEntry("SIGNOFF_STALE_ENTRY", "the sign-off", f.Issue, f.Entry, now, "Read the evidence of the run that stands before you sign it off. This sign-off changed nothing.")
}

func (f BackwardMove) Request() (Request, bool) {
	return Request{Issue: f.Issue, By: f.By, Owners: record.OwnerAbove, Operation: "request_backward_move"},
		f.Requester == claim.RoleArchitect
}

func (f BackwardMove) StaleGeneration(uint64) *Refusal { return nil }

func (f RetryOrEscalate) Request() (Request, bool) {
	return Request{Issue: f.Issue, By: f.By, Generation: f.Generation, Owners: record.OwnerAbove, Operation: "retry_or_escalate"}, f.By != ""
}

func (f RetryOrEscalate) StaleGeneration(now uint64) *Refusal {
	return staleGeneration("RETRY_STALE_GENERATION", "the retry_or_escalate", f.Issue, f.Generation, now, "Read the issue again before you decide its hold. This decision changed nothing.")
}

func (f CloseRoot) Request() (Request, bool) {
	return Request{Issue: f.Issue, By: f.By, Generation: f.Generation, Owners: record.OwnerAbove, Operation: "close_root"}, f.By != ""
}

func (f GateRegistered) Request() (Request, bool) {
	return Request{Issue: f.Issue, By: f.By, Generation: f.Generation, Owners: record.OwnerAbove, Operation: "register_gate"}, f.By != ""
}

func (f CloseRoot) StaleGeneration(now uint64) *Refusal {
	return staleGeneration("CLOSE_STALE_GENERATION", "the close", f.Issue, f.Generation, now, "Read the root again before you close it. This close changed nothing.")
}

func (f GateRegistered) StaleGeneration(now uint64) *Refusal {
	return staleGeneration("GATE_STALE_GENERATION", "the registration", f.Issue, f.Generation, now, "Register the document again for the run that stands. This registration changed nothing.")
}

type CloseRoot struct {
	Issue      string
	Reason     string
	By         claim.Token
	Generation uint64
	Held       *HeldRead
}

type HeldRead struct {
	Branches []BranchRead
}

type BranchRead struct {
	Branch           string
	Ahead            int
	OpenPullRequests []int
}

const CloseBranchesUnread = "CLOSE_BRANCHES_UNREAD"

func (f CloseRoot) namedIssue() (string, bool) { return f.Issue, true }

func (f CloseRoot) Message() string {
	if f.Held != nil {
		return "Closed by its architect before its work ran: " + f.Reason
	}
	return "Closed by its architect before its first phase: " + f.Reason
}

type ClaimFailed struct {
	Issue        string
	Role         claim.Role
	Claim        claim.Token
	Reason       string
	Death        string
	StartFailure string
	PodEnd       string
	Cause        supervise.FailureCause
	Budgets      supervise.Budgets
	Limits       supervise.Limits
	OpenedAt     time.Time            `json:",omitzero"`
	PendingLook  *supervise.CheckLook `json:",omitempty"`
	StartRow     int64                `json:",omitzero"`
}

func (f ClaimFailed) namedIssue() (string, bool) { return f.Issue, true }

func ClaimFailedOf(c supervise.Claim, limits supervise.Limits) ClaimFailed {
	var openedAt time.Time
	var pendingLook *supervise.CheckLook
	if pending := c.Pending; pending != nil {
		look := pending.CheckLook
		pendingLook, openedAt = &look, look.OpenedAt
	}
	if openedAt.IsZero() {
		openedAt = c.ServingCheck().OpenedAt
	}
	return ClaimFailed{Issue: c.Issue, Role: c.Role, Claim: NamedClaim(c), Reason: c.Failure, PodEnd: c.PodEnd,
		Death: c.LastDeathCause, StartFailure: c.LastStartFailure,
		Cause: c.FailureCause, Budgets: c.Budgets, Limits: limits, OpenedAt: openedAt, PendingLook: pendingLook, StartRow: c.LastStartRow}
}

func NamedClaim(c supervise.Claim) claim.Token {
	named, err := record.SuperviseClaimNamed(c.Project, c.Issue, c.Role, c.Token)
	if err != nil {
		return c.Token
	}
	return named
}

type SessionLost struct {
	Issue   string
	Role    claim.Role
	Claim   claim.Token
	Detail  string
	Cause   supervise.SessionLoss
	Session string
}

func (f SessionLost) namedIssue() (string, bool) { return f.Issue, true }

type SessionStoreFault struct {
	Issue  string
	Role   claim.Role
	Detail string
}

func (f SessionStoreFault) namedIssue() (string, bool) { return f.Issue, true }

type ClaimWriteRefused struct {
	Issue      string
	Role       claim.Role
	Tree       string
	Store      string
	Stored     supervise.ClaimState
	Refused    supervise.ClaimState
	Generation uint64
	SQLState   string
	Constraint string
}

func (f ClaimWriteRefused) namedIssue() (string, bool) { return f.Issue, true }

type MemoryGuardKill struct {
	Issue  string
	Token  claim.Token
	PodUID string
	Report shimwire.LauncherMemoryKill
}

func (f MemoryGuardKill) namedIssue() (string, bool) { return f.Issue, true }

type ControllerMemoryGuardKill struct {
	Token  claim.Token
	PodUID string
	Report shimwire.LauncherMemoryKill
}

func (ControllerMemoryGuardKill) namedIssue() (string, bool) { return "", false }

type VolumeNearFull struct {
	Issue  string
	PodUID string
	Report record.VolumeNearFull
}

func (f VolumeNearFull) namedIssue() (string, bool) { return f.Issue, true }

type ClaimLaunched struct {
	Issue      string
	Claim      claim.Token
	Generation uint64
	Profile    string
}

func (f ClaimLaunched) namedIssue() (string, bool) { return f.Issue, true }

type ClaimReady struct {
	Issue    string
	Role     claim.Role
	Claim    claim.Token
	Launch   uint64
	Paced    bool
	Relaunch string
}

func (f ClaimReady) namedIssue() (string, bool) { return f.Issue, true }

type TaskConfirmed struct {
	Issue      string
	Role       claim.Role
	Generation uint64
}

func (f TaskConfirmed) namedIssue() (string, bool) { return f.Issue, true }

type GateRequestFound struct {
	Issue        string
	Generation   uint64
	ArtifactID   string
	RequestAsk   string
	WaitsOnAgent bool
	Since        int64
}

func (f GateRequestFound) namedIssue() (string, bool) { return f.Issue, true }

type CatchUpApplied struct {
	Issue   string
	Through int64
}

func (f CatchUpApplied) namedIssue() (string, bool) { return f.Issue, true }

type LingerExpired struct {
	Issue       string
	Generation  uint64
	RetrosEnded *time.Time
}

func (f LingerExpired) namedIssue() (string, bool) { return f.Issue, true }

type DaemonBooted struct {
	Boot  int64
	Links *BootLinks
}

type BootLinks struct {
	Issues map[string]IssueLinks
	Reads  []PullRequestLinkReadDone
}

type IssueLinks struct {
	Seq   int64
	Links []PullRequestLink
}

func (DaemonBooted) namedIssue() (string, bool) { return "", false }

type CutoverMergerRepair struct{}

func (CutoverMergerRepair) namedIssue() (string, bool) { return "", false }

type OwnersAcceptanceRepair struct{}

func (OwnersAcceptanceRepair) namedIssue() (string, bool) { return "", false }

type CheckReport struct {
	Issue       string
	Claim       claim.Token
	Look        int
	OpenedAt    time.Time `json:",omitzero"`
	Verdict     string
	Summary     string
	WakeAt      *time.Time
	ResultFloor int64 `json:",omitzero"`
}

func (f CheckReport) namedIssue() (string, bool) { return f.Issue, true }

type CheckWakeDue struct {
	Issue       string
	Look        int
	OpenedAt    time.Time
	WakeAt      time.Time
	Reason      string
	RecheckHold bool `json:",omitempty"`
}

func (f CheckWakeDue) namedIssue() (string, bool) { return f.Issue, true }

func CheckWakeOf(issue string, wake record.CheckWakeDue) CheckWakeDue {
	return CheckWakeDue{Issue: issue, Look: wake.Look, OpenedAt: wake.OpenedAt, WakeAt: wake.WakeAt,
		Reason: wake.Reason, RecheckHold: wake.RecheckHold}
}

type CheckLookEnded struct {
	Issue     string
	Look      int
	Cause     string
	OpenedAt  time.Time
	StartHeld bool `json:",omitempty"`
}

func (f CheckLookEnded) namedIssue() (string, bool) { return f.Issue, true }

type CheckBound struct {
	Issue    string
	OpenedAt time.Time `json:",omitzero"`
}

func (f CheckBound) namedIssue() (string, bool) { return f.Issue, true }

type RetroReport struct {
	Issue      string
	Claim      claim.Token
	Generation uint64
	PlanRating *record.PlanRating
}

func (f RetroReport) namedIssue() (string, bool) { return f.Issue, true }

type RetroBoundEnded struct {
	Issue      string
	Generation uint64
}

func (f RetroBoundEnded) namedIssue() (string, bool) { return f.Issue, true }

type ListenerWake struct {
	Kind    string
	Role    string
	Session string
	Topic   string
	At      time.Time
	Kept    bool
	Report  string
}

func (ListenerWake) namedIssue() (string, bool) { return "", false }

const (
	ListenerWakeRole     = "role_message"
	ListenerWakeAgent    = "agent_message"
	ListenerWakeFollowed = "followed_topic"
	ListenerWakeReady    = "listener_ready"
)

type PodBackstopDue struct {
	ID    int64
	Issue string
	Claim claim.Token
	Role  claim.Role
}

func (f PodBackstopDue) namedIssue() (string, bool) { return f.Issue, true }

type WorkerSilent struct {
	Issue      string
	Role       claim.Role
	Claim      claim.Token
	Generation uint64
	LastStep   time.Time
	Bound      time.Duration
	Waiting    bool
}

func (f WorkerSilent) namedIssue() (string, bool) { return f.Issue, true }

type WorkerBackgroundStalled struct {
	Issue      string
	Role       claim.Role
	Claim      claim.Token
	Generation uint64
	Since      time.Time
	Kinds      []string
	Bound      time.Duration
}

func (f WorkerBackgroundStalled) namedIssue() (string, bool) { return f.Issue, true }

type Handler interface {
	Apply(context.Context, pgx.Tx, Fact) (Result, error)
}

type Result struct {
	Refusal    *Refusal
	Duplicate  bool
	Unspent    bool
	Defect     *DefectAnswer
	Wait       *record.Run
	WaitEnded  bool
	Started    []claim.Role
	OutdatedBy int64
}

type Refusal struct {
	Status  int
	Code    string
	Message string
	Reasons []plan.Refusal
}

func PlanRefused(reasons []plan.Refusal) *Refusal {
	texts := make([]string, len(reasons))
	for i, reason := range reasons {
		texts[i] = reason.Reason
	}
	return &Refusal{Status: 409, Code: "PLAN_REFUSED", Message: "Legion refused this plan and recorded nothing: " + strings.Join(texts, " "), Reasons: reasons}
}

func MergeMovedFromRunningTask(task string, needers []string) plan.Refusal {
	named := "task " + needers[0]
	if len(needers) > 1 {
		named = "tasks " + strings.Join(needers, ", ")
	}
	return plan.Refusal{Task: task, Reason: fmt.Sprintf("task %s is running and is the task that merges, and this version makes %s need it, "+
		"which moves the merge away from it.", task, named)}
}

func MergeMovedToPassedTask(task string) plan.Refusal {
	return plan.Refusal{Task: task, Reason: fmt.Sprintf("task %s passed its own steps as a task that does not merge, and this version makes it the task that merges, "+
		"since no task needs it, so its work would never merge. Keep a task that needs it.", task)}
}

func TaskWorkRemoved(task string, work []string) plan.Refusal {
	return plan.Refusal{Task: task, Reason: fmt.Sprintf("task %s has implementation work (%s), and removing implementation work needs a recorded disposition of it, "+
		"which this release of Legion cannot take yet. Keep task %s in the plan.", task, strings.Join(work, ", "), task)}
}

func PlanVersionOld(issue string, held, given int) *Refusal {
	return &Refusal{Status: 409, Code: "PLAN_VERSION_OLD", Message: fmt.Sprintf(
		"the plan in force of %s is version %d, and Legion takes only a later version: version %d changed nothing.", issue, held, given)}
}

func PlanDocumentChanged(issue, artifact string) *Refusal {
	return &Refusal{Status: 409, Code: "PLAN_DOCUMENT_CHANGED", Message: fmt.Sprintf(
		"the plan in force of %s is document %s; give a later version of that document.", issue, artifact)}
}

func GroupClause(issue string, group record.Assignment) string {
	return fmt.Sprintf("%s is in the variant %s of the experiment %s, whose issues run the project's default steps.", issue, group.Variant, group.Experiment)
}

func PlanNotTaken(issue string, group record.Assignment) *Refusal {
	return &Refusal{Status: 409, Code: "PLAN_NOT_TAKEN", Message: GroupClause(issue, group) +
		" Legion takes no plan from its owner for this issue, only a version that changes nothing but the text of its running task default." +
		" This plan changed nothing."}
}

func TaskNotStopped(issue string, group record.Assignment) *Refusal {
	return &Refusal{Status: 409, Code: "PLAN_NOT_TAKEN", Message: GroupClause(issue, group) +
		" Legion takes no stop of its tasks from its owner. This stop changed nothing."}
}

func StartedBeforePlans(issue string) plan.Refusal {
	return plan.Refusal{Reason: fmt.Sprintf(
		"%s started its work before Legion took plans, so it runs the steps it started with to their end. This plan changed nothing.", issue)}
}

func HeldPlanChanged(issue string, read HeldPlan, now record.PlanVersion) plan.Refusal {
	was := "no version of a document"
	if read.ArtifactID != "" {
		was = fmt.Sprintf("version %d of document %s", read.Version, read.ArtifactID)
	}
	return plan.Refusal{Reason: fmt.Sprintf(
		"the plan in force of %s changed while register_plan read it: it read %s, and the plan in force is version %d of document %s now. Give the plan again. This plan changed nothing.",
		issue, was, now.Version, now.ArtifactID)}
}

func PlanStaleGeneration(issue string, given, now uint64) *Refusal {
	return &Refusal{Status: 409, Code: "PLAN_STALE_GENERATION", Message: fmt.Sprintf(
		"the plan was given for generation %d of %s, and %s is on generation %d now. Give the plan again. This plan changed nothing.", given, issue, issue, now)}
}

func TaskStaleGeneration(issue string, given, now uint64) *Refusal {
	return staleGeneration("TASK_STALE_GENERATION", "the stop", issue, given, now, "Ask for the stop again if the task of this run must stop. This stop changed nothing.")
}

func staleGeneration(code, request, issue string, given, now uint64, then string) *Refusal {
	return &Refusal{Status: 409, Code: code, Message: fmt.Sprintf(
		"%s was asked for generation %d of %s, and %s is on generation %d now. %s", request, given, issue, issue, now, then)}
}

func staleEntry(code, request, issue string, given, now record.StepEntry, then string) *Refusal {
	return &Refusal{Status: 409, Code: code, Message: fmt.Sprintf(
		"%s was asked of %s of %s, and %s stands at %s now. %s", request, describeEntry(given), issue, issue, describeEntry(now), then)}
}

func describeEntry(entry record.StepEntry) string {
	if entry == (record.StepEntry{}) {
		return "no run of a step"
	}
	return fmt.Sprintf("run %d of the %s at place %d of task %s", entry.Starts, entry.Place.Kind, entry.Place.Place, entry.Place.Task)
}

func IssueOutsideTree(issue string, architect claim.Token, operation string) *Refusal {
	return &Refusal{Status: 403, Code: "ISSUE_OUTSIDE_TREE", Message: fmt.Sprintf(
		"%s is outside the architect tree now: %s is no architect of its tree, so %s changed nothing.", issue, architect, operation)}
}

func IssueNotOwned(operation, issue string, architect claim.Token) *Refusal {
	return &Refusal{Status: 403, Code: "ISSUE_NOT_OWNED", Message: fmt.Sprintf(
		"%s of %s belongs to its own architect or one above it in the tree, and %s is neither now, so %s changed nothing.", operation, issue, architect, operation)}
}

func TaskNotFound(issue, task string, tasks []string) *Refusal {
	message := fmt.Sprintf("%s has no plan of tasks in Legion's record, so it has no task %s. This stop changed nothing.", issue, task)
	if len(tasks) > 0 {
		message = fmt.Sprintf("the plan Legion runs for %s has no task %s; its tasks are %s. This stop changed nothing.", issue, task, strings.Join(tasks, ", "))
	}
	return &Refusal{Status: 404, Code: "TASK_NOT_FOUND", Message: message}
}

type TaskAct int

const (
	ChangeOfTask TaskAct = iota
	StopOfTask
)

func (act TaskAct) words() (does, call string) {
	if act == StopOfTask {
		return "stop", "stop"
	}
	return "change", "plan"
}

func FinishedTask(issue, task string, state record.TaskState, act TaskAct) *Refusal {
	var stands string
	switch state {
	case record.TaskDone:
		stands = "is done"
	case record.TaskLeft:
		stands = "left the workflow with its issue before it was done"
	default:
		return nil
	}
	does, call := act.words()
	return &Refusal{Status: 409, Code: "TASK_DONE", Message: fmt.Sprintf(
		"task %s of %s %s, so nothing of it is left to %s. This %s changed nothing.", task, issue, stands, does, call)}
}

func TaskAwaitsPerson(issue, task string) *Refusal {
	return &Refusal{Status: 409, Code: "TASK_AWAITING_PERSON", Message: fmt.Sprintf(
		"%s waits on a person before its first step, and Legion cannot stop task %s there. To change the task, give a later version of the plan with register_plan; to stop it, call stop_task again once the person has answered. This stop changed nothing.", issue, task)}
}

func TaskRequired(issue string, tasks []string, at phase.Phase) *Refusal {
	return &Refusal{Status: 409, Code: "TASK_REQUIRED", Message: fmt.Sprintf(
		"tasks %s of %s each stand at %s: name the task with task.", strings.Join(tasks, ", "), issue, at)}
}

func TaskNotAtPhase(issue, task string, stands, at phase.Phase) *Refusal {
	if stands == "" {
		return &Refusal{Status: 409, Code: "TASK_NOT_AT_PHASE", Message: fmt.Sprintf(
			"the plan of %s holds no task %s, so it stands at no %s.", issue, task, at)}
	}
	return &Refusal{Status: 409, Code: "TASK_NOT_AT_PHASE", Message: fmt.Sprintf(
		"task %s of %s stands at %s, not at %s.", task, issue, stands, at)}
}

func TaskOfNoPlan(issue, task string) *Refusal {
	return &Refusal{Status: 409, Code: "TASK_NOT_AT_PHASE", Message: fmt.Sprintf(
		"%s has no plan of tasks in Legion's record, so it has no task %s; a call that names no task acts on %s itself. This call changed nothing.", issue, task, issue)}
}

func RetryOfStoppedTask(issue, task, reason string) *Refusal {
	return &Refusal{Status: 409, Code: "TASK_STOPPED", Message: fmt.Sprintf(
		"%s; a later version of the plan that changes the task starts it again at its first step (register_plan), and a task that never started waits for its gate and its line first. This retry changed nothing.", stoppedSentence(issue, task, reason))}
}

func RetryOfPlanSinksHold(code, words string) *Refusal {
	return &Refusal{Status: 409, Code: code, Message: words + " " + record.PlanSinksArchitectCallInstruction}
}

func stoppedSentence(issue, task, reason string) string {
	if strings.HasPrefix(reason, fmt.Sprintf("task %s of %s ", task, issue)) {
		return reason
	}
	return fmt.Sprintf("task %s of %s was stopped: %s", task, issue, reason)
}

func RetryOfHeldParent(issue string, from phase.Phase, holding string) *Refusal {
	return &Refusal{Status: 409, Code: "HELD_FOR_CHILDREN", Message: HeldParentWaitsForChildren(issue, from, holding) + " This retry changed nothing."}
}

func HeldParentWaitsForChildren(issue string, from phase.Phase, holding string) string {
	return fmt.Sprintf("%s waits before %s while %s. %s", issue, HeldParentWaitsBefore(from), holding, HeldParentRetroStarts)
}

func HeldParentWaitsBefore(from phase.Phase) string {
	if from == phase.Merging {
		return "its merge and its retro"
	}
	return "its retro"
}

const HeldParentRetroStarts = "Legion starts its merger and its retro together, or its retro alone on a run that started before this release, " +
	"by itself once nothing holds it any longer: no issue beneath it is still in the workflow and not in verifying, " +
	"no root that rests on its approval is still in the workflow, and no Dispatch child of it is open."

func RetryOfHeldParentUntilTreeRuns(issue string, from phase.Phase, tree string, lingers bool) *Refusal {
	return &Refusal{Status: 409, Code: "HELD_FOR_CHILDREN", Message: HeldParentWaitsForTree(issue, from, tree, lingers) + " This retry changed nothing."}
}

func HeldParentWaitsForTree(issue string, from phase.Phase, tree string, lingers bool) string {
	before := HeldParentWaitsBefore(from)
	waits := fmt.Sprintf("its tree %s waits in the line to be opened, and Legion starts %s once the tree runs", tree, before)
	if lingers {
		waits = fmt.Sprintf("its tree %s lingers after its root left the workflow, and Legion starts %s once the tree runs again", tree, before)
	}
	return fmt.Sprintf("%s waits before %s, and no issue holds it any longer: %s.", issue, before, waits)
}

func ChildInOtherTree(key, tree, want string) *Refusal {
	return &Refusal{Status: 409, Code: "CHILD_IN_OTHER_TREE", Message: fmt.Sprintf("%s runs in the tree of %s, not %s", key, tree, want)}
}

func ChildNotAdoptable(key, tree, reason string) *Refusal {
	return &Refusal{Status: 409, Code: "CHILD_NOT_ADOPTABLE", Message: fmt.Sprintf("%s cannot join the tree of %s: %s", key, tree, reason)}
}

func StepWorkerFence(issue string, role claim.Role, token, worker claim.Token) *Refusal {
	if worker == "" || token == "" || token == worker {
		return nil
	}
	return &Refusal{Status: 409, Code: "HANDOFF_NOT_THE_STEPS_WORKER", Message: fmt.Sprintf(
		"%s is a claim of the %s of %s, and %s works its step: only that claim's completion reports the step; this completion changed nothing",
		token, role, issue, worker)}
}

func NoStepOfPlan(role claim.Role, issue string) *Refusal {
	return &Refusal{Status: 409, Code: "HANDOFF_NOT_CURRENT_PHASE", Message: fmt.Sprintf(
		"the %s's agent runs no step of any task of the plan of %s, so the completion completes no phase; this completion changed nothing", role, issue)}
}

func InvalidReturnTo(returnTo int64) *Refusal {
	return &Refusal{Status: 400, Code: "INVALID_RETURN_TO", Message: fmt.Sprintf(
		"returnTo is %d, and it names a step of the task by its place, 1 for its first; nothing was recorded", returnTo)}
}

const LookIDRule = "A report gives check_opened_at and look_id from the task of its look."

func AnotherCheckOpen(look int) string {
	return fmt.Sprintf("Another production check is open at look %d. %s", look, LookIDRule)
}

const (
	LookIDLineOpen  = "This look has the look id `"
	LookIDLineClose = "`"
)

func LookIDLine(id string) string {
	return LookIDLineOpen + id + LookIDLineClose + ". Your report gives check_opened_at and look_id from this task."
}

func ApplyFact(ctx context.Context, pool store.TxPool, source, eventID string, fact Fact, handlers ...Handler) (Result, error) {
	source, eventID, fact = storetext.Text(source), storetext.Text(eventID), storetext.Strings(fact)
	hooks := hooksFor(fact)
	if hooks != nil && hooks.BeforeTransaction != nil {
		if err := hooks.BeforeTransaction(ctx, source, eventID, fact); err != nil {
			return Result{}, err
		}
	}
	joins := pg.CommitScoped(ctx)
	if !joins && !readAlready(ctx) {
		ctx = readFact(ctx, pool, fact, handlers)
	}
	resolver := reviewResolverOf(handlers)
	var unnamed []PullRequestLink
	for attempt := 1; ; {
		result, err := applyFactAttempt(ctx, pool, source, eventID, fact, unnamed, handlers, hooks, joins, resolver, attempt)
		var refused *pullRequestKeyNotHeld
		if errors.As(err, &refused) && !joins && len(unnamed) < unnamedKeysBound &&
			!slices.ContainsFunc(unnamed, func(pr PullRequestLink) bool { return pr.Number == refused.number }) {
			slog.Warn("intake: a fact recorded a pull request it did not name; its attempt was refused with nothing written, and it runs again with that pull request's key taken before its handlers",
				"source", source, "event_id", eventID, "repo", refused.repo(), "number", refused.number)
			unnamed = append(unnamed, PullRequestLink{Repo: refused.repo(), Number: refused.number})
			continue
		}
		var held *KeptReviewHold
		if errors.As(err, &held) && !joins && !held.readFailed() {
			if attempt < keptReviewAttempts {
				attempt++
				continue
			}
			slog.Info("intake: a recorder found a review kept after its reads at each of its attempts; it wrote nothing and runs again on its own retry",
				"source", source, "event_id", eventID, "attempts", attempt, "error", err)
			return result, keptReviewRetry(err)
		}
		if attempt > 1 {
			slog.Info("intake: a recorder ran again because a review was kept for its pull request after it read the kept reviews",
				"source", source, "event_id", eventID, "attempts", attempt, "attempts_bound", keptReviewAttempts, "error", err)
		}
		return result, err
	}
}

func applyFactAttempt(ctx context.Context, pool store.TxPool, source, eventID string, fact Fact, unnamed []PullRequestLink, handlers []Handler,
	hooks *TestHooks, joins bool, resolver ReviewResolver, attempt int) (Result, error) {
	transact := func(write func(context.Context, pgx.Tx) error) error {
		return store.TransactScoped(ctx, pool, fmt.Sprintf("apply fact %s/%s (%T)", source, eventID, fact), treelock.Exclusive(), write)
	}
	if hooks != nil && hooks.Transact != nil {
		transact = func(write func(context.Context, pgx.Tx) error) error {
			return hooks.Transact(ctx, pool, write)
		}
	}
	var writes *store.InFlight
	if local, ok := pool.(inFlightWrites); ok {
		writes = local.InFlight()
	}
	resolution := keptResolution{resolver: resolver, reviews: map[int64]PullRequestReview{}}
	var recorders []PullRequestLink
	for _, pr := range recordedPullRequests(fact) {
		recorders = append(recorders, pr.link)
	}
	recorders = append(recorders, unnamed...)
	numbers := pullRequestNumbers(fact)
	for _, pr := range unnamed {
		numbers = append(numbers, pr.Number)
	}
	if !joins {
		var err error
		if resolution, err = resolveKeptReviews(ctx, pool, recorders, resolver); err != nil {
			return Result{}, err
		}
		if hooks != nil && hooks.AfterKeptReviewsResolved != nil && len(recorders) > 0 {
			hooks.AfterKeptReviewsResolved(ctx, source, eventID, fact, attempt)
		}
	}
	var result Result
	all := handlers
	if err := transact(func(ctx context.Context, tx pgx.Tx) error {
		result = Result{}
		rec := &recording{held: map[int]bool{}, points: recordingPoints(ctx, fact), resolved: resolution}
		ctx = withRecording(ctx, rec)
		if err := takePullRequestKeys(ctx, tx, rec, numbers); err != nil {
			return err
		}
		if hooks != nil && hooks.AfterPullRequestKeys != nil {
			hooks.AfterPullRequestKeys(ctx, source, eventID, fact)
		}
		firstSeen, err := record.NewStore().MarkProcessed(ctx, tx, source, eventID)
		if err != nil {
			return err
		}
		if mark, ok := ctx.Value(dispatchMarkKey{}).(string); ok {
			if _, err := record.NewStore().MarkProcessed(ctx, tx, "dispatch", storetext.Text(mark)); err != nil {
				return err
			}
		}
		if err := recordStreamPosition(ctx, tx); err != nil {
			return err
		}
		if !factApplies(fact, firstSeen) {
			result = Result{Duplicate: true}
			return closeReplayed(ctx, tx, record.IntakeAlreadyApplied)
		}
		kept, older, err := keepOrJudge(ctx, tx, source, eventID, fact, hooks)
		if err != nil {
			return err
		}
		if kept {
			for _, handler := range all {
				if keeper, ok := handler.(Keeper); ok {
					if err := keeper.KeptFact(ctx, tx, fact); err != nil {
						return err
					}
				}
			}
		}
		if kept || older {
			return closeReplayed(ctx, tx, record.IntakeApplied)
		}

		if issue, ok := fact.(DispatchIssue); ok && issue.Authority != nil {
			if err := record.ObserveEngineIssue(ctx, tx, *issue.Authority); err != nil {
				return fmt.Errorf("record Dispatch's workflow authority for %s: %w", issue.Key, err)
			}
		}
		settled, apply, outdatedBy, err := settleObserved(ctx, tx, fact)
		if err != nil {
			return err
		}
		applying := handlers
		if !apply {
			applying = nil
		} else if settled, err = takeOwnWriteAsker(ctx, tx, writes, fact, settled); err != nil {
			return err
		}
		fact := settled
		ctx, settle := OpenSettlers(ctx, applying...)
		applied, err := ApplyHandlers(ctx, tx, fact, applying)
		if err != nil {
			return err
		}
		result = applied
		result.OutdatedBy = outdatedBy
		if err := settle(ctx, tx); err != nil {
			return err
		}
		if hooks != nil && hooks.Applied != nil && apply {
			hooks.Applied(ctx, source, eventID, fact)
		}
		if err := replayRecorded(ctx, tx, rec, all); err != nil {
			return err
		}
		_, report := fact.(CheckReport)
		if firstSeen && ((report && result.Refusal != nil) || result.Unspent) {
			if err := record.NewStore().ForgetProcessed(ctx, tx, source, eventID); err != nil {
				return err
			}
		}
		return closeReplayed(ctx, tx, record.IntakeApplied)
	}); err != nil {
		return Result{}, err
	}
	return result, nil
}

func OnCommitBeforeNextFact(ctx context.Context, fn func()) {
	pg.OnCommitBeforeRelease(ctx, fn)
}

func ApplyHandlers(ctx context.Context, tx pgx.Tx, fact Fact, handlers []Handler) (Result, error) {
	var result Result
	for _, handler := range handlers {
		applied, err := handler.Apply(ctx, tx, fact)
		if err != nil {
			return Result{}, err
		}
		if result.Refusal == nil {
			result.Refusal = applied.Refusal
		}
		if result.Defect == nil {
			result.Defect = applied.Defect
		}
		if result.Wait == nil {
			result.Wait = applied.Wait
		}
		result.WaitEnded = result.WaitEnded || applied.WaitEnded
		if len(result.Started) == 0 {
			result.Started = applied.Started
		}
		result.Unspent = result.Unspent || applied.Unspent
	}
	return result, nil
}

func factApplies(fact Fact, firstSeen bool) bool {
	if _, plan := fact.(PlanGiven); plan {
		return true
	}
	return firstSeen
}

type inFlightWrites interface {
	InFlight() *store.InFlight
}

func Applied(ctx context.Context, pool store.TxPool, source string, eventIDs []string) (map[string]bool, error) {
	applied := make(map[string]bool, len(eventIDs))
	if len(eventIDs) == 0 {
		return applied, nil
	}
	stored := storetext.Strings(eventIDs)
	var ids []string
	err := store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		ids, err = record.NewStore().ProcessedOf(ctx, tx, storetext.Text(source), stored)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read which %s facts are applied: %w", source, err)
	}
	found := make(map[string]bool, len(ids))
	for _, id := range ids {
		found[id] = true
	}
	for i, id := range eventIDs {
		if found[stored[i]] {
			applied[id] = true
		}
	}
	return applied, nil
}

var errFoundUnmarked = errors.New("the fact's id was found unmarked")

func recordDuplicate(ctx context.Context, pool store.TxPool, source, eventID string) (bool, error) {
	source, eventID = storetext.Text(source), storetext.Text(eventID)
	err := store.TransactScoped(ctx, pool, "record duplicate fact "+source+"/"+eventID, treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		firstSeen, err := record.NewStore().MarkProcessed(ctx, tx, source, eventID)
		if err != nil {
			return err
		}
		if firstSeen {
			return errFoundUnmarked
		}
		if err := recordStreamPosition(ctx, tx); err != nil {
			return err
		}
		return closeReplayed(ctx, tx, record.IntakeAlreadyApplied)
	})
	if errors.Is(err, errFoundUnmarked) {
		return false, nil
	}
	return err == nil, err
}

func settleObserved(ctx context.Context, tx pgx.Tx, fact Fact) (Fact, bool, int64, error) {
	issue, ok := fact.(DispatchIssue)
	if !ok {
		return fact, true, 0, nil
	}
	issue.OutdatedBy = 0
	fact = issue
	if !issue.Observed && issue.Seq == 0 {
		return fact, true, 0, nil
	}
	store := record.NewStore()
	if issue.Observed {
		recorded, err := store.Issue(ctx, tx, issue.Key)
		if err != nil {
			return nil, false, 0, fmt.Errorf("read the record of %s before applying Dispatch's view of it: %w", issue.Key, err)
		}
		if recorded != nil {
			return deliveredInPlace(issue)
		}
	}
	applied, err := store.DispatchIssueApplied(ctx, tx, issue.Key)
	if err != nil {
		return nil, false, 0, err
	}
	outdated := applied > issue.Seq
	if !issue.Observed {
		outdated = record.Outdated(record.EventSeq, applied, issue.Seq)
	}
	switch {
	case issue.Observed && outdated:
		return nil, false, applied, nil
	case issue.Observed:
		issue.Observed, issue.Delivered = false, nil
		return issue, true, 0, nil
	case !outdated:
		return fact, true, 0, nil
	}
	recorded, err := store.Issue(ctx, tx, issue.Key)
	if err != nil {
		return nil, false, 0, fmt.Errorf("read the record of %s before applying its event at %d: %w", issue.Key, issue.Seq, err)
	}
	if recorded != nil {
		return fact, true, 0, nil
	}
	issue.OutdatedBy = applied
	return issue, true, applied, nil
}

func deliveredInPlace(view DispatchIssue) (Fact, bool, int64, error) {
	if view.Delivered == nil {
		return nil, false, 0, nil
	}
	delivered := *view.Delivered
	delivered.Ancestry, delivered.Reread, delivered.PreparedAgainst = view.Ancestry, view.Reread, view.PreparedAgainst
	if strings.EqualFold(delivered.ResolvedRepo, view.ResolvedRepo) {
		delivered.RepositoryRead, delivered.RepositoryRefusal, delivered.RepositoryRefusalKind =
			view.RepositoryRead, view.RepositoryRefusal, view.RepositoryRefusalKind
	}
	return delivered, true, 0, nil
}

func takeOwnWriteAsker(ctx context.Context, tx pgx.Tx, writes *store.InFlight, arrived, settled Fact) (Fact, error) {
	issue, ok := settled.(DispatchIssue)
	if !ok {
		return settled, nil
	}
	arrivedIssue, _ := arrived.(DispatchIssue)
	event := takingEvent(arrivedIssue)
	if event == nil {
		return settled, nil
	}
	pending, applied, err := pendingOwnWrite(ctx, tx, writes, event.Key, event.Seq, event)
	if err != nil {
		return nil, err
	}
	if pending != nil {
		return nil, pending.Wait()
	}
	records := record.NewStore()
	asker, err := records.TakeOwnWriteAsker(ctx, tx, event.Key, event.Seq)
	if err != nil {
		return nil, err
	}
	if asker == nil || asker.Requester == "" || !ownStatusEvent(issue, asker.Status) {
		return settled, nil
	}
	if applied < 0 {
		if applied, err = records.DispatchIssueApplied(ctx, tx, event.Key); err != nil {
			return nil, err
		}
	}
	switch {
	case asker.ReadingSeq < applied:
		return settled, nil
	case asker.LandedSeq > 0 && event.Seq > asker.LandedSeq:
		return settled, nil
	case asker.LandedSeq == 0 && writes.Active(asker.Operation):
		return nil, &RetryLater{After: ownWriteSettleWait, Waiting: true, Err: fmt.Errorf(
			"the event of %s at sequence %d waits for the daemon's status write of it at sequence %d to %s to settle", event.Key, event.Seq, asker.ReadingSeq, asker.Status)}
	}
	issue.Requester, issue.StatusMoveSeq = asker.Requester, issue.Seq
	if asker.Person != "" {
		issue.PersonActor = asker.Person
	}
	return issue, nil
}

const ownWriteSettleWait = time.Second
