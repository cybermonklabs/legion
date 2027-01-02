//go:build testhooks

package apitest

import (
	"context"
	"time"
)

type IssuesTestOptions struct {
	NewIssueLabel            string
	NewIssueSession          string
	ControllerHolders        func(context.Context) (map[string]struct{}, error)
	ControllerFeedHolder     func(context.Context, string) (string, error)
	DuplicateBound           time.Duration
	AdviceBound              time.Duration
	IssueMapWalkLimit        int
	ClaimWalkStatement       string
	ClaimWalkBound           time.Duration
	AfterIssueLoad           func(ctx context.Context, key string)
	IssueCreateScope         bool
	OutageIssueProjects      []string
	ParentStatusRuleProjects []string
}
