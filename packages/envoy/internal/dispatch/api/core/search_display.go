package core

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type SearchDisplayCapture struct {
	mu    sync.Mutex
	reads map[*displaymodel.SearchResult]searchDisplayRead
}

type searchDisplayRead struct {
	documents []searchDocumentDisplay
	visible   map[string]bool
	project   bool
	snippet   searchSnippetQuery
	scanned   *displaymodel.SearchResponse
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

func (s *Server) captureSearchDisplay(ctx context.Context, q store.Queryer, documents []searchDocumentDisplay, snippet searchSnippetQuery) (searchDisplayRead, error) {
	read := searchDisplayRead{documents: documents, snippet: snippet}
	var issues []string
	hasPlan := false
	for _, document := range documents {
		if !document.document {
			continue
		}
		markdown := Deref(document.read.originText)
		if strings.Contains(markdown, savedPlanTaskOpener) {
			hasPlan = true
		}
		for {
			_, rest, found := strings.Cut(markdown, savedPlanTaskOpener)
			if !found {
				break
			}
			line := rest
			if end := strings.IndexAny(line, "\r\n"); end >= 0 {
				line = line[:end]
			}
			_, attrs, ok := pmdoc.ParseTypedDirectiveOpen(savedPlanTaskOpener + strings.TrimRight(line, "\r\t "))
			if ok {
				for _, name := range []string{"needs", "issue"} {
					value, _ := attrs[name].(string)
					for _, ref := range strings.Fields(value) {
						if issue := savedPlanBindingIssue(ref); issue != "" {
							issues = append(issues, issue)
						}
					}
				}
			}
			markdown = rest
		}
	}
	if !hasPlan {
		return read, nil
	}
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return searchDisplayRead{}, err
	}
	if access.SeesEveryRow(viewer) {
		return read, nil
	}
	read.project = true
	seen, err := SeenIssueKeys(WithHeldViewer(ctx, viewer), q, issues)
	if err != nil {
		return searchDisplayRead{}, err
	}
	read.visible = make(map[string]bool, len(seen))
	for _, issue := range seen {
		read.visible[issue] = true
	}
	return read, nil
}

func (s *Server) drawSearchCapture(ctx context.Context, query store.Queryer, captured searchDisplayRead, parameters SearchParameters, results []displaymodel.SearchResult) error {
	var changedTexts []string
	var changedResults []int
	for _, document := range captured.documents {
		read := document.read
		original := Deref(read.originText)
		projected := original
		plan := document.document && strings.Contains(original, savedPlanTaskOpener)
		if plan && captured.project {
			openings, _, err := savedPlanOpenings(original, nil)
			if err != nil {
				return err
			}
			projected = renderVisiblePlanMarkdown(original, openings, captured.visible).markdown
		}
		if projected != original {
			changedTexts = append(changedTexts, projected)
			changedResults = append(changedResults, document.index)
			continue
		}
		if plan && !strings.Contains(Deref(read.source), pmdoc.TaskFormComment) {
			read.originText = nil
		}
		read.draw(&results[document.index], parameters.Trees)
	}
	if len(changedTexts) == 0 {
		return nil
	}
	return drawProjectedSearchSnippets(asof.WithoutCut(ctx), query, parameters, captured.snippet, changedTexts, changedResults, results)
}
