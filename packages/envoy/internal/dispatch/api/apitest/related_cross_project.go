//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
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

type CrossProjectEmbedder struct {
	*FakeEmbedder
	mu     sync.Mutex
	held   chan struct{}
	called chan struct{}
}

func NewCrossProjectEmbedder() *CrossProjectEmbedder {
	return &CrossProjectEmbedder{FakeEmbedder: &FakeEmbedder{Vectors: map[string][]float32{}}}
}

func (e *CrossProjectEmbedder) Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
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

func (e *CrossProjectEmbedder) Hold() (called <-chan struct{}, release func()) {
	e.mu.Lock()
	defer e.mu.Unlock()
	held := make(chan struct{})
	e.held, e.called = held, make(chan struct{}, 1)
	return e.called, sync.OnceFunc(func() { close(held) })
}

func CrossProjectItemIDs(items []displaymodel.WriteSuggestion) []string {
	ids := make([]string, len(items))
	for index, item := range items {
		ids[index] = item.ID
	}
	return ids
}

func CrossRouteSuggestions(t *testing.T, what string, response *httptest.ResponseRecorder) *displaymodel.Suggestions {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
	}
	return DecodeBody[*displaymodel.Suggestions](t, response)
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
