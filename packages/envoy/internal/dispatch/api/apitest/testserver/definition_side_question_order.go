//go:build testhooks

package testserver

import (
	"context"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
)

func (rig *RewriteRig) StoredSideQuestion(id string) apitest.StoredSideQuestion {
	rig.T.Helper()
	var stored apitest.StoredSideQuestion
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select writer, agent_question, agent_answer, question_owed from definitions where id = $1::uuid`, id,
	).Scan(&stored.Writer, &stored.Question, &stored.Answer, &stored.Owed); err != nil {
		rig.T.Fatalf("read definition %s's side question: %v", id, err)
	}
	return stored
}

func (rig *RewriteRig) OweSideQuestion(id string) {
	rig.T.Helper()
	if _, err := rig.Database.Pool.Exec(context.Background(), `update definitions set question_owed = true where id = $1::uuid`, id); err != nil {
		rig.T.Fatalf("mark definition %s's side question owed: %v", id, err)
	}
}

func (rig *RewriteRig) EndSideQuestionWait(id string) {
	rig.T.Helper()
	if _, err := rig.Database.Pool.Exec(context.Background(), `
		update definitions set created_at = now() - $2::interval - interval '1 second' where id = $1::uuid`,
		id, conversationkit.IntervalOfForTest(core.SideQuestionWaitForTest)); err != nil {
		rig.T.Fatalf("end definition %s's wait: %v", id, err)
	}
}

func (rig *RewriteRig) AgentOf(id string) graphkit.DefinitionAgentForTest {
	rig.T.Helper()
	response := apitest.DispatchRequest(rig.T, rig.Handler, http.MethodGet, "/api/v2/definitions/"+id, nil, "alice")
	if response.Code != http.StatusOK {
		rig.T.Fatalf("alice's read of definition %s: %d %s", id, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[graphkit.DefinitionReadForTest](rig.T, response).Agent
}

func (rig *RewriteRig) SentSideQuestion(askID string) (graphkit.DefinitionReadForTest, string) {
	rig.T.Helper()
	defined, asked := rig.DefineAsks(map[string]any{"ask_id": askID, "words": []string{"store"}})
	if !asked {
		rig.T.Fatalf("alice's Define of store sent no side question: %+v", defined.Agent)
	}
	if frame := rig.DefinitionFrames(defined.ID)[0]; frame.Body != defined.Agent.Question {
		rig.T.Fatalf("the side question's frame carries %q, want the definition's question %q", frame.Body, defined.Agent.Question)
	}
	return defined, defined.Agent.Question
}
