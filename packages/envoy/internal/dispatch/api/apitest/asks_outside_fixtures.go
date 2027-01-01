//go:build testhooks

package apitest

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
)

const OutsideOddsSession = "session-asks-at-odds"

type OutsideCaller struct{ person, session string }

func OutsidePerson(login string) OutsideCaller { return OutsideCaller{person: login} }

func OutsideSession(id string) OutsideCaller { return OutsideCaller{session: id} }

func (caller OutsideCaller) Actor() OutsideActor {
	if caller.session != "" {
		return OutsideActor{Kind: "session", ID: caller.session}
	}
	return OutsideActor{Kind: "user", ID: caller.person}
}

func (caller OutsideCaller) Send(t testing.TB, handler http.Handler, method, target string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	if caller.session == "" {
		return DispatchRequest(t, handler, method, target, body, caller.person)
	}
	body = maps.Clone(body)
	if body == nil {
		body = map[string]any{}
	}
	body["actor"] = map[string]any{"kind": "session", "id": caller.session}
	return SessionRequest(t, handler, method, target, body)
}

func (caller OutsideCaller) Must(t testing.TB, handler http.Handler, method, target string, body map[string]any, status int) *httptest.ResponseRecorder {
	t.Helper()
	response := caller.Send(t, handler, method, target, body)
	if response.Code != status {
		t.Fatalf("%s %s: status=%d body=%s, want %d", method, target, response.Code, response.Body.String(), status)
	}
	return response
}

func OutsideRead[T any](t testing.TB, handler http.Handler, target string) T {
	t.Helper()
	return DecodeBody[T](t, OutsidePerson("alice").Must(t, handler, http.MethodGet, target, nil, http.StatusOK))
}

type OutsideActor struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type OutsideOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type OutsideApprovalDocument struct {
	ArtifactID       string `json:"artifact_id"`
	Name             string `json:"name"`
	Version          int    `json:"version"`
	RequestedVersion int    `json:"requested_version"`
}

type OutsideAsk struct {
	ID            string          `json:"id"`
	Kind          string          `json:"kind"`
	Author        OutsideActor    `json:"author"`
	Question      string          `json:"question"`
	Options       []OutsideOption `json:"options"`
	Multiple      bool            `json:"multiple"`
	Urgency       string          `json:"urgency"`
	State         string          `json:"state"`
	WaitingOn     string          `json:"waiting_on"`
	Ref           string          `json:"ref"`
	BlockID       string          `json:"block_id"`
	EditedAt      *string         `json:"edited_at"`
	OpenedEventID int64           `json:"opened_event_id"`
	Anchor        any             `json:"anchor"`
	Answer        *struct {
		User     string   `json:"user"`
		Selected []string `json:"selected"`
		Text     string   `json:"text"`
	} `json:"answer"`
	Approval *struct {
		Documents []OutsideApprovalDocument `json:"documents"`
	} `json:"approval"`
	Thread *struct {
		Answers []struct {
			Text string `json:"text"`
		} `json:"answers"`
		Followers []struct {
			SessionID string `json:"session_id"`
		} `json:"followers"`
	} `json:"thread"`
}

func (ask OutsideAsk) Followers() []string {
	followers := []string{}
	if ask.Thread != nil {
		for _, follower := range ask.Thread.Followers {
			followers = append(followers, follower.SessionID)
		}
	}
	slices.Sort(followers)
	return followers
}

type OutsideAskPage struct {
	Items []OutsideAsk `json:"items"`
	Total int          `json:"total"`
}

func OutsideAsksOf(t testing.TB, handler http.Handler, issue, state string) []OutsideAsk {
	t.Helper()
	page := OutsideRead[OutsideAskPage](t, handler, "/api/v2/issues/"+issue+"/asks?limit=20&include=thread&state="+state)
	if page.Items == nil || len(page.Items) != page.Total {
		t.Fatalf("the %s asks of %s: %d items of a total of %d, want one page", state, issue, len(page.Items), page.Total)
	}
	for _, ask := range page.Items {
		if ask.Thread == nil {
			t.Fatalf("the %s asks of %s: the ask %s holds no thread", state, issue, ask.ID)
		}
	}
	return page.Items
}

type OutsideIssue struct {
	Key  string `json:"key"`
	Spec string `json:"primary_artifact_id"`
}

func CreateOutsideIssue(t *testing.T, handler http.Handler, project, title, spec string) OutsideIssue {
	t.Helper()
	if project := OutsidePerson("alice").Send(t, handler, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": project, "name": project + " project"}); project.Code != http.StatusCreated && project.Code != http.StatusConflict {
		t.Fatalf("create the project: status=%d body=%s", project.Code, project.Body.String())
	}
	return DecodeBody[OutsideIssue](t, OutsidePerson("alice").Must(t, handler, http.MethodPost, "/api/v2/issues",
		map[string]any{"project": project, "title": title, "spec": spec, "force": true}, http.StatusCreated))
}

func OutsideAskBlock(id, body string) string {
	return ":::ask{#" + id + "}\n" + body + "\n:::\n"
}

func OutsideInsert(markdown string) map[string]any {
	return map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": markdown}}}
}

func OutsideAskOfBlock(t *testing.T, asks []OutsideAsk, block string) OutsideAsk {
	t.Helper()
	for _, ask := range asks {
		if ask.BlockID == block {
			return ask
		}
	}
	t.Fatalf("no ask of the question block %s among %s", block, AsJSON(t, asks))
	return OutsideAsk{}
}

type OutsideApprovalAnswer struct {
	Ask        *OutsideAsk `json:"ask"`
	ArtifactID string      `json:"artifact_id"`
	Version    int         `json:"version"`
	Approval   struct {
		State         string        `json:"state"`
		LatestVersion int           `json:"latest_version"`
		AskID         string        `json:"ask_id"`
		WaitingOn     string        `json:"waiting_on"`
		RequestedBy   *OutsideActor `json:"requested_by"`
	} `json:"approval"`
	Coverage       []string `json:"coverage"`
	CoverageUnread bool     `json:"coverage_unread"`
}

func ApprovalRequestsAt(version, document string) string {
	return "/api/" + version + "/artifacts/" + document + "/approval-requests"
}

type askAtOdds struct {
	Issue OutsideIssue
	Ask   OutsideAsk
}

type asksAtOdds struct{ ClosedIssue, OpenRow, OpenNode askAtOdds }

func PutAsksAtOdds(t *testing.T, database *store.Store, decided, open string) {
	t.Helper()
	facts.LetRowsDiffer(t, database.Pool)
	moved, err := database.Pool.Exec(t.Context(), `
		update graph_tuples set from_id = $2
		where from_kind = 'ask' and from_id = $1
			and kind in ('answer_state', 'answer', 'answered_at', 'answer_act', 'answered_by', 'selected', 'resolution', 'decided_by')
	`, decided, open)
	if err != nil || moved.RowsAffected() == 0 {
		t.Fatalf("move the decision on the node of %s to %s: %d tuples moved, %v", decided, open, moved.RowsAffected(), err)
	}
}

func SeedAsksAtOdds(t *testing.T, handler http.Handler, database *store.Store, project string) asksAtOdds {
	t.Helper()
	ask := func(title string) askAtOdds {
		issue := CreateOutsideIssue(t, handler, project, title, "A spec.\n")
		return askAtOdds{Issue: issue, Ask: DecodeBody[OutsideAsk](t, OutsideSession(OutsideOddsSession).Must(t, handler, http.MethodPost,
			"/api/v2/issues/"+issue.Key+"/asks", map[string]any{"question": title + "?"}, http.StatusCreated))}
	}
	seeded := asksAtOdds{
		ClosedIssue: ask("An open ask on a closed issue"),
		OpenRow:     ask("An ask open in its row and answered in its node"),
		OpenNode:    ask("An ask answered in its row and open in its node"),
	}
	OutsidePerson("alice").Must(t, handler, http.MethodPut, "/api/v2/asks/"+seeded.OpenNode.Ask.ID+"/state",
		map[string]any{"state": "answered", "text": "Answered.", "expected_edited_at": nil}, http.StatusOK)
	PutAsksAtOdds(t, database, seeded.OpenNode.Ask.ID, seeded.OpenRow.Ask.ID)
	CloseOverItsOpenAsk(t, database, seeded.ClosedIssue.Issue.Key)
	return seeded
}

func CloseOverItsOpenAsk(t *testing.T, database *store.Store, issue string) {
	t.Helper()
	SeedExec(t, database, "the issue closed under its open ask", `update issues set status = 'done', closed_at = now() where key = $1`, issue)
}
