package graph

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchops/documents"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// RoundTripOperations binds the operation of a round trip to its handler, which reads nothing of a
// server.
func RoundTripOperations() []routing.Binding {
	return []routing.Binding{routing.Bind(documents.RoundTripMarkdown, roundTripMarkdown, routing.Hooks{})}
}

func roundTripMarkdown(_ context.Context, in *documents.RoundTripMarkdownInput) (*documents.RoundTripMarkdownAnswer, error) {
	stored, err := storedMarkdown(in.Body)
	if err != nil {
		return nil, huma.ErrorWithHeaders(err, http.Header{contracts.TextRefusalHeader: {documents.TextRefusalMark}})
	}
	return &documents.RoundTripMarkdownAnswer{Body: MarkdownRoundTripResponse{Markdown: stored}}, nil
}

func storedMarkdown(input documents.MarkdownRoundTripV2Input) (string, error) {
	if input.File != nil {
		return markdownRoundTrip(*input.File, true, input.NewDocument)
	}
	return textRoundTrip(MarkdownRoundTripInput{Markdown: *input.Markdown, NewDocument: input.NewDocument})
}
