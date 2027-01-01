package core

import (
	"time"
)

type IssuesDeps struct {
	NewIssueLabel                string
	NewIssueSession              string
	IssueCreateScope             bool
	AllowOmittedArchitectSession bool
	OutageIssueProjects          []string
	IssueStreamBound             time.Duration
	ParentStatusRule             ParentStatusRule
}
