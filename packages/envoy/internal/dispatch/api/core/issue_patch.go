package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type IssuePatchAnswer = model.IssuePatchAnswer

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
