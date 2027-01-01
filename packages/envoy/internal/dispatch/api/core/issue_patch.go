package core

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/issues"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type UpdateIssueInput struct {
	issues.Patch
	Title         *string               `json:"title"`
	FoldedInto    *string               `json:"folded_into,omitempty"`
	FoldReason    *string               `json:"fold_reason,omitempty"`
	Rank          *RankInput            `json:"rank"`
	Labels        *[]string             `json:"labels"`
	Priority      json.RawMessage       `json:"priority"`
	Route         *string               `json:"route"`
	ExternalLinks *[]model.ExternalLink `json:"external_links"`
	Assignee      json.RawMessage       `json:"assignee"`
	Parent        json.RawMessage       `json:"parent"`
	Needs         json.RawMessage       `json:"needs"`
	BlockedBy     json.RawMessage       `json:"blocked_by"`
	Waits         IssueWaitsInput       `json:"-" dispatch:"private"`
	NeedsAdd      *[]string             `json:"needs_add"`
	NeedsRemove   *[]string             `json:"needs_remove"`
	// may change at most one relation (RefuseAdvancesRevision).
	Advances         *[]string       `json:"advances"`
	AdvancesRevision *int64          `json:"advances_revision"`
	Components       json.RawMessage `json:"components"`
	Repo             json.RawMessage `json:"repo"`
	DueDate          json.RawMessage `json:"due_date"`
	Actor            *model.Actor    `json:"actor"`
	// while a child of another project is open (RefuseOpenForeignChildren). The Legion daemon's
	RefuseOpenForeignChildren bool `json:"refuse_open_foreign_children"`
}

type IssuePatchAnswer struct {
	model.Issue
	NeedsChange      *IssueNeedsChange `json:"needs_change,omitempty"`
	AdmissionChecked bool              `json:"admission_checked,omitempty"`
}

type IssueAdmissionRecovery struct {
	Reply    string  `json:"admission_reply"`
	Issue    string  `json:"admission_issue"`
	Project  string  `json:"admission_project"`
	Revision int     `json:"admission_revision"`
	EventIDs []int64 `json:"event_ids"`
}

type IssueWriteCall struct {
	Writer         IssueWriter                            `json:"-" dispatch:"private"`
	Key            string                                 `json:"-" dispatch:"private"`
	Fields         UpdateIssueInput                       `json:"-" dispatch:"private"`
	Gates          []IssueDesignGate                      `json:"-" dispatch:"private"`
	GatesOpen      *GatesOpen                             `json:"-" dispatch:"private"`
	CloseRead      *CloseCheckRead                        `json:"-" dispatch:"private"`
	Outliving      context.Context                        `json:"-" dispatch:"private"`
	AdviceRoute    string                                 `json:"-" dispatch:"private"`
	Comment        *IssueComment                          `json:"-" dispatch:"private"`
	Step           *IssueWriteCallStep                    `json:"-" dispatch:"private"`
	OutageEnd      *OutageEndWrite                        `json:"-" dispatch:"private"`
	Close          *IssueCloseRequest                     `json:"-" dispatch:"private"`
	WriteID        string                                 `json:"-" dispatch:"private"`
	RankVisibility []byte                                 `json:"-" dispatch:"private"`
	Admission      RecoveryHandle[IssueAdmissionRecovery] `json:"-" dispatch:"private"`
	FirstRead      *FirstIssueRead                        `json:"-" dispatch:"private"`
}

type IssueWriteCallStep struct {
	Named  string                                                                 `json:"-" dispatch:"private"`
	Fence  *IssueWriteFence                                                       `json:"-" dispatch:"private"`
	Claim  *RequestKeyClaim                                                       `json:"-" dispatch:"private"`
	Point  StatusChangePoint                                                      `json:"-" dispatch:"private"`
	Leaves func(ctx context.Context, q Queryer, before model.Issue) (bool, error) `json:"-" dispatch:"private"`
	Moved  func(before model.Issue) StatusChangeMove                              `json:"-" dispatch:"private"`
}

type IssueWriteFence struct {
	sequence int64
	Own      map[int64]bool `json:"-" dispatch:"private"`
}

// refuseForeignEvents is the fence of one step, which holds the named issue's owner lock: 409
func (fence *IssueWriteFence) RefuseForeignEvents(ctx context.Context, q Queryer, named string) error {
	rows, err := q.Query(ctx, `select id from events where issue_key = $1 and seq > $2 order by id`, named, fence.sequence)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if !fence.Own[id] {
			return ErrIssueChanged()
		}
	}
	return nil
}

func ErrIssueChanged() error {
	return Errorf(apicode.IssueChanged, "issue changed since the hand-over read")
}

type IssueWriteRead struct {
	ChangesBlockers               bool             `json:"-" dispatch:"private"`
	Waits                         IssueWaitsInput  `json:"-" dispatch:"private"`
	BlockerAdds, BlockerRemoves   []string         `json:"-" dispatch:"private"`
	Advances                      []string         `json:"-" dispatch:"private"`
	AdvancesProvided              bool             `json:"-" dispatch:"private"`
	AdvancesRevisionProvided      bool             `json:"-" dispatch:"private"`
	Status                        string           `json:"-" dispatch:"private"`
	Labels, LabelsAdd             []string         `json:"-" dispatch:"private"`
	Priority                      *int             `json:"-" dispatch:"private"`
	PriorityProvided              bool             `json:"-" dispatch:"private"`
	Assignee                      *string          `json:"-" dispatch:"private"`
	AssigneeProvided              bool             `json:"-" dispatch:"private"`
	Parent                        *string          `json:"-" dispatch:"private"`
	ParentNamed, ParentProvided   bool             `json:"-" dispatch:"private"`
	Components                    *ComponentsInput `json:"-" dispatch:"private"`
	ComponentsProvided            bool             `json:"-" dispatch:"private"`
	Repo, DueDate                 *string          `json:"-" dispatch:"private"`
	RepoProvided, DueDateProvided bool             `json:"-" dispatch:"private"`
	ParentKey                     string           `json:"-" dispatch:"private"`
	ParentAbsent                  bool             `json:"-" dispatch:"private"`
	Targets                       IssueWaitsInput  `json:"-" dispatch:"private"`
	Closes                        bool             `json:"-" dispatch:"private"`
	Fold                          *IssueFold       `json:"-" dispatch:"private"`
}

func (read IssueWriteRead) P0() P0Write {
	write := P0Write{Priority: read.Priority, NamesPriority: read.PriorityProvided, Parent: read.Parent, NamesParent: read.ParentProvided}
	if read.ParentAbsent {
		write.Parent = nil
	}
	return write
}

func (read IssueWriteRead) OrdinaryClose() bool {
	return read.Closes && read.Fold == nil
}

func (read IssueWriteRead) WritesGraph(input UpdateIssueInput) bool {
	return read.Waits.Provided || read.ChangesBlockers || read.ParentProvided || read.PriorityProvided || input.RefuseOpenForeignChildren
}

func (read IssueWriteRead) SetsTreeFields() bool {
	return read.AdvancesProvided || read.ComponentsProvided || read.RepoProvided
}

func (read IssueWriteRead) DropsLegion(input UpdateIssueInput) bool {
	return input.Labels != nil && !CarriesLegion(read.Labels)
}

// CloseSampleAge is how old GitHub's answer about an exact branch may be when a close holds its last
// lock, and how long a close goes on without a free connection of the pool.
const CloseSampleAge = 2 * time.Second

// CloseConnectionRetryDelay is the pause of a close between two tries that find no free connection.
const CloseConnectionRetryDelay = 100 * time.Millisecond

// ErrCloseBranchesOld reports that the close must ask GitHub again (OpenWhileBranchesAreFresh).
var ErrCloseBranchesOld = errors.New("the close waited until its read of an exact branch was too old")

// OpenWhileBranchesAreFresh opens the transaction of a close, which waits for its locks as long as any
// write does. GitHub's answer about its branches must be fresh once it holds the last one: an older
// answer gives the locks back, and the next try asks GitHub again before it stands at its place in the
// queue. A write that a schema install repeats takes GitHub's answer from the first try, so its age
// counts from there.
func (s *Server) OpenWhileBranchesAreFresh(
	ctx context.Context, confirmed time.Time, open func(ctx context.Context, tx pgx.Tx) error,
) (pgx.Tx, error) {
	left := CloseSampleAge - s.Clock().Now().Sub(confirmed)
	if left <= 0 {
		return nil, ErrCloseBranchesOld
	}
	fresh, stop := s.Clock().WithTimeout(ctx, left)
	defer stop()
	tx, err := s.BeginInTurnAt(store.WithAcquireBound(ctx, fresh), pgx.ReadCommitted, func(ctx context.Context, tx pgx.Tx) error {
		if err := open(ctx, tx); err != nil {
			return err
		}
		if fresh.Err() != nil {
			return ErrCloseBranchesOld
		}
		return nil
	})
	if err != nil && ctx.Err() == nil && fresh.Err() != nil && errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, store.ErrAcquireWait) {
		return nil, ErrCloseBranchesOld
	}
	return tx, err
}
