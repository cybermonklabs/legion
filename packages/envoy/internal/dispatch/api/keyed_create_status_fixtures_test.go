//go:build testhooks

package api

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
)

func statusCreateProofFixtures() []createProofFixture {
	request := func(rig statusChangeRig, key string, body map[string]any) (*routeTour, tourRequest) {
		return &routeTour{handler: rig.handler, database: rig.database, served: rig.served}, tourRequest{
			Path: map[string]string{"key": key}, Body: body, As: tourPerson("alice"),
		}
	}
	var fixtures []createProofFixture
	for _, endpoint := range []struct {
		route  string
		marked bool
	}{
		{route: "PATCH /api/v1/issues/{key}"},
		{route: "PATCH /api/v2/issues/{key}"},
		{route: "POST /api/v1/issues/{key}/status-change"},
		{route: "POST /api/v1/issues/{key}/status-writes", marked: true},
		{route: "POST /api/v2/issues/{key}/status-writes", marked: true},
	} {
		primary := []string{"comments"}
		if endpoint.marked {
			primary = append(primary, "event_write_ids")
		}
		fixtures = append(fixtures, createProofFixture{
			Route:   endpoint.route,
			Variant: "reopen-closed-parent-comment",
			Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
				rig := newStatusChangeRig(t, true)
				parent := rig.file(t, "Parent reopened with its child", "in_progress", "")
				child := rig.file(t, "Closed child reopened under its closed parent", "done", parent)
				setIssueStatus(t, rig.handler, parent, "done")
				body := map[string]any{"status": "todo"}
				if endpoint.marked {
					body["expected_sequence"] = issueLastSeq(t, rig.database, child)
					body["write_id"] = uuid.NewString()
				}
				return request(rig, child, body)
			},
			Status:       http.StatusOK,
			Primary:      primary,
			AckRowFields: []string{"issue_key"},
			Source:       "parent_status_reopen_authority_test.go: TestAPersonCanReopenAClosedChildAndItsParent; status_change_test.go: newStatusChangeRig; issue_patch.go: writeIssueAttempt; parent_status_rule.go: queueReopenAboveEvents; route_api_v2_issues_{key}_status-writes+post.go: createIssueStatusWrite/queueWriteID (both mounts)",
		})
	}
	for _, route := range []string{
		"PATCH /api/v2/issues/{key}",
		"POST /api/v1/issues/{key}/status-change",
	} {
		for _, variant := range []struct {
			name         string
			parentStatus string
			childStatus  string
			status       string
			option       string
			source       string
		}{
			{
				name: "cascade-into-work-comments-and-summary", parentStatus: "backlog", childStatus: "backlog",
				status: "todo", option: optionIncludeChildren,
				source: "status_change_test.go: TestARepeatOfAStatusChangeAnswersTheIssuesItsStepsRead; status_change.go: statusChangeRead.steps (named issue first), statusChangeRun.call/finish",
			},
			{
				name: "cascade-close-comments-and-summary", parentStatus: "in_progress", childStatus: "todo",
				status: "done", option: optionIncludeChildren,
				source: "status_change_test.go: TestIncludeChildrenMovesTheOpenIssuesUnderIt; status_change.go: statusChangeRead.steps (descendants first), statusChangeRun.call/finish",
			},
			{
				name: "unlink-child-comment-and-summary", parentStatus: "in_progress", childStatus: "todo",
				status: "done", option: optionUnlinkChildren,
				source: "status_change_test.go: TestUnlinkChildrenMakesEachARoot; status_change.go: statusChangeRead.steps, statusChangeRun.call/finish",
			},
		} {
			fixtures = append(fixtures, createProofFixture{
				Route:   route,
				Variant: variant.name,
				Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
					rig := newStatusChangeRig(t, true)
					parent := rig.file(t, "Parent changed with its open child", variant.parentStatus, "")
					rig.file(t, "Open child changed with its parent", variant.childStatus, parent)
					return request(rig, parent, map[string]any{"status": variant.status, variant.option: true})
				},
				Status:       http.StatusOK,
				Primary:      []string{"comments"},
				AckRowFields: []string{"issue_key"},
				Source:       variant.source + "; v2_issues.go: patchIssueV2/statusChangeInput",
			})
		}
	}
	return fixtures
}
