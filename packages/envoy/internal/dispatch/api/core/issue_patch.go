package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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
