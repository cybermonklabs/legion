package checkkit

import (
	"context"
	"errors"
	"fmt"

	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"

	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var ErrCloseChecksUnconfirmed = fmt.Errorf("a fact of a close check could not be read or stored: %w", core.ErrStaleCloseChecks)

// CloseChecksChanged refuses the close of key whose last attempt ended in stale.
func CloseChecksChanged(key string, stale error) error {
	if errors.Is(stale, ErrCloseChecksUnconfirmed) {
		return core.Errorf(apicode.IssueChecksChanged, "%s cannot be done yet: Dispatch could not confirm its Verification check answers against stored state. Retry the close.", key)
	}
	return core.Errorf(apicode.IssueChecksChanged, "%s cannot be done yet: the inputs to its Verification checks changed while Dispatch read them. Retry the close.", key)
}

func CloseBasisChanged(key string) error {
	return core.Errorf(apicode.IssueCloseBasisChanged,
		"%s cannot be closed in the same write that changes the pull requests its checks are compared with; save the links, repository or parent first, then retry the close", key)
}

type CloseCheckRead struct {
	Inputs       core.CloseCheckInputs                               `json:"-" dispatch:"private"`
	Edit         *delivery.CloseBasisEdit                            `json:"-" dispatch:"private"`
	BasisRefused bool                                                `json:"-" dispatch:"private"`
	Verified     bool                                                `json:"-" dispatch:"private"`
	Refusal      error                                               `json:"-" dispatch:"private"`
	Deploys      core.CloseDeployReads                               `json:"-" dispatch:"private"`
	Branches     map[delivery.CloseBranchQuery]delivery.BranchAnswer `json:"-" dispatch:"private"`
	Containing   map[[2]string][]workflowstore.ContainingMerge       `json:"-" dispatch:"private"`
	Schema       pmdoc.Schema                                        `json:"-" dispatch:"private"`
	Copies       closeCopies                                         `json:"-" dispatch:"private"`
	Run          *CloseRun                                           `json:"-" dispatch:"private"`
	Authorize    core.CloseAuthority                                 `json:"-" dispatch:"private"`
}

// Refused is the refusal that the read itself ended in, or nil.
func (read *CloseCheckRead) Refused() error { return read.Refusal }

// CloseCheckReadOf is the read that a write call holds, or nil for a call that holds none.
func CloseCheckReadOf(held core.CloseRead) *CloseCheckRead {
	read, _ := held.(*CloseCheckRead)
	return read
}

func (read *CloseCheckRead) AuthorizeWholeReads(ctx context.Context, request *closeRequest) error {
	if len(request.pendingWholeReads()) == 0 {
		return nil
	}
	return read.Authorize(ctx)
}

type CloseRun struct {
	Live      *liveFacts                `json:"-" dispatch:"private"`
	Blocks    []displaymodel.CheckBlock `json:"-" dispatch:"private"`
	Answers   map[string]string         `json:"-" dispatch:"private"`
	Reasons   map[string]string         `json:"-" dispatch:"private"`
	Failures  []string                  `json:"-" dispatch:"private"`
	Requested CloseRequested            `json:"-" dispatch:"private"`
	Words     CheckWordsMemo            `json:"-" dispatch:"private"`
	Discovers bool                      `json:"-" dispatch:"private"`
	Keys      CloseKeySet               `json:"-" dispatch:"private"`
	Commits   []string                  `json:"-" dispatch:"private"`
}

type CloseRequested struct {
	Heads      map[[2]string][]delivery.AttributedHead             `json:"-" dispatch:"private"`
	Predicates map[[2]string]PredicateAnswer                       `json:"-" dispatch:"private"`
	Branches   map[delivery.CloseBranchQuery]delivery.BranchAnswer `json:"-" dispatch:"private"`
}

func (run *CloseRun) Queries(edit *delivery.CloseBasisEdit, copies closeCopies) delivery.CloseFactQueries {
	queries := run.Keys.queries(edit)
	queries.Commits, queries.Depth = run.Commits, mergeLandings
	for key, read := range copies.Holds {
		if read.Answer == delivery.Holds {
			queries.Held = append(queries.Held, delivery.CloseHoldQuery{Repo: key[0], Commit: key[1], Merge: key[2]})
		}
	}
	return queries
}

func (read *CloseCheckRead) RefuseBasis(ctx context.Context, q core.Queryer, key string, moves bool, err error) error {
	if errors.Is(err, refs.ErrIssueRepoTooDeep) && read.Edit != nil && read.Edit.Parent != nil {
		var refusal *apicode.Refused
		parentErr := RefuseParentTooDeep(ctx, q, key, *read.Edit.Parent)
		if errors.As(parentErr, &refusal) && refusal.Code == apicode.ParentTooDeep {
			read.BasisRefused, read.Refusal = true, parentErr
			return nil
		}
		if parentErr != nil {
			return parentErr
		}
	}
	if err != nil {
		return err
	}
	if moves {
		read.BasisRefused, read.Refusal = true, CloseBasisChanged(key)
	}
	return nil
}

func CloseCopiesOf(reader *ComparisonReader) closeCopies {
	copies := closeCopies{
		Holds:      maps.Clone(reader.holdAnswers),
		Defaults:   maps.Clone(reader.defaults),
		Deploys:    make(map[string]CurrentDeploysAnswer, len(reader.Deploys)),
		Exact:      maps.Clone(reader.ExactCommits),
		Containing: maps.Clone(reader.ContainingMerges),
	}
	maps.Copy(copies.Deploys, reader.Deploys)
	return copies
}

const closePreRunStatements = mergeLandings + 2

func (s *Server) ClosePreRunLimit() int {
	if s.ClosePreRunBound > 0 {
		return s.ClosePreRunBound
	}
	return closePreRunStatements
}

type StoredDecision struct {
	Answers  map[string]string `json:"-" dispatch:"private"`
	Reasons  map[string]string `json:"-" dispatch:"private"`
	Failures []string          `json:"-" dispatch:"private"`
	Wanted   CloseKeySet       `json:"-" dispatch:"private"`
	Misses   CloseMisses       `json:"-" dispatch:"private"`
	Unstored bool              `json:"-" dispatch:"private"`
}

func (d StoredDecision) Agrees(answers map[string]string) bool {
	return !d.Misses.Any() && maps.Equal(d.Answers, answers)
}

func (d StoredDecision) DecidesAs(answers, reasons map[string]string) bool {
	return !d.Misses.Any() && maps.Equal(d.Answers, answers) && maps.Equal(d.Reasons, reasons)
}

func (d StoredDecision) Unread(answers map[string]string) bool {
	if d.Misses.Any() || d.Unstored {
		return d.Unstored
	}
	failed := false
	for check, answer := range d.Answers {
		if answer == answers[check] {
			continue
		}
		if d.Reasons[check] != model.PassStandsReasonReadFailed {
			return false
		}
		failed = true
	}
	return failed
}

func (d StoredDecision) Stale(answers map[string]string) error {
	if d.Unread(answers) {
		return ErrCloseChecksUnconfirmed
	}
	return core.ErrStaleCloseChecks
}

func (d StoredDecision) PlacesAFailureBeyond(read []string) bool {
	return slices.ContainsFunc(d.Failures, func(failure string) bool { return !slices.Contains(read, failure) })
}

func (d StoredDecision) Passes() bool {
	for _, answer := range d.Answers {
		if answer != model.PassStandsYes {
			return false
		}
	}
	return true
}

func ConfirmContainingMerges(ctx context.Context, q core.Queryer, read map[[2]string][]workflowstore.ContainingMerge) error {
	for key, before := range read {
		now, err := ChildContainingMerges(ctx, q, key[0], key[1])
		if err != nil {
			return err
		}
		if !slices.EqualFunc(before, now, func(a, b workflowstore.ContainingMerge) bool {
			return a.Pull == b.Pull && a.Head == b.Head && a.Finalized == b.Finalized && slices.Equal(a.Inputs, b.Inputs)
		}) {
			return core.ErrStaleCloseChecks
		}
	}
	return nil
}

func NameCheckAnswer(block, answer, reason string) string {
	if reason == "" {
		return block + " (" + answer + ")"
	}
	return block + " (" + answer + ", " + reason + ")"
}

func ListCheckAnswers(named []string) string {
	const most = 10
	listed := strings.Join(named[:min(len(named), most)], ", ")
	if len(named) > most {
		listed += fmt.Sprintf(", and %d more", len(named)-most)
	}
	return listed
}

type CloseWindowCounts struct {
	Confirmed     map[string]int `json:"-" dispatch:"private"`
	stale         map[string]int
	Refusal       error `json:"-" dispatch:"private"`
	last          map[string]error
	tried, shared int
}

func NewCloseWindowCounts() *CloseWindowCounts {
	return &CloseWindowCounts{Confirmed: map[string]int{}, stale: map[string]int{}, last: map[string]error{}}
}

func (s *Server) CloseWindows(ctx context.Context, keys []string, reads map[string]*CloseCheckRead, windows int, counts *CloseWindowCounts,
	attempt func(ctx context.Context, key string, read *CloseCheckRead) error) error {
	due := func(key string) bool {
		at := counts.Confirmed[key]
		return at == 0 || at < counts.shared
	}
	ctx = WithCloseRequest(ctx)
	request := CloseSharedOf(ctx)
	for slices.ContainsFunc(keys, due) {
		for _, key := range keys {
			if !due(key) {
				continue
			}
			if counts.stale[key] == windows {
				if counts.Refusal != nil {
					return counts.Refusal
				}
				return CloseChecksChanged(key, counts.last[key])
			}
			counts.tried++
			request.storedShared = false
			err := attempt(ctx, key, reads[key])
			if request.storedShared {
				counts.shared = counts.tried
			}
			switch {
			case errors.Is(err, core.ErrStaleCloseChecks):
				if refused := core.FenceRefusal(ctx); refused != nil {
					return refused
				}
				request.AnswersOf(key).StartAttempt()
				if read := reads[key]; counts.Refusal != nil && read != nil && read.Refusal != nil {
					counts.Refusal = read.Refusal
				}
				reads[key], counts.Confirmed[key] = nil, 0
				counts.stale[key]++
				counts.last[key] = err
			case err != nil:
				return err
			default:
				counts.Confirmed[key] = counts.tried
			}
		}
	}
	return nil
}
