//go:build testhooks

package api

type ControllerFeedPartForTest = controllerFeedPart

type CreatePriorityInputForTest = createPriorityInput

type IssueStatusWriteInputForTest = issueStatusWriteInput

type PatchIssueV2InputForTest = patchIssueV2Input

type PatchPriorityInputForTest = patchPriorityInput

var ServerMoveThreadReadInForTest = (*server).moveThreadReadIn
