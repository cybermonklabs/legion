package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// mustExtract is text.Extract, failing t where the Markdown engine reads no syntax of body.
func mustExtract(t testing.TB, body string, origins text.Origins) []text.Ref {
	t.Helper()
	found, err := text.Extract(body, origins)
	if err != nil {
		t.Fatalf("text.Extract(%.80q): %v", body, err)
	}
	return found
}

// mustExtractAt is text.ExtractAt, failing t where the Markdown engine reads no syntax of body.
func mustExtractAt(t testing.TB, body string, origins text.Origins) []text.Located {
	t.Helper()
	located, err := text.ExtractAt(body, origins)
	if err != nil {
		t.Fatalf("text.ExtractAt(%.80q): %v", body, err)
	}
	return located
}

// mustMentions is reader.Mentions, failing t where the Markdown engine reads no syntax of body.
func mustMentions(t testing.TB, reader *refs.Reader, body string) []text.Located {
	t.Helper()
	located, err := reader.Mentions(body)
	if err != nil {
		t.Fatalf("Mentions(%.80q): %v", body, err)
	}
	return located
}

// mustBlockExcerpt is refs.BlockExcerpt, failing t where the Markdown engine cuts no excerpt.
func mustBlockExcerpt(t testing.TB, markdown string, origins text.Origins) string {
	t.Helper()
	excerpt, err := refs.BlockExcerpt(markdown, origins)
	if err != nil {
		t.Fatalf("refs.BlockExcerpt(%.80q): %v", markdown, err)
	}
	return excerpt
}

// mustContainerFacts is readContainerFacts, failing t where the Markdown engine reads no syntax
// of text.
func mustContainerFacts(t testing.TB, text string) containerFacts {
	t.Helper()
	facts, err := readContainerFacts(text)
	if err != nil {
		t.Fatalf("readContainerFacts(%.80q): %v", text, err)
	}
	return facts
}
