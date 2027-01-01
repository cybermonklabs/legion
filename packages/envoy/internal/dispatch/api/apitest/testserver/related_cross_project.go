//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/usecases/asking"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func CrossProjectInput(project string) searchkit.RelatedInputForTest {
	return *searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{Project: project, Text: apitest.CrossProjectQuestion, Title: apitest.CrossProjectQuestion, Question: true, Viewer: search.FixedRelatedViewerForTest(apitest.EveryProjectViewer)})
}

func CrossProjectCheckOnTheSide(ctx context.Context, srv *api.ServerForTest, project string) <-chan *displaymodel.Suggestions {
	answered := make(chan *displaymodel.Suggestions, 1)
	go func() {
		answered <- api.ServerRelatedCheckForTest(srv, core.WithHeldViewerForTest(ctx, apitest.EveryProjectViewer), CrossProjectInput(project))
	}()
	return answered
}

func CrossProjectCheckHeld(t *testing.T, deps core.Deps, project string) *displaymodel.Suggestions {
	t.Helper()
	return testwait.Receive(t, "the related-item check of "+project+" to answer",
		CrossProjectCheckOnTheSide(context.Background(), DirectServer(deps), project))
}

func CrossProjectAsker(
	t *testing.T, handler http.Handler, database *store.Store, embedder *apitest.CrossProjectEmbedder, project string,
) (target, own, host, hostArtifact string) {
	t.Helper()
	apitest.CreateSuggestionProject(t, handler, project)
	const targetTitle, targetSpec = "Harbour crane rota drifts", "The crane rota slips by one shift each month."
	embedder.Vectors[apitest.IssueEmbeddingText(targetTitle, targetSpec)] = apitest.AngledVector(0.85, 9)
	target = apitest.CreateSearchIssue(t, handler, project, targetTitle, targetSpec)
	own = apitest.CreateSearchIssue(t, handler, project, "Our own settled questions", "Questions this project settled itself.")
	SeedAnsweredQuestion(t, handler, database, embedder, own,
		"Which cache does this project drop first when the backlog grows?",
		"We drop the rendered page cache first, and keep the index cache.", 0.95, 10)
	spec := "# Spec\n\n" + apitest.CrossProjectIssueSpec + "\n"
	issue := CreateAdviceIssue(t, handler, project, "Weekly rota planning", &spec)
	return target, own, issue.Key, issue.PrimaryArtifactID
}

func SeedAnsweredQuestion(
	t *testing.T, handler http.Handler, database *store.Store, embedder *apitest.CrossProjectEmbedder,
	issueKey, question, answer string, similarity float64, axis int,
) string {
	t.Helper()
	creationQuestion, legacy := text.HeadUnits16(question, asking.MaxQuestionUnits)
	id := apitest.CreateSearchAsk(t, handler, issueKey, creationQuestion, "Yes", "No")
	if legacy {
		apitest.SeedExec(t, database, "an earlier build's ask question",
			`update asks set question = $2 where id = $1::uuid`, id, question)
	}
	apitest.AnswerSearchAsk(t, handler, id, map[string]any{"text": answer})
	apitest.EmbedWindowsAs(t, database, embedder.FakeEmbedder, "ask_part", "ask/"+id, apitest.AngledVector(similarity, axis))
	return id
}
