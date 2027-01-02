//go:build testhooks

package api

import (
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
)

type ControllerFeedPartForTest = controllerFeedPart

type CreatePriorityInputForTest = apiissues.CreatePriorityInputForTest

type IssueStatusWriteInputForTest = apiissues.IssueStatusWriteInputForTest

type PatchIssueV2InputForTest = apiissues.PatchIssueV2Input

type PatchPriorityInputForTest = apiissues.PatchPriorityInputForTest
