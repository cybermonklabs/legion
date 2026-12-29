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
		stores := map[string]int{"comments": 1}
		if endpoint.marked {
			stores["event_write_ids"] = 1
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
			Status: http.StatusOK,
			Stores: stores,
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
		}{
			{
				name: "cascade-into-work-comments-and-summary", parentStatus: "backlog", childStatus: "backlog",
				status: "todo", option: optionIncludeChildren,
			},
			{
				name: "cascade-close-comments-and-summary", parentStatus: "in_progress", childStatus: "todo",
				status: "done", option: optionIncludeChildren,
			},
			{
				name: "unlink-child-comment-and-summary", parentStatus: "in_progress", childStatus: "todo",
				status: "done", option: optionUnlinkChildren,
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
				Status: http.StatusOK,
				Stores: map[string]int{"comments": 2},
			})
		}
	}
	return fixtures
}
