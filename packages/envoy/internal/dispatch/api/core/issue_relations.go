package core

import "github.com/sjawhar/envoy/internal/dispatch/api/issueinput"

const (
	BlockedByMember         = issueinput.BlockedByMember
	needsMember             = issueinput.NeedsMember
	waitedIssueNotFoundText = issueinput.WaitedIssueNotFoundText
)

type (
	IssueWaitsInput  = issueinput.IssueWaitsInput
	UpdateIssueInput = issueinput.UpdateIssueInput
)
