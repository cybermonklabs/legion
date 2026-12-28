package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// TestAnIssueListAnswersTheRankRevisionOfEachIssueItsReaderSees reads every form of the list as a member of the private
// project, as a member off it and as a limited member. The hidden issue's revision is a number that nothing else holds.
func TestAnIssueListAnswersTheRankRevisionOfEachIssueItsReaderSees(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	const goal = "ranked-launch"
	createTestPriority(t, rig.handler, map[string]any{"id": goal, "title": "The ranked launch"}, brokerTestPerson)
	advancing := map[string]any{"advances": []string{goal}}
	revised := rig.issue(t, brokerTestProject, "Holds a revision", advancing)
	unrevised := rig.issue(t, brokerTestProject, "Holds no revision", advancing)
	hidden := rig.issue(t, privateTestProject, "Holds a hidden revision", advancing)
	const off, limited = "erin", "carol"
	seedMember(t, rig.database, rig.deps, off, "full", "")
	seedMember(t, rig.database, rig.deps, limited, "restricted", brokerTestProject)
	rig.makePrivate(t)
	seedExec(t, rig.database, "no revision of any issue", `delete from delivery_rank_issue_revisions`)
	seedExec(t, rig.database, "one revision in the open and one in private",
		`insert into delivery_rank_issue_revisions (issue_key, revision) values ($1, 4100041), ($2, 9700097)`, revised, hidden)
	open := map[string]int64{revised: 4100041, unrevised: 0}
	every := maps.Clone(open)
	every[hidden] = 9700097

	for _, target := range []string{
		"/api/v1/issues", "/api/v1/issues?limit=50", "/api/v1/issues?order=rank",
		"/api/v1/issues?advances=" + goal, "/api/v1/issues?advances=" + goal + "&open=true", "/api/v1/issues?advances=" + goal + "&limit=50",
		"/api/v2/issues", "/api/v2/issues?advances=" + goal, "/api/v2/issues?status=triage",
	} {
		for _, reader := range []struct {
			login string
			want  map[string]int64
		}{{brokerTestPerson, every}, {off, open}, {limited, open}} {
			answer := dispatchRequest(t, rig.handler, http.MethodGet, target, nil, reader.login)
			requireTaken(t, "read "+target+" as "+reader.login, answer, http.StatusOK)
			got, want := listedRankRevisions(t, answer.Body.Bytes()), reader.want
			if reader.login == limited && strings.Contains(target, "advances=") {
				// A limited member sees no priority, so which issues that filter gives them is not held here.
				want = maps.Clone(want)
				maps.DeleteFunc(want, func(key string, _ int64) bool { _, listed := got[key]; return !listed })
			}
			if !maps.Equal(got, want) {
				t.Errorf("%s as %s answers the revisions %v, want %v", target, reader.login, got, want)
			}
			if _, reads := reader.want[hidden]; !reads && strings.Contains(answer.Body.String(), "9700097") {
				t.Errorf("%s as %s holds the revision of the hidden issue: %s", target, reader.login, answer.Body)
			}
		}
	}
}

func listedRankRevisions(t *testing.T, body []byte) map[string]int64 {
	t.Helper()
	var listed struct {
		Issues, Items []displaymodel.IssueSummary
	}
	var err error
	if strings.HasPrefix(string(body), "[") {
		err = json.Unmarshal(body, &listed.Issues)
	} else {
		err = json.Unmarshal(body, &listed)
	}
	if err != nil {
		t.Fatalf("decode the list %s: %v", body, err)
	}
	revisions := map[string]int64{}
	for _, issue := range append(listed.Issues, listed.Items...) {
		if issue.RankRevision == nil {
			t.Fatalf("the list answers %s with no revision: %s", issue.Key, body)
		}
		revisions[issue.Key] = *issue.RankRevision
	}
	return revisions
}
