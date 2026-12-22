package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/model/answercases"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// TestTheRepliesReadShowsTheSharedAnswerCases reads the shared answer cases
// (packages/envoy/internal/dispatch/model/testdata/cases/ask-answer-lines.json) through
// GET /api/v1/me/replies: alice asks a question whose options are each row's labels, bob answers
// it, and alice's row of that ask shows bob's answer, whose first line is the row's line cut as
// every first line is (refs.FirstLine), so a line of two lines shows its first.
//
// Each row is read twice. First as the ask's node holds the answer the answer route wrote with the
// row's labels and text, for each row but the one that holds neither, which the route refuses
// (answerTransition). Then as the ask's row alone holds it: the row of an ask whose node the
// store's bound keeps it from naming, or of one a process of the release before wrote, whose
// answer every read takes from the row (asks.NodeAnswer.ApplyTo). There the row's answer column
// holds the row's labels and text as written, so a null selected is read as an answer written
// before answers stored an empty list holds it.
func TestTheRepliesReadShowsTheSharedAnswerCases(t *testing.T) {
	t.Parallel()
	cases := answercases.Read(t, "../model/testdata/cases/ask-answer-lines.json")
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Answer lines", "A spec")
	assignIssue(t, handler, issue.Key, "bob")
	requireLine := func(name, askID, how, want string) {
		t.Helper()
		row := replyRow(t, getMyReplies(t, handler, "alice", ""), askID)
		if row.Reply.Kind != "answer" || row.Reply.Author != (model.Actor{Kind: "user", ID: "bob"}) || row.Reply.FirstLine != want {
			t.Errorf("%s: the reply of alice's row, %s, = %s by %+v reading %q; want bob's answer reading %q", name, how, row.Reply.Kind, row.Reply.Author, row.Reply.FirstLine, want)
		}
	}
	for _, c := range cases {
		selected, written := c.Labels, c.Written
		options := make([]map[string]string, len(selected))
		for index, label := range selected {
			options[index] = map[string]string{"label": label}
		}
		asked := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
			"question": "Which transport, for " + c.Name + "?", "options": options, "multiple": true,
		}, "alice")
		if asked.Code != http.StatusCreated {
			t.Fatalf("%s: alice's ask: status=%d body=%s", c.Name, asked.Code, asked.Body.String())
		}
		ask := decodeBody[model.Ask](t, asked)
		want, _ := refs.FirstLine(c.Line, testOrigins)

		answer := map[string]any{"selected": selected, "text": written}
		if c.Line == "" {
			// The route refuses an answer that holds nothing; one it takes gives the ask a thread
			// whose newest write is bob's answer, and the row below holds the case's own.
			answer = map[string]any{"text": "A stand-in."}
		}
		answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", answer, "bob")
		if answered.Code != http.StatusOK {
			t.Fatalf("%s: bob's answer: status=%d body=%s", c.Name, answered.Code, answered.Body.String())
		}
		if c.Line != "" {
			requireLine(c.Name, ask.ID, "as the ask's node holds it", want)
		}

		// Only an ask whose row named its node is taken off it, so the read above was the node's.
		taken, err := database.Pool.Exec(context.Background(), `
			update asks set node_kind = null, node_address = null,
			       answer = answer || jsonb_build_object('selected', $2::text::jsonb, 'text', $3::text::jsonb)
			 where id = $1::uuid and node_kind is not null
		`, ask.ID, string(c.Selected), string(c.Text))
		if err != nil || taken.RowsAffected() != 1 {
			t.Fatalf("%s: hold the answer on the ask's row alone: %d rows (%v), want the one row, which named its node", c.Name, taken.RowsAffected(), err)
		}
		requireLine(c.Name, ask.ID, "as the ask's row alone holds it", want)
	}
}
