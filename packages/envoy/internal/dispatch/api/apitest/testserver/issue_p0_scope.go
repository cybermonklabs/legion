//go:build testhooks

package testserver

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func (rig *LegionStatusRig) PersonIssue(t *testing.T, fields map[string]any) model.Issue {
	t.Helper()
	body := map[string]any{"project": apitest.BrokerTestProject, "title": rig.Title(), "force": true}
	maps.Copy(body, fields)
	created := rig.AsPerson(t, http.MethodPost, "/api/v2/issues", body)
	if created.Code != http.StatusCreated {
		t.Fatalf("make an issue %v as a person: status=%d body=%s", fields, created.Code, created.Body.String())
	}
	return apitest.DecodeBody[model.Issue](t, created)
}

func RequireNoIssueTitled(t *testing.T, rig *BrokerTokenRig, title string) {
	t.Helper()
	AwaitBackgroundWrites(t, rig.Served)
	if made := apitest.CountRows(t, rig.Database, `select count(*) from issues where title = $1`, title); made != 0 {
		t.Errorf("the refused create left %d issues titled %q, want none", made, title)
	}
	if checks := apitest.CountRows(t, rig.Database, `select count(*) from near_copy_checks where title = $1`, title); checks != 0 {
		t.Errorf("the refused create left %d near_copy_checks rows titled %q, want none", checks, title)
	}
}

func (rig *LegionStatusRig) requireP0Answer(t *testing.T, credential apitest.P0Credential, key string, before apitest.P0IssueState, response *httptest.ResponseRecorder) {
	t.Helper()
	switch credential.P0 {
	case apitest.P0RefusedFirst:
		apitest.RequireRefused(t, response, http.StatusForbidden, credential.Code)
		apitest.RequireP0IssueKept(t, rig.Database, key, before)
	case apitest.P0Refused:
		apitest.RequireP0Refusal(t, response)
		apitest.RequireP0IssueKept(t, rig.Database, key, before)
	case apitest.P0Written:
		if response.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s, want 200: the credential holds p0", response.Code, response.Body.String())
		}
		if after := apitest.ReadP0Issue(t, rig.Database, key); !apitest.IsP0(after.Priority) {
			t.Errorf("%s after the write of priority 0: %s, want priority 0", key, after)
		}
	}
}

type p0IssueWrite struct {
	From []*int
	Send func(t *testing.T, rig *LegionStatusRig, credential apitest.P0Credential, from *int)
}

func p0Create(prefix string) p0IssueWrite {
	return p0IssueWrite{From: []*int{nil}, Send: func(t *testing.T, rig *LegionStatusRig, credential apitest.P0Credential, _ *int) {
		t.Helper()
		title := rig.Title()
		response := credential.Send(t, http.MethodPost, prefix+"/issues", map[string]any{
			"project": apitest.BrokerTestProject, "title": title, "priority": 0, "force": true,
		})
		switch credential.P0 {
		case apitest.P0RefusedFirst:
			apitest.RequireRefused(t, response, http.StatusForbidden, credential.Code)
			RequireNoIssueTitled(t, rig.BrokerTokenRig, title)
		case apitest.P0Refused:
			apitest.RequireP0Refusal(t, response)
			RequireNoIssueTitled(t, rig.BrokerTokenRig, title)
		case apitest.P0Written:
			if response.Code != http.StatusCreated {
				t.Fatalf("status=%d body=%s, want 201: the credential holds p0", response.Code, response.Body.String())
			}
			key := apitest.DecodeBody[model.Issue](t, response).Key
			if made := apitest.ReadP0Issue(t, rig.Database, key); !apitest.IsP0(made.Priority) {
				t.Errorf("%s as the create made it: %s, want priority 0", key, made)
			}
		}
	}}
}

func p0Patch(prefix string) p0IssueWrite {
	return p0IssueWrite{From: []*int{nil, new(2)}, Send: func(t *testing.T, rig *LegionStatusRig, credential apitest.P0Credential, from *int) {
		t.Helper()
		fields := map[string]any{}
		if from != nil {
			fields["priority"] = *from
		}
		key := rig.PersonIssue(t, fields).Key
		before := apitest.ReadP0Issue(t, rig.Database, key)
		response := credential.Send(t, http.MethodPatch, prefix+"/issues/"+key, map[string]any{"priority": 0})
		rig.requireP0Answer(t, credential, key, before, response)
	}}
}

var P0IssueWrites = map[string]p0IssueWrite{
	"POST /api/v1/issues":        p0Create("/api/v1"),
	"PATCH /api/v1/issues/{key}": p0Patch("/api/v1"),
	"POST /api/v2/issues":        p0Create("/api/v2"),
	"PATCH /api/v2/issues/{key}": p0Patch("/api/v2"),
}
