package api

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAnIssueMadePrivateLeavesOpenAskCountsReviewListsAndAnswerPages(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{})
	visible := rig.issue(t, brokerTestProject, "Visible issue", nil)
	open := rig.issue(t, privateTestProject, "Private open issue", map[string]any{"spec": "# Private\n"})
	closed := rig.issue(t, privateTestProject, "Private closed issue", nil)
	seedExec(t, rig.database, "close the second private issue", `update issues set status = 'done', closed_at = now() where key = $1`, closed)
	seedExec(t, rig.database, "open one ask of a session on each issue", `insert into asks (issue_key, author, question, state)
		select key, '{"kind":"session","id":"planner"}', 'A question', 'open' from unnest($1::text[]) key`, []string{visible, open, closed})
	seedExec(t, rig.database, "assign the private issue to its owner", `update issues set assignee = $2 where key = $1`, open, brokerTestPerson)
	seedExec(t, rig.database, "default the private project to the outsider", `update projects set default_assignee = $2 where key = $1`, privateTestProject, unlistedPerson)
	seedExec(t, rig.database, "record a parent owner's review", `insert into artifact_reviews (artifact_id, version, state, kind, actor, event_seq)
		select id, 1, 'approved', 'parent_owner', '{"kind":"session","id":"planner"}', 1 from artifacts where issue_key = $1 and is_primary`, open)

	for _, key := range []string{open, visible} {
		asked := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{"question": "A question to answer"}, brokerTestPerson)
		requireTaken(t, "ask on "+key, asked, http.StatusCreated)
		answered := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+decodeBody[model.Ask](t, asked).ID+"/answer", map[string]any{"text": "An answer."}, unlistedPerson)
		requireTaken(t, "answer the ask on "+key, answered, http.StatusOK)
	}

	requireAnswers := func(stage string, want ...string) {
		t.Helper()
		for _, path := range []string{"/api/v1/me/answers", "/api/v2/me/answers"} {
			for _, limit := range []int{50, 1} {
				read := fmt.Sprintf("%s: GET %s?limit=%d", stage, path, limit)
				listed := dispatchRequest(t, rig.handler, http.MethodGet, fmt.Sprintf("%s?limit=%d", path, limit), nil, unlistedPerson)
				if listed.Code != http.StatusOK {
					t.Errorf("%s answers %d, want 200: %s", read, listed.Code, listed.Body)
					continue
				}
				page := decodeBody[struct {
					Rows  []myAnswerRowRead `json:"rows"`
					Items []myAnswerRowRead `json:"items"`
					Total int               `json:"total"`
				}](t, listed)
				var got []string
				for _, row := range append(page.Rows, page.Items...) {
					if row.Owner.Issue == nil {
						t.Fatalf("%s lists an answer with no issue: %s", read, listed.Body)
					}
					got = append(got, row.Owner.Issue.Key)
				}
				if !slices.Equal(got, want[:min(limit, len(want))]) || page.Total != len(want) {
					t.Errorf("%s lists answers on %v of %d, want the first %d of %v", read, got, page.Total, limit, want)
				}
			}
		}
	}
	requireReads := func(stage, person string, asks, reviews int) {
		t.Helper()
		counts, err := rig.served.agentOpenAskCounts(withRequestViewer(rig.served.requestContext(t.Context()), model.BrowserActor(person)), []string{"planner"})
		if want := map[string]int{"planner": asks}; err != nil || !maps.Equal(counts, want) {
			t.Errorf("%s: %s reads open asks %v (%v), want %v", stage, person, counts, err, want)
		}
		listed := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/me/reviews", nil, person)
		requireTaken(t, stage+": list reviews", listed, http.StatusOK)
		if got := decodeBody[myReviewsRead](t, listed); got.Total != reviews {
			t.Errorf("%s: %s lists %d reviews, want %d: %s", stage, person, got.Total, reviews, listed.Body)
		}
	}
	requireReads("while public", unlistedPerson, 2, 0)
	requireReads("while public", brokerTestPerson, 2, 1)
	requireAnswers("while public", visible, open)
	rig.makePrivate(t)
	requireReads("once private", unlistedPerson, 1, 0)
	requireReads("once private", brokerTestPerson, 2, 1)
	requireAnswers("once private", visible)
}

func TestAMarkOnAnUnseenIssueAnswersAsMissing(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{})
	issue := rig.issue(t, privateTestProject, "An issue to pin", nil)
	missing := privateTestProject + "-999999"
	marks := []struct{ method, path, code string }{
		{http.MethodPut, "/api/v1/me/issues/%s/state", "NOT_FOUND"},
		{http.MethodPatch, "/api/v2/me/marks/issue/%s", "ISSUE_NOT_FOUND"},
	}
	send := func(method, path, key string, pinned bool) (int, string) {
		answer := dispatchRequest(t, rig.handler, method, fmt.Sprintf(path, key), map[string]any{"pinned": pinned}, unlistedPerson)
		return answer.Code, strings.ReplaceAll(answer.Body.String(), key, "KEY")
	}
	stored := func() string {
		t.Helper()
		var state string
		if err := rig.database.Pool.QueryRow(t.Context(), `select
			(select coalesce(jsonb_agg(to_jsonb(s) order by s.login, s.issue_key), '[]') from user_issue_state s)::text ||
			(select count(*) from events)::text`).Scan(&state); err != nil {
			t.Fatalf("read the stored marks: %v", err)
		}
		return state
	}
	for _, mark := range marks {
		if status, body := send(mark.method, mark.path, issue, true); status != http.StatusOK {
			t.Fatalf("%s %s pins a public issue: %d %s", mark.method, mark.path, status, body)
		}
		if status, body := send(mark.method, mark.path, missing, true); status != http.StatusNotFound || !strings.Contains(body, `"`+mark.code+`"`) {
			t.Errorf("%s %s on an issue that does not exist answers %d %s, want 404 %s", mark.method, mark.path, status, body, mark.code)
		}
	}
	rig.makePrivate(t)
	before := stored()
	for _, mark := range marks {
		hiddenStatus, hidden := send(mark.method, mark.path, issue, false)
		missingStatus, absent := send(mark.method, mark.path, missing, false)
		if hiddenStatus != http.StatusNotFound || hiddenStatus != missingStatus || hidden != absent {
			t.Errorf("%s %s on an unseen issue answers %d %s, and on a missing one %d %s; want one 404 for both",
				mark.method, mark.path, hiddenStatus, hidden, missingStatus, absent)
		}
	}
	if after := stored(); after != before {
		t.Errorf("a refused mark changed the stored marks or events from %s to %s", before, after)
	}
}
