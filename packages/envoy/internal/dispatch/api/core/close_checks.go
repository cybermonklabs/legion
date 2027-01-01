package core

import (
	"errors"

	"iter"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var ErrStaleCloseChecks = errors.New("close check inputs changed")

type CloseCheckHead struct {
	Repo, PullRepo, Sha, Branch, LinkedRepo string `json:"-" dispatch:"private"`
	Base, Merge                             string `json:"-" dispatch:"private"`
	Number, Rank, Attribution               int    `json:"-" dispatch:"private"`
	Open, MergedTimeKnown                   bool   `json:"-" dispatch:"private"`
	MergedAt                                int64  `json:"-" dispatch:"private"`
}

type CloseCheckBasis struct {
	Merged bool             `json:"-" dispatch:"private"`
	Repo   string           `json:"-" dispatch:"private"`
	Heads  []CloseCheckHead `json:"-" dispatch:"private"`
}

func (a CloseCheckBasis) Equal(b CloseCheckBasis) bool {
	return a.Merged == b.Merged && a.Repo == b.Repo && slices.Equal(a.Heads, b.Heads)
}

// CloseCheckDelivery is the merge of the pull request of a task of the issue's workflow, with the pull
// request and base branch it merged through. It is selected as workflowstore.ExpectedTaskCloseMerge selects
// it, so the task's delivery need not be proved yet: only a verified close records that a report is in the merge.
type CloseCheckDelivery struct {
	Repository, Branch, Merge string `json:"-" dispatch:"private"`
	Pull                      int    `json:"-" dispatch:"private"`
}

type CloseCheckInputs struct {
	Basis CloseCheckBasis `json:"-" dispatch:"private"`
	// Deliveries are the merges of the pull requests of the issue's workflow tasks. An ordinary close reads
	// them only when no merged pull request is attributed to the issue, and then judges the issue's
	// after_merge and default_branch checks at them.
	Deliveries           []CloseCheckDelivery `json:"-" dispatch:"private"`
	Artifact, Version    string               `json:"-" dispatch:"private"`
	Update               string               `json:"-" dispatch:"private"`
	Results, Retractions []string             `json:"-" dispatch:"private"`
	Supersessions        []string             `json:"-" dispatch:"private"`
	ApprovedVersion      int                  `json:"-" dispatch:"private"`
	ApprovalRequired     bool                 `json:"-" dispatch:"private"`
}

func (a CloseCheckInputs) Equal(b CloseCheckInputs) bool {
	return a.ApprovedVersion == b.ApprovedVersion && a.ApprovalRequired == b.ApprovalRequired && a.EqualBesideApproval(b)
}

func (a CloseCheckInputs) EqualBesideApproval(b CloseCheckInputs) bool {
	return a.Basis.Equal(b.Basis) && slices.Equal(a.Deliveries, b.Deliveries) && a.Artifact == b.Artifact &&
		a.Version == b.Version && a.Update == b.Update &&
		slices.Equal(a.Results, b.Results) && slices.Equal(a.Retractions, b.Retractions) &&
		slices.Equal(a.Supersessions, b.Supersessions)
}

type CloseBasisEdit struct {
	Repo, Parent           *string   `json:"-" dispatch:"private"`
	NamesRepo, NamesParent bool      `json:"-" dispatch:"private"`
	Links                  *[]string `json:"-" dispatch:"private"`
}

type CloseCheckRead struct {
	Inputs       CloseCheckInputs      `json:"-" dispatch:"private"`
	Edit         *CloseBasisEdit       `json:"-" dispatch:"private"`
	BasisRefused bool                  `json:"-" dispatch:"private"`
	Comparisons  CloseCheckComparisons `json:"-" dispatch:"private"`
	Refusal      error                 `json:"-" dispatch:"private"`
	Schema       pmdoc.Schema          `json:"-" dispatch:"private"`
	Facts        *GitHubFacts          `json:"-" dispatch:"private"`
}

type CloseCheckComparisons struct {
	UsedAnswers `dispatch:"private"`
	Deploys     CloseDeployReads `json:"-" dispatch:"private"`
}

// ContainingRead is one read of the protected merges of an issue's parent that carry the issue's
// work in Repository: Crossed is whether the read took them by GitHub's ids alone, as a read that
// crosses names does, so the close reads them again the same way.
type ContainingRead struct {
	Issue      string `json:"-" dispatch:"private"`
	Repository string `json:"-" dispatch:"private"`
	Crossed    bool   `json:"-" dispatch:"private"`
}

func (change StatusChange) ClosingSteps(named string, steps []StatusChangeStep) iter.Seq2[string, *CloseBasisEdit] {
	return func(yield func(string, *CloseBasisEdit) bool) {
		for _, step := range steps {
			if !step.Closes() {
				continue
			}
			var edit *CloseBasisEdit
			if step.Key == named {
				edit = change.CloseEdit
			}
			if !yield(step.Key, edit) {
				return
			}
		}
	}
}
