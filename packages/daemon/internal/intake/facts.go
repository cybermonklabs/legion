package intake

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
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

type DispatchReport struct {
	Issue   string
	Run     string
	Receipt string
}

func (f DispatchReport) namedIssue() (string, bool) { return f.Issue, true }

type AncestryRead struct {
	Seq      int64
	Parent   string
	Chain    []string
	Parents  []record.DispatchReading
	Complete bool
}

// KeepNewerParent preserves the recorded parent without consuming the other fields of a Dispatch fact.
func (f DispatchIssue) KeepNewerParent(ctx context.Context, tx pgx.Tx, records record.Store, stored *record.Issue) (DispatchIssue, error) {
	var parent string
	var storedAncestry []string
	if stored != nil {
		parent, storedAncestry = ParentKey(stored.Parent), stored.Ancestry
	}
	if f.Seq == 0 {
		return f, nil
	}
	if len(f.AncestryReads) != 0 {
		held, current, err := records.PutDispatchParentReads(ctx, tx, f.AncestryReads)
		if err != nil {
			return f, err
		}
		if !current && f.AncestryComplete && f.AncestorsKnown && stored != nil && stored.Tree != stored.Key && stored.StoppedBy == "" {
			return f, fmt.Errorf("the tree leave of %s at sequence %d needs its current Dispatch chain", f.Key, f.Seq)
		}
		f.AncestryComplete = f.AncestryComplete && current
		if held.Seq > 0 && held.Parent != f.Parent {
			f.Parent, f.ParentKnown = held.Parent, true
			f.Ancestors, f.AncestorsKnown = nil, false
		}
		if !f.AncestryComplete {
			f.Ancestry, f.Ancestors, f.AncestorsKnown = nil, nil, false
			if f.Parent == parent {
				f.Ancestry = storedAncestry
			}
		}
		return f, nil
	}
	held, err := records.DispatchParent(ctx, tx, f.Key)
	if err != nil || held.Seq == 0 || held.Seq < f.Seq || held.Seq == f.Seq && held.Parent == f.Parent {
		return f, err
	}
	f.Parent, f.ParentKnown, f.Ancestry = held.Parent, true, nil
	f.Ancestors, f.AncestorsKnown = nil, false
	if held.Parent == parent {
		f.Ancestry = storedAncestry
	}
	return f, nil
}

type DispatchIssue struct {
	Key          string
	CreatedAt    time.Time
	Seq          int64
	RankRevision *int64
	Type         string
	Status       string
	Title        string
	Parent       string
	// ParentKnown says Parent is Dispatch's own answer: a parent key, or a null on the event whose changed
	// list names the parent. Dispatch writes a parent in a project the reader cannot see as null, so a null on
	// any other event, or a payload without the parent key, says nothing about where the issue is.
	ParentKnown bool
	// Ancestors is the issue's parent chain as the event carries it, parent first up to the root, with
	// each key in a project the reader cannot see left out. AncestorsKnown says the event carried the
	// chain: Dispatch writes it on issue.created, issue.updated and issue.closed, and not on an event
	// stored before it did. A hidden parent shows as a null parent, but its visible ancestors stay.
	Ancestors      []string
	AncestorsKnown bool
	Rank           string
	HandedOver     bool

	Priority record.Priority

	Resolved record.Resolved

	ResolvedOnly bool

	Labels []string

	ActorSession string

	DaemonActor bool

	PersonActor string

	Requester claim.Role

	StatusRole claim.Role

	ResolvedRepo string

	Blockers []string

	ResolvedRepoMissing bool

	RepositoryRefusal string

	RepositoryRefusalKind RepositoryRefusalKind

	RepositoryRead *ghbranch.Repository

	PreparedAgainst string

	Ancestry         []string
	AncestryReads    []record.DispatchReading
	AncestryComplete bool

	Reread map[string]AncestryRead

	ClaimedBy  string
	ClaimKnown bool

	Links      []PullRequestLink
	LinksKnown bool

	Observed bool

	Delivered *DispatchIssue

	StatusMoveSeq int64

	ParkSeq int64

	StatusChanged     bool
	CancelledCloseSeq int64
	VerifiedCloseAt   *time.Time
	TaskRootHistory   *TaskRootHistoryRead `json:",omitempty"`
	TaskCloseWorkers  []TaskCloseWorker    `json:"-"`
	// DeliveredCommits are the commits the issue's Dispatch workflow, read at a close, shows delivered:
	// the reported commit of each delivered attempt and the head of each merged pull request on a
	// protected base. An agent's done of a verifying issue whose change carries an unmerged head ends
	// the run only where this list holds that head.
	DeliveredCommits []string `json:"-"`

	FoldedCloseSeq int64

	Listed bool

	Recorded bool `json:"-"`

	TodoMoveSeq        int64
	ListedTodoByPerson bool

	LabelSetter string

	// ControllerStatusMove is a status move Dispatch itself attributed to the project's controller
	// (status_role "controller"), by a controller session that wrote Dispatch directly rather than
	// through the daemon's own write.
	ControllerStatusMove bool

	// ManagingParentPark is a status move Dispatch itself attributed to the issue's managing parent
	// (status_role "managing_parent"). Dispatch writes that role only on the park it permits the
	// current managing architect's proven session: its active child's move to backlog (R35).
	ManagingParentPark bool

	ExplicitStop bool

	OutdatedBy int64
}

type TaskCloseWorker struct {
	claim.TaskLaunch
	TeamRun string
	Session string
	Claim   claim.Token
}

// TaskRootHistoryRead bounds a read that found no verified close before a verifying root's todo transition.
type TaskRootHistoryRead struct {
	After   int64
	Through int64
}

// ControllerMove reports a status move of the project's controller: the daemon's write it asked
// for, or its own session's move Dispatch checked as the controller's (StatusRole).
func (f DispatchIssue) ControllerMove() bool {
	return f.DaemonActor && f.Requester == claim.RoleController || f.StatusRole == claim.RoleController
}

// ReadmissionSeq is the sequence of the move back to todo that a re-admission or re-entry on this
// fact records: the move the fact itself proves (TodoMove). A listing's own sequence, an edit's, or a
// record's newest one can be later than that move, and a stop sent between the two must still stop
// the issue's new run, so a fact that proves no move readmits nothing.
func (f DispatchIssue) ReadmissionSeq() (int64, bool) {
	move := f.TodoMove()
	return move, move > 0
}

// TodoMove is the sequence of the move to todo this fact proves, or 0: the move it names, or its own
// sequence when it is an event that changes the status to todo, the daemon's own write of todo, or
// the issue's creation at todo, which opens its todo as a move does.
func (f DispatchIssue) TodoMove() int64 {
	switch {
	case f.Status != "todo":
		return 0
	case f.TodoMoveSeq > 0:
		return f.TodoMoveSeq
	case f.Listed || f.Seq <= 0:
		return 0
	case f.StatusChanged || f.StatusMoveSeq == f.Seq || f.Type == issueCreatedType:
		return f.Seq
	}
	return 0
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
	return i.Status == "todo" && (recorded == nil && (i.HandedOver || i.UnderParentOfItsProject()) ||
		recorded != nil && i.HandedOver && claim.IsTreeRoot(recorded.Key, recorded.Tree))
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

// PersonAskedOwnStatus reports whether the fact is the daemon's own status move that its own-write
// asker settled for a person. The outbox names a person on its asker only for a write it matched
// to that person's current approval of the root's primary spec (outbox.handoverApprover), and the
// API only for a person's own status call; own-write attribution then sets PersonActor and proves
// the move at the event's own sequence (takeOwnWriteAsker). A person's own edit carries the person
// but not the daemon's write, and a daemon write no person asked for carries no person.
func (i DispatchIssue) PersonAskedOwnStatus() bool {
	return i.DaemonActor && i.ActorSession == "" && i.PersonActor != "" && i.Requester == record.RequesterPerson &&
		i.Seq > 0 && i.StatusMoveSeq == i.Seq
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
		ClaimKnown: !issue.ClaimUnread, Links: links, LinksKnown: linksKnown, Observed: true, CancelledCloseSeq: issue.CancelledCloseSeq}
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
		ResolvedRepo: issue.ResolvedRepo, Blockers: issue.BlockedBy, ClaimedBy: issue.ClaimedBy, ClaimKnown: !issue.ClaimUnread, CancelledCloseSeq: issue.CancelledCloseSeq,
		Listed: true}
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
	Issue      string
	Tree       string
	Generation uint64

	ResolvedRepo string

	Seq int64

	TodoMoveSeq int64

	RepositoryRead        *ghbranch.Repository
	RepositoryRefusal     string
	RepositoryRefusalKind RepositoryRefusalKind

	PreparedAgainst string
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

// TreeLeave is the evidence of one Dispatch issue event, Issue, that a tree member's Dispatch parent
// and ancestors are outside its tree. The native issue worker reads it from an issue.updated event it
// applies no status from: an edit that leaves the parent as it was, or a parent move made together
// with a status move. It also reads it from a parent-only move whose own apply left the member in its
// tree, as it does where a listing recorded the event's sequence first. The mirror writes the parent
// it carries to the Dispatch copy, where Dispatch sent one. Admission applies the evidence as it
// applies the same evidence in a DispatchIssue, to an issue whose record has not taken the event's
// sequence, or still holds the event's parent and the legion label. Of a record that took that
// sequence, it keeps the sequence, title, rank and status. Nothing else of the event is applied.
type TreeLeave struct {
	Issue DispatchIssue
}

func (f TreeLeave) namedIssue() (string, bool) { return f.Issue.Key, true }

type DispatchArtifactKind string

const (
	DispatchArtifactApproved         DispatchArtifactKind = "approved"
	DispatchArtifactChangesRequested DispatchArtifactKind = "changes_requested"
	DispatchArtifactVersion          DispatchArtifactKind = "version"

	DispatchArtifactDigest DispatchArtifactKind = "digest"
)

type DispatchArtifact struct {
	Key                 string
	ArtifactID          string
	Kind                DispatchArtifactKind
	Version             int
	Reason              string
	Mark                record.EventMark
	RequestWaitsOnAgent bool

	Actor dispatch.Actor

	ReviewKind     *string
	CarriesVersion *int
	CarryKnown     bool

	Issue *dispatch.Issue

	StatusChangedSeq int64

	DigestOwed     *bool
	Verdict        *bool
	VerdictMark    record.EventMark
	Latest         int
	ContentSHA256  string
	CurrentSHA256  string
	ApprovedSHA256 string
}

func (f DispatchArtifact) namedIssue() (string, bool) { return f.Key, true }

func (f DispatchArtifact) IsRead() bool { return f.Latest > 0 }

type ApprovalRead struct {
	Kind    DispatchArtifactKind
	Version int
	Mark    record.EventMark
	Actor   dispatch.Actor
	Reason  string

	DigestOwed    *bool
	CurrentSHA256 string
	Verdict       *bool
	VerdictMark   record.EventMark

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

	Reviews []dispatch.Review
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
	Issue  string
	Parent string
	Tree   string
	Ran    string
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
	FailedCIRunIDs  []int64
	Serial          int64
}

func (f DispatchCheckState) namedIssue() (string, bool) { return f.Key, true }

type DispatchResultChanged struct {
	CheckIssue     string `json:",omitempty"`
	RecordingIssue string `json:",omitempty"`

	Key        string
	Seq        int64
	ResultID   string
	Check      string
	Verdict    string
	Commit     string    `json:",omitempty"`
	RecordedAt time.Time `json:",omitzero"`
	Retracted  bool      `json:",omitempty"`

	DirectVerification bool `json:",omitempty"`
}

func (f DispatchResultChanged) namedIssue() (string, bool) { return f.Key, true }

// RecordsOwnCheck reports whether the recording issue and check owner both match the event issue.
func (f DispatchResultChanged) RecordsOwnCheck() bool {
	return f.Key != "" && f.CheckIssue == f.Key && f.RecordingIssue == f.Key
}

const PullRequestFinalizedEventType = "pull_request.finalized"

type DispatchPullRequestFinalized struct {
	Key         string
	Repository  string
	PullRequest int
	MergeCommit string
}

func (f DispatchPullRequestFinalized) namedIssue() (string, bool) { return f.Key, true }

// DispatchConsumerPosition is how far the Dispatch consumers of Source have read. AckFloorStream
// stays true after the read. Idle is true only of the moment of the read, and a CoveredThrough past
// the ack floor only of the hold it was read for, so HoldVersion is that hold's version from before
// the read: neither says anything of a hold that began later. A consumer that was made again starts
// its own count, so none of them says anything of a barrier of another source.
type DispatchConsumerPosition struct {
	AckFloorStream int64
	CoveredThrough int64
	HoldVersion    uint64
	Idle           bool
	Source         DispatchSource
}

func (DispatchConsumerPosition) namedIssue() (string, bool) { return "", false }

// Reached reports whether the consumers have handled every matching message up to barrier. A
// sequence counts only against a position read through the same source.
func (p DispatchConsumerPosition) Reached(barrier RecoveryBarrier) bool {
	if barrier.state == barrierNone {
		return true
	}
	return barrier.ReadThrough(p.Source) && (p.Idle || max(p.AckFloorStream, p.CoveredThrough) >= barrier.sequence)
}

type IssueStatus struct {
	Key string

	Project           string
	Status            string
	Blockers          []string
	Seq               int64
	CancelledCloseSeq int64
	RankRevision      *int64
	ClaimedBy         string
	ClaimKnown        bool

	Parent string

	Labels []string
	Rank   string
}

type ControllerTick struct {
	Observed []IssueStatus
}

func (ControllerTick) namedIssue() (string, bool) { return "", false }

type LingerDeadline struct{}

func (LingerDeadline) namedIssue() (string, bool) { return "", false }

type OwedPass struct {
	Since time.Time
}

func (OwedPass) namedIssue() (string, bool) { return "", false }

type ProjectResumed struct {
	Pause int64
}

func (ProjectResumed) namedIssue() (string, bool) { return "", false }

type SignalDeadline struct {
	At time.Time
}

func (SignalDeadline) namedIssue() (string, bool) { return "", false }

type P0BoundChanged struct {
	Change store.P0BoundChange
}

func (P0BoundChanged) namedIssue() (string, bool) { return "", false }

type HandoffComplete struct {
	Issue string
	Role  claim.Role
	Claim claim.Token

	Task string

	Place int

	Generation uint64
	Summary    string
	Verdict    string

	Commit string

	HandoffRecord  string
	HandoffVersion int
	Report         string
	Session        string

	PlanRating *record.PlanRating

	ReturnTo int

	Entry       int64
	FailedTasks []string

	Serving    uint64
	ClaimHolds string

	OwnClaim bool

	Received time.Time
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

	ReturnTo int

	Task string

	PhaseEntry int64
}

func (f BackwardMove) namedIssue() (string, bool) { return f.Issue, true }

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
	Issue string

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

	OlderApproval *record.PersonApproval

	OlderChanges *record.EventMark
	Basis        *record.GateBasis
	ViewOf       string

	DigestOwed    *bool
	Verdict       *bool
	VerdictMark   record.EventMark
	CurrentSHA256 string

	By         claim.Token
	Generation uint64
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
	return Request{Issue: f.Issue, By: f.GivenBy, Generation: f.Generation, Owners: record.OwnerOfTree, Operation: "plan registration",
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

func (f CloseRoot) Request() (Request, bool) {
	return Request{Issue: f.Issue, By: f.By, Generation: f.Generation, Owners: record.OwnerAbove, Operation: "close request"}, f.By != ""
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
}

func (f CloseRoot) namedIssue() (string, bool) { return f.Issue, true }

func (f CloseRoot) Message() string {
	return "Closed at its architect's request: " + f.Reason
}

type ClaimFailed struct {
	Issue string
	Role  claim.Role

	Claim        claim.Token
	Reason       string
	Death        string
	StartFailure string
	PodEnd       string

	Cause supervise.FailureCause

	Budgets supervise.Budgets
	Limits  supervise.Limits

	OpenedAt time.Time `json:",omitzero"`

	PendingLook *supervise.CheckLook `json:",omitempty"`

	StartRow int64 `json:",omitzero"`

	// RetroOnly says that the fact only ends the open retro the claim works, and the claim's task observation handles the
	// rest of the failure: the claim is in task custody (the daemon's failsAnOpenRetro).
	RetroOnly bool `json:",omitzero"`

	// FailedAt is when the claim failed. It is zero in a fact an earlier release wrote, and for a claim that failed before
	// claims kept the time.
	FailedAt time.Time `json:",omitzero"`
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
		Cause: c.FailureCause, Budgets: c.Budgets, Limits: limits, OpenedAt: openedAt, PendingLook: pendingLook, StartRow: c.LastStartRow, FailedAt: c.FailedAt}
}

// ChildArchitectStopped says that a person or the controller stopped the own architect of a child issue. Such a stop
// leaves the claim queued in the session it kept, until a retry or the next task start of the child starts it again.
type ChildArchitectStopped struct {
	Issue      string
	Claim      claim.Token
	Generation uint64
}

func (f ChildArchitectStopped) namedIssue() (string, bool) { return f.Issue, true }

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
	Issue string
	Role  claim.Role

	Claim  claim.Token
	Launch uint64

	Paced        bool
	CatchUpClaim claim.Token
	CatchUpInput string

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

// StopReached says that a stop of the issue By reaches the issue Issue of this daemon's project.
// Dispatch writes one on every open descendant of a stopped issue, in every project, the stopped
// issue's own included: it cannot know which rows a daemon's own walk reaches. So a daemon can
// take one stop twice, by its walk and by the notice, and a notice can arrive after the issue it
// names was readmitted. settleStopReached refuses such a late notice.
//
// BySeq is the Dispatch sequence of the event on By, in By's own project, never this issue's own
// sequence: the two run in different projects, and this issue's is routinely the higher.
//
// Where Dispatch does not show the stopped issue, By is record.HiddenAncestor and BySeq is Seq.
//
// Seq is this notice's own sequence on Issue, read from the event's envelope. It orders the notice
// against the issue's own events. Zero means unknown, and such a notice applies unconditionally.
type StopReached struct {
	Issue string
	By    string
	Cause record.StopCause
	BySeq int64
	Seq   int64
}

func (f StopReached) namedIssue() (string, bool) { return f.Issue, true }

type DaemonBooted struct {
	Boot int64
}

type IssueLinks struct {
	Seq   int64
	Links []PullRequestLink
}

func (DaemonBooted) namedIssue() (string, bool) { return "", false }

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

	// The outbox sets these for wakes without a timestamp, which cannot fence on WakeAt.
	LegacyRowID      int64  `json:"-"`
	LegacyLeaseToken string `json:"-"`
}

func (f CheckWakeDue) namedIssue() (string, bool) { return f.Issue, true }

func CheckWakeOf(issue string, wake record.CheckWakeDue) CheckWakeDue {
	return CheckWakeDue{Issue: issue, Look: wake.Look, OpenedAt: wake.OpenedAt, WakeAt: wake.WakeAt,
		Reason: wake.Reason, RecheckHold: wake.RecheckHold}
}

type CheckWakeRescheduled struct {
	Issue    string
	OpenedAt time.Time
	Looks    int
	WakeAt   time.Time
}

func (f CheckWakeRescheduled) namedIssue() (string, bool) { return f.Issue, true }

type CheckLookEnded struct {
	Issue    string
	Look     int
	Cause    string
	OpenedAt time.Time
}

func (f CheckLookEnded) namedIssue() (string, bool) { return f.Issue, true }

type CheckBound struct {
	Issue string

	OpenedAt time.Time `json:",omitzero"`
}

func (f CheckBound) namedIssue() (string, bool) { return f.Issue, true }

type RetroReport struct {
	Issue      string
	Claim      claim.Token
	Generation uint64
	Task       string
	PlanRating *record.PlanRating
}

func (f RetroReport) namedIssue() (string, bool) { return f.Issue, true }

type ListenerWake struct {
	Kind    string
	Role    string
	Session string
	Topic   string
	At      time.Time
	Kept    bool

	Report string
}

func (ListenerWake) namedIssue() (string, bool) { return "", false }

func (w ListenerWake) NamesSession() bool {
	return w.Kind == ListenerWakeAgent || w.Kind == ListenerWakeFollowed || w.Kind == ListenerWakeReady
}

const (
	ListenerWakeRole     = "role_message"
	ListenerWakeAgent    = "agent_message"
	ListenerWakeFollowed = "followed_topic"
	// ListenerWakeReady says that messages reach a session again. It wakes nobody.
	ListenerWakeReady = listenerwire.DeliveryReadyKind
)

type KeptNotice struct {
	ID        string
	Exception listenerwire.RoleLaneException
}

func (KeptNotice) namedIssue() (string, bool) { return "", false }

type OlderPluginTask struct {
	Issue string
	Role  claim.Role
	Claim claim.Token
	Run   uint64
}

func (f OlderPluginTask) namedIssue() (string, bool) { return f.Issue, true }

type Handler interface {
	Apply(context.Context, pgx.Tx, Fact) (Result, error)
}

type Result struct {
	Refusal    *Refusal
	Duplicate  bool
	Unspent    bool
	Unnamed    bool
	Defect     *DefectAnswer
	Wait       *record.Run
	WaitEnded  bool
	Started    []claim.Role
	OutdatedBy int64
	Discarded  bool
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

func stoppedSentence(issue, task, reason string) string {
	if strings.HasPrefix(reason, fmt.Sprintf("task %s of %s ", task, issue)) {
		return reason
	}
	return fmt.Sprintf("task %s of %s was stopped: %s", task, issue, reason)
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
	return ApplyFactThen(ctx, pool, source, eventID, fact, nil, handlers...)
}

// ApplyFactThen runs after in the same transaction once the fact's handlers settle.
// The callback starts with its own handler scope if it applies another fact.
func ApplyFactThen(ctx context.Context, pool store.TxPool, source, eventID string, fact Fact,
	after func(context.Context, pgx.Tx) error, handlers ...Handler,
) (Result, error) {
	source, eventID, fact = storetext.Text(source), storetext.Text(eventID), storetext.Strings(fact)
	hooks := testHooks.Load()
	if hooks != nil && hooks.BeforeTransaction != nil {
		if err := hooks.BeforeTransaction(ctx, source, eventID, fact); err != nil {
			return Result{}, err
		}
	}
	joins := pg.CommitScoped(ctx)
	if !joins && !readAlready(ctx) {
		ctx = readFact(ctx, pool, fact, handlers)
	}
	var reread []record.LaunchKey
	for {
		result, err := applyFact(ctx, pool, source, eventID, fact, after, handlers, hooks)
		var needed *ReadsNeeded
		if errors.As(err, &needed) && !joins &&
			!slices.ContainsFunc(needed.Keys, func(key record.LaunchKey) bool { return slices.Contains(reread, key) }) {
			slog.Info("intake: a step of a fact needs a read of an agent the fact skipped while it was starting; its attempt was refused with nothing written, and it runs again once the fact reads those launches",
				"source", source, "event_id", eventID, "launches", needed.Keys)
			ctx = needed.read(ctx, needed.Keys)
			reread = append(reread, needed.Keys...)
			continue
		}
		var pending interface{ SettleProcessStart(context.Context) error }
		if joins || !errors.As(err, &pending) {
			return result, err
		}
		if err := pending.SettleProcessStart(ctx); err != nil {
			return Result{}, err
		}
	}
}

func applyFact(ctx context.Context, pool store.TxPool, source, eventID string, fact Fact,
	after func(context.Context, pgx.Tx) error, handlers []Handler, hooks *TestHooks,
) (Result, error) {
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
	var result Result
	if err := transact(func(ctx context.Context, tx pgx.Tx) error {
		result = Result{}
		if err := checkDispatchIssueReplayHold(ctx, tx); err != nil {
			return err
		}

		if stale, err := staleClaimGeneration(ctx, tx, fact); err != nil {
			return err
		} else if stale != nil {
			result = Result{Refusal: stale}
			return nil
		}
		if _, wake := fact.(ListenerWake); wake {
			discarded, err := discardedCopy(ctx, tx, source, eventID)
			if err != nil {
				return err
			}
			if discarded != 0 {
				result = Result{Discarded: true}
				if err := recordStreamPosition(ctx, tx); err != nil {
					return err
				}
				return endReplay(ctx, func(replay replayClose) (bool, error) {
					return record.NewStore().FollowIntakeDiscard(ctx, tx, replay.project, replay.id, discarded, replay.by, replay.now())
				})
			}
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
		transaction := ctx
		ctx, settle := OpenSettlers(ctx, applying...)
		applied, err := ApplyHandlers(ctx, tx, fact, applying)
		if err != nil {
			return err
		}
		result = applied
		result.OutdatedBy = outdatedBy
		if applied.Unnamed {
			kind := fmt.Sprintf("%T", fact)
			issue, _ := fact.namedIssue()
			pg.OnCommit(ctx, func() {
				slog.Error("intake: the workflow does not name this fact type", "type", kind, "issue", issue, "source", source, "event_id", eventID)
			})
		}
		if err := settle(ctx, tx); err != nil {
			return err
		}
		if hooks != nil && hooks.Applied != nil && apply {
			hooks.Applied(ctx, source, eventID, fact)
		}

		_, report := fact.(CheckReport)
		if firstSeen && ((report && result.Refusal != nil) || result.Unspent) {
			if err := record.NewStore().ForgetProcessed(ctx, tx, source, eventID); err != nil {
				return err
			}
		}
		if err := closeReplayed(ctx, tx, record.IntakeApplied); err != nil {
			return err
		}
		if apply && after != nil {
			return after(transaction, tx)
		}
		return nil
	}); err != nil {
		return Result{}, err
	}
	return result, nil
}

type TestHooks struct {
	BeforeTransaction func(ctx context.Context, source, eventID string, fact Fact) error
	Applied           func(ctx context.Context, source, eventID string, fact Fact)
	Transact          func(ctx context.Context, pool store.TxPool, write func(context.Context, pgx.Tx) error) error
}

var testHooks atomic.Pointer[TestHooks]

func UseTestHooks(hooks TestHooks) (restore func()) {
	if !testing.Testing() {
		panic("intake.UseTestHooks is a test seam")
	}
	previous := testHooks.Swap(&hooks)
	return func() { testHooks.Store(previous) }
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
		result.Unnamed = result.Unnamed || applied.Unnamed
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
	if stop, ok := fact.(StopReached); ok {
		return settleStopReached(ctx, tx, stop)
	}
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

// settleStopReached refuses a stop notice older than the run it would end. A readmission records
// the sequence of the status move that started the issue's newer run (record.Issue.ReadmittedSeq).
// A notice below that sequence was written before that move, so the readmission came after the
// stop and overrides it: the notice applies nothing, and the readmission's sequence is reported as
// OutdatedBy. A notice at a later sequence is a later stop, and it applies.
//
// Only a readmission outdates a notice. A later comment, a title change, or a status move that
// starts no newer run (in_progress to in_review) leaves the stop to apply: no newer run exists for
// it to end, and refusing it would leave the issue running beneath a stopped one. A notice with no
// sequence, or on an issue this daemon does not record, applies as before.
func settleStopReached(ctx context.Context, tx pgx.Tx, stop StopReached) (Fact, bool, int64, error) {
	if stop.Seq == 0 {
		return stop, true, 0, nil
	}
	recorded, err := record.NewStore().Issue(ctx, tx, stop.Issue)
	if err != nil {
		return nil, false, 0, fmt.Errorf("read the record of %s before applying the stop of %s at %d: %w", stop.Issue, stop.By, stop.Seq, err)
	}
	if recorded != nil && recorded.ReadmittedSeq > stop.Seq {
		return nil, false, recorded.ReadmittedSeq, nil
	}
	return stop, true, 0, nil
}

func deliveredInPlace(view DispatchIssue) (Fact, bool, int64, error) {
	if view.Delivered == nil {
		return nil, false, 0, nil
	}
	delivered := *view.Delivered
	delivered.Ancestry, delivered.Reread, delivered.PreparedAgainst = view.Ancestry, view.Reread, view.PreparedAgainst
	delivered.AncestryReads, delivered.AncestryComplete = view.AncestryReads, view.AncestryComplete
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
	if asker == nil || asker.Requester == "" || !OwnStatusEvent(issue, asker.Status) {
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
