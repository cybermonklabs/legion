package core

import (
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type searchSnippetRead struct {
	headline, source, headlineParts, textParts *string
	start, stop                                string
	pairFree                                   bool
	windowStart                                int
	originText                                 *string
	originPieces                               []string
}

func (read searchSnippetRead) draw(result *displaymodel.SearchResult, trees bool) {
	headline := Deref(read.headline)
	mode := texttrees.ModeOfKind(result.Kind)
	source := Deref(read.source)
	setBackInto := source
	if !read.pairFree {
		setBackInto = ""
	}
	if read.headlineParts != nil && read.textParts != nil && read.pairFree && strings.Contains(*read.headlineParts, read.start) {
		if parts, ok := pmdoc.PartsHeadline(*read.headlineParts, *read.textParts, setBackInto, read.start, read.stop); ok {
			headline = parts
		}
	}
	snippet := pmdoc.SearchSnippet(headline, setBackInto, read.start, read.stop, mode)
	result.Snippet = markSnippet(snippet.Markdown, read.start, read.stop)
	if !trees {
		return
	}
	var tree json.RawMessage
	var eligible []int
	var err error
	if result.Kind == "ask" && read.originText != nil && read.originPieces == nil {
		err = errors.New("search snippet origin: ask source has no authored pieces")
	} else {
		tree, eligible, err = pmdoc.DisplaySearchSnippetJSON(snippet, source, read.start, read.stop, mode,
			pmdoc.SearchSource{Text: Deref(read.originText), WindowStart: read.windowStart, Pieces: read.originPieces})
	}
	if err != nil {
		slog.Warn(searchSnippetOriginMissEvent, "kind", result.Kind, "id", result.ID, "error", err)
		tree, eligible = pmdoc.DisplaySnippetJSON(snippet.Markdown, read.start, read.stop, mode), nil
	}
	result.SnippetTree = displaymodel.DisplayTree(tree)
	result.SnippetTreeTaskComments = eligible
}

type SearchDisplayCapture struct {
	mu    sync.Mutex
	reads map[*displaymodel.SearchResult]searchDisplayRead
}

type searchDisplayRead struct {
	snippets []searchSnippetRead
	scanned  *displaymodel.SearchResponse
}

func (c *SearchDisplayCapture) add(results []displaymodel.SearchResult, read searchDisplayRead) {
	if len(results) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reads == nil {
		c.reads = make(map[*displaymodel.SearchResult]searchDisplayRead)
	}
	c.reads[&results[0]] = read
}

func (c *SearchDisplayCapture) forResults(results []displaymodel.SearchResult) searchDisplayRead {
	if len(results) == 0 {
		return searchDisplayRead{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reads[&results[0]]
}

func (c *SearchDisplayCapture) noteScanned(response displaymodel.SearchResponse) {
	if len(response.Results) == 0 {
		return
	}
	at := &response.Results[0]
	response.Results = slices.Clone(response.Results)
	c.mu.Lock()
	defer c.mu.Unlock()
	read := c.reads[at]
	read.scanned = &response
	c.reads[at] = read
}

func (read searchDisplayRead) draw(results []displaymodel.SearchResult, trees bool) []displaymodel.SearchResult {
	drawn := slices.Clone(results)
	for index, snippet := range read.snippets {
		snippet.draw(&drawn[index], trees)
	}
	return drawn
}
