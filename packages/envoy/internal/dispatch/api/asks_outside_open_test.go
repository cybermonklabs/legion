package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestEachListKeepsItsOwnTestOfOpenWhereAnAsksRowAndNodeDisagree(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	seeded := seedAsksAtOdds(t, rig.handler, rig.database, "ODDS")
	plain := createOutsideIssue(t, rig.handler, "ODDS", "A question like any other", "A spec.\n")
	asks := map[string]askAtOdds{
		"closed issue": seeded.closedIssue, "open row": seeded.openRow, "open node": seeded.openNode,
		"plain": {issue: plain, ask: decodeBody[outsideAsk](t, outsideSession("session-asks-at-odds").must(t, rig.handler, http.MethodPost,
			"/api/v2/issues/"+plain.Key+"/asks", map[string]any{"question": "A question like any other?"}, http.StatusCreated))},
	}

	for _, list := range []struct {
		target string
		want   []string
	}{
		{"/api/v1/asks/open?project=ODDS", []string{"plain"}},
		{"/api/v2/asks?project=ODDS&state=open", []string{"plain"}},
		{"/api/v2/asks?project=ODDS&state=answered", []string{"open row"}},
		{"/api/v1/inbox", []string{"plain"}},
		{"/api/v2/me/inbox", []string{"plain"}},
		{"/api/v2/issues/" + seeded.closedIssue.issue.Key + "/asks?state=open", []string{"closed issue"}},
		{"/api/v2/issues/" + seeded.openRow.issue.Key + "/asks?state=open", nil},
		{"/api/v2/issues/" + seeded.openRow.issue.Key + "/asks?state=answered", []string{"open row"}},
		{"/api/v2/issues/" + seeded.openNode.issue.Key + "/asks?state=open", []string{"open node"}},
		{"/api/v2/issues/" + seeded.openNode.issue.Key + "/asks?state=answered", nil},
	} {
		body := outsidePerson("alice").must(t, rig.handler, http.MethodGet, list.target, nil, http.StatusOK).Body.String()
		var listed []string
		for name, at := range asks {
			if strings.Contains(body, at.ask.ID) {
				listed = append(listed, name)
			}
		}
		slices.Sort(listed)
		if !slices.Equal(listed, list.want) {
			t.Errorf("GET %s lists the asks %q, want %q", list.target, listed, list.want)
		}
	}

	type counted struct {
		Key      string `json:"key"`
		OpenAsks int    `json:"open_asks"`
	}
	type page struct {
		Items []counted `json:"items"`
	}
	for _, target := range []string{"/api/v1/issues?project=ODDS", "/api/v2/issues?project=ODDS", "/api/v2/issues?project=ODDS&open_asks=true"} {
		want := map[string]int{"closed issue": 0, "open row": 1, "open node": 0, "plain": 1}
		if strings.HasSuffix(target, "open_asks=true") {
			want = map[string]int{"open row": 1, "plain": 1}
		}
		var issues []counted
		if strings.HasPrefix(target, "/api/v1") {
			issues = outsideRead[[]counted](t, rig.handler, target)
		} else {
			issues = outsideRead[page](t, rig.handler, target).Items
		}
		counts := map[string]int{}
		for _, issue := range issues {
			for name, at := range asks {
				if at.issue.Key == issue.Key {
					counts[name] = issue.OpenAsks
				}
			}
		}
		if outsideJSON(t, counts) != outsideJSON(t, want) {
			t.Errorf("GET %s counts the open asks %v, want %v", target, counts, want)
		}
	}
	outsidePerson("alice").must(t, rig.handler, http.MethodPatch, "/api/v2/issues/"+seeded.openNode.issue.Key, map[string]any{"status": "done"}, http.StatusOK)
	projects := outsideRead[page](t, rig.handler, "/api/v2/projects").Items
	if index := slices.IndexFunc(projects, func(project counted) bool { return project.Key == "ODDS" }); index < 0 || projects[index].OpenAsks != 2 {
		t.Errorf("GET /api/v2/projects answers %+v once the issue of the open node is closed, want the 2 asks whose rows are open", projects)
	}
}
