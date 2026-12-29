//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

const CrossProjectQuestion = "Which cache do we drop first when the backlog grows?"

const CrossProjectIssueSpec = "Weekly planning notes."

func CrossProjectQueryTexts() []string {
	return []string{
		CrossProjectQuestion,
		CrossProjectQuestion + "\n",
		CrossProjectQuestion + "\n" + CrossProjectIssueSpec,
		CrossProjectQuestion + "\n" + CrossProjectIssueSpec + "\n",
	}
}

type crossProjectEmbedder struct {
	*FakeEmbedder
	mu     sync.Mutex
	held   chan struct{}
	called chan struct{}
}

func NewCrossProjectEmbedder() *crossProjectEmbedder {
	return &crossProjectEmbedder{FakeEmbedder: &FakeEmbedder{Vectors: map[string][]float32{}}}
}

func (e *crossProjectEmbedder) Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	e.mu.Lock()
	held, called := e.held, e.called
	e.mu.Unlock()
	if held != nil {
		select {
		case called <- struct{}{}:
		default:
		}
		select {
		case <-held:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return e.FakeEmbedder.Embed(ctx, texts, inputType)
}

func (e *crossProjectEmbedder) Hold() (called <-chan struct{}, release func()) {
	e.mu.Lock()
	defer e.mu.Unlock()
	held := make(chan struct{})
	e.held, e.called = held, make(chan struct{}, 1)
	return e.called, sync.OnceFunc(func() { close(held) })
}

func CrossProjectAsker(
	t *testing.T, handler http.Handler, database *store.Store, embedder *crossProjectEmbedder, project string,
) (target, own, host, hostArtifact string) {
	t.Helper()
	CreateSuggestionProject(t, handler, project)
	const targetTitle, targetSpec = "Harbour crane rota drifts", "The crane rota slips by one shift each month."
	embedder.Vectors[IssueEmbeddingText(targetTitle, targetSpec)] = AngledVector(0.85, 9)
	target = CreateSearchIssue(t, handler, project, targetTitle, targetSpec)
	own = CreateSearchIssue(t, handler, project, "Our own settled questions", "Questions this project settled itself.")
	SeedAnsweredQuestion(t, handler, database, embedder, own,
		"Which cache does this project drop first when the backlog grows?",
		"We drop the rendered page cache first, and keep the index cache.", 0.95, 10)
	spec := "# Spec\n\n" + CrossProjectIssueSpec + "\n"
	issue := CreateAdviceIssue(t, handler, project, "Weekly rota planning", &spec)
	return target, own, issue.Key, issue.PrimaryArtifactID
}

func SeedAnsweredQuestion(
	t *testing.T, handler http.Handler, database *store.Store, embedder *crossProjectEmbedder,
	issueKey, question, answer string, similarity float64, axis int,
) string {
	t.Helper()
	creationQuestion, legacy := text.HeadUnits16(question, asking.MaxQuestionUnits)
	id := CreateSearchAsk(t, handler, issueKey, creationQuestion, "Yes", "No")
	if legacy {
		SeedExec(t, database, "an earlier build's ask question",
			`update asks set question = $2 where id = $1::uuid`, id, question)
	}
	AnswerSearchAsk(t, handler, id, map[string]any{"text": answer})
	EmbedWindowsAs(t, database, embedder.FakeEmbedder, "ask_part", "ask/"+id, AngledVector(similarity, axis))
	return id
}

func CrossProjectItemIDs(items []displaymodel.WriteSuggestion) []string {
	ids := make([]string, len(items))
	for index, item := range items {
		ids[index] = item.ID
	}
	return ids
}

func CrossAdvice(t *testing.T, what string, response *httptest.ResponseRecorder) *displaymodel.Suggestions {
	t.Helper()
	if response.Code != http.StatusCreated && response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
	}
	var envelope struct {
		Advice *struct {
			Suggestions *displaymodel.Suggestions `json:"suggestions"`
		} `json:"advice"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode %s: %v", what, err)
	}
	if envelope.Advice == nil || envelope.Advice.Suggestions == nil {
		t.Fatalf("%s: advice.suggestions missing: %s", what, response.Body.String())
	}
	return envelope.Advice.Suggestions
}
