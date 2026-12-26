package api

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAHiddenProjectsLensFindingsAndRisksAnswerAsMissing(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{})
	visibleIssue := rig.issue(t, brokerTestProject, "Visible reasoning host", nil)
	privateIssue := rig.issue(t, privateTestProject, "Private reasoning", map[string]any{"spec": "# Private reasoning\n"})
	invoked := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+privateIssue+"/lenses", map[string]any{
		"on": "dispatch://" + privateIssue + "/spec", "kind": graphstore.LensKindPreMortem,
		"findings": []string{"HIDDENFINDINGWORDS"},
	})
	requireTaken(t, "invoke the private project's lens", invoked, http.StatusCreated)
	lens := decodeBody[lensInvoked](t, invoked)
	if len(lens.Findings) != 1 {
		t.Fatalf("lens has %d findings, want 1", len(lens.Findings))
	}
	riskResponse := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+privateIssue+"/risks", map[string]any{
		"lens": lens.Address, "heading": "HIDDENRISKWORDS", "early_warning": "A sign", "prevention": "A guard",
	})
	requireTaken(t, "write the private project's risk", riskResponse, http.StatusCreated)
	risk := decodeBody[riskWritten](t, riskResponse)
	rig.makePrivate(t)
	for _, address := range []string{lens.Address, lens.Findings[0].Address, risk.Address} {
		for _, direction := range []string{"to", "from"} {
			path := "/api/v1/references?" + url.Values{direction: {address}}.Encode()
			response := rig.send(t, scopedToken, http.MethodGet, path, nil)
			requireTaken(t, "read hidden "+address, response, http.StatusNotFound)
			if strings.Contains(response.Body.String(), "HIDDENFINDINGWORDS") || strings.Contains(response.Body.String(), "HIDDENRISKWORDS") {
				t.Errorf("hidden reasoning returned source words: %s", response.Body.String())
			}
		}
	}
	missing := "dispatch://lens/" + uuid.NewString()
	for _, check := range []struct {
		name string
		path func(address string) string
		body func(address string) map[string]any
	}{
		{
			name: "finding under hidden lens",
			path: func(address string) string {
				return "/api/v1/issues/" + visibleIssue + nodePath(strings.TrimPrefix(address, "dispatch://"), "findings")
			},
			body: func(string) map[string]any { return map[string]any{"text": "not written"} },
		},
		{
			name: "risk under hidden lens",
			path: func(string) string { return "/api/v1/issues/" + visibleIssue + "/risks" },
			body: func(address string) map[string]any {
				return map[string]any{
					"lens": address, "heading": "Hidden risk", "early_warning": "Sign", "prevention": "Guard",
				}
			},
		},
	} {
		hidden := rig.send(t, scopedToken, http.MethodPost, check.path(lens.Address), check.body(lens.Address))
		absent := rig.send(t, scopedToken, http.MethodPost, check.path(missing), check.body(missing))
		requireTaken(t, check.name, hidden, http.StatusNotFound)
		if hidden.Code != absent.Code ||
			strings.ReplaceAll(hidden.Body.String(), lens.ID, "<id>") != strings.ReplaceAll(absent.Body.String(), strings.TrimPrefix(missing, "dispatch://lens/"), "<id>") {
			t.Errorf("%s answered %d %s, missing answered %d %s", check.name, hidden.Code, hidden.Body.String(), absent.Code, absent.Body.String())
		}
	}
}

func TestCrossProjectReferenceRequiresBothEndpoints(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{})
	visibleIssue := rig.issue(t, brokerTestProject, "Visible endpoint", nil)
	privateIssue := rig.issue(t, privateTestProject, "Private endpoint", nil)
	requireTaken(t, "cite private issue from visible issue",
		rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+visibleIssue+"/comments", map[string]any{
			"body": "See dispatch://" + privateIssue,
		}), http.StatusCreated)
	requireTaken(t, "cite visible issue from private issue",
		rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+privateIssue+"/comments", map[string]any{
			"body": "Follows dispatch://" + visibleIssue,
		}), http.StatusCreated)

	visibleInPath := "/api/v1/references?" + url.Values{"to": {"dispatch://" + visibleIssue}}.Encode()
	privateInPath := "/api/v1/references?" + url.Values{"to": {"dispatch://" + privateIssue}}.Encode()
	before := rig.send(t, scopedToken, http.MethodGet, visibleInPath, nil)
	requireTaken(t, "read visible references while both projects public", before, http.StatusOK)
	if !strings.Contains(before.Body.String(), privateIssue) {
		t.Fatalf("expected cross-project reference before making %s private: %s", privateTestProject, before.Body.String())
	}

	rig.makePrivate(t)
	afterVisible := rig.send(t, scopedToken, http.MethodGet, visibleInPath, nil)
	requireTaken(t, "read visible references with hidden endpoint", afterVisible, http.StatusOK)
	if strings.Contains(afterVisible.Body.String(), privateIssue) {
		t.Errorf("visible references disclosed hidden endpoint %s: %s", privateIssue, afterVisible.Body.String())
	}
	afterPrivate := rig.send(t, scopedToken, http.MethodGet, privateInPath, nil)
	requireTaken(t, "read hidden endpoint references", afterPrivate, http.StatusNotFound)

	authorized := rig.asPerson(t, http.MethodGet, visibleInPath, nil)
	requireTaken(t, "read visible references as reader seeing both endpoints", authorized, http.StatusOK)
	if !strings.Contains(authorized.Body.String(), privateIssue) {
		t.Errorf("authorized reader lost cross-project reference to %s: %s", privateIssue, authorized.Body.String())
	}
}

func TestVisibleIssueKeepsPriorityAfterHiddenAncestorMutation(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, privateTestProject, "Hidden ancestor", map[string]any{"priority": 2})
	child := rig.issue(t, brokerTestProject, "Visible child", map[string]any{"parent": parent})
	rig.makePrivate(t)
	for _, priority := range []int{1, 3} {
		changed := rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+parent, map[string]any{"priority": priority})
		requireTaken(t, "change the hidden ancestor's priority", changed, http.StatusOK)
		for _, version := range []string{"v1", "v2"} {
			response := rig.send(t, scopedToken, http.MethodGet, "/api/"+version+"/issues/"+child, nil)
			requireTaken(t, "read the visible child", response, http.StatusOK)
			issue := decodeBody[model.Issue](t, response)
			if issue.ResolvedPriority == nil || *issue.ResolvedPriority != priority || issue.PriorityFrom != nil {
				t.Errorf("visible child lost priority %d or disclosed its source: %s", priority, response.Body.String())
			}
		}
	}
}

func TestParkedWorkListsVisibleOriginBehindHiddenIntermediary(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
	const priorityID = "parked-hidden-intermediary"
	requireTaken(t, "create priority",
		rig.asPerson(t, http.MethodPost, "/api/v1/priorities", map[string]any{
			"id": priorityID, "title": "Parked hidden intermediary",
		}), http.StatusCreated)
	root := rig.issue(t, brokerTestProject, "Visible root", map[string]any{
		"advances": []string{priorityID},
	})
	middle := rig.issue(t, privateTestProject, "Hidden intermediary", map[string]any{
		"parent": root,
	})
	leaf := rig.issue(t, brokerTestProject, "Visible parked leaf", map[string]any{
		"parent": middle, "advances": []string{priorityID},
	})
	for _, move := range []struct{ key, status string }{{root, "todo"}, {middle, "todo"}, {leaf, "backlog"}} {
		requireTaken(t, "set "+move.key+" "+move.status,
			rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+move.key, map[string]any{"status": move.status}),
			http.StatusOK)
	}
	ctx := context.Background()
	for _, statement := range []string{
		`update priority_members_fill set done = true`,
		`update priority_members_fields_fill set done = true`,
		`update priority_members_order_fill set done = true`,
		`update issue_resolved_fill set done = true`,
	} {
		if _, err := rig.database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	rig.makePrivate(t)

	outside := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/priorities", nil, unlistedPerson)
	requireTaken(t, "read priorities outside hidden project", outside, http.StatusOK)
	outsideBody := decodeBody[displaymodel.Priorities](t, outside)
	if outsideBody.PriorityWorkParked.Count != 1 || outsideBody.PriorityWorkParked.ByPriority[priorityID] != 1 ||
		len(outsideBody.PriorityWorkParked.Issues) != 1 || outsideBody.PriorityWorkParked.Issues[0].Key != leaf {
		t.Errorf("outside reader parked work = %+v, want count=1 by_priority[%s]=1 issues=[%s]",
			outsideBody.PriorityWorkParked, priorityID, leaf)
	}
	if len(outsideBody.Priorities) != 1 || outsideBody.Priorities[0].Work.ByStatus["todo"] != 1 || outsideBody.Priorities[0].Work.ByStatus["backlog"] != 1 {
		t.Errorf("outside reader priority counts = %+v, want todo=1 backlog=1", outsideBody.Priorities)
	}
	outsideSummary := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/priorities?summary=true", nil, unlistedPerson)
	requireTaken(t, "read priorities summary outside hidden project", outsideSummary, http.StatusOK)
	if got := decodeBody[displaymodel.Priorities](t, outsideSummary).PriorityWorkParked.Count; got != 1 {
		t.Errorf("outside reader summary parked count = %d, want 1", got)
	}

	fullChain := rig.asPerson(t, http.MethodGet, "/api/v1/priorities", nil)
	requireTaken(t, "read priorities as full-chain reader", fullChain, http.StatusOK)
	fullBody := decodeBody[displaymodel.Priorities](t, fullChain)
	if fullBody.PriorityWorkParked.Count != 0 || fullBody.PriorityWorkParked.ByPriority[priorityID] != 0 || len(fullBody.PriorityWorkParked.Issues) != 0 {
		t.Errorf("full-chain reader parked work = %+v, want 0 parked origins", fullBody.PriorityWorkParked)
	}
	if len(fullBody.Priorities) != 1 || fullBody.Priorities[0].Work.ByStatus["todo"] != 2 || fullBody.Priorities[0].Work.ByStatus["backlog"] != 1 {
		t.Errorf("full-chain reader priority counts = %+v, want todo=2 backlog=1", fullBody.Priorities)
	}
	fullSummary := rig.asPerson(t, http.MethodGet, "/api/v1/priorities?summary=true", nil)
	requireTaken(t, "read priorities summary as full-chain reader", fullSummary, http.StatusOK)
	if got := decodeBody[displaymodel.Priorities](t, fullSummary).PriorityWorkParked.Count; got != 0 {
		t.Errorf("full-chain reader summary parked count = %d, want 0", got)
	}
}
