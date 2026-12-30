package core

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func nameSearchHitDocuments(results []displaymodel.SearchResult) {
	for index := range results {
		scope := model.TextScope{Named: true}
		if results[index].Kind == "artifact" {
			scope.Document = results[index].ID
		}
		results[index].NamedDocument = model.NamedDocumentOf(scope)
	}
}

// readAfterPage completes a page's hits with what their asks, comments and messages hold beyond
// the page's own statement: the marks of edited and deleted posts and, for a route
// (parameters.display), the asks' states and answers and the authors. All of it comes from the one
// snapshot of openPageItems. A route's page is then drawn under one block schema. A draw that an
// install overtakes is made again from what the first one read, never from a second snapshot, which
// could hold other access than the first.
func (s *Server) readAfterPage(ctx context.Context, reads searchReads, parameters SearchParameters, results []displaymodel.SearchResult) error {
	if len(results) == 0 {
		return nil
	}
	if parameters.Display == nil {
		_, _, err := s.readPageItems(ctx, reads, parameters, results)
		return err
	}
	captured := parameters.Display.forResults(results)
	nameSearchHitDocuments(results)
	var items *pageItems
	var step searchStepClock
	var readErr error
	repeat := false
	drawn, _, err := PrepareDisplayResponse(ctx, func(attempt context.Context, _ pmdoc.Schema) ([]displaymodel.SearchResult, error) {
		if !repeat {
			repeat = true
			items, step, readErr = s.readPageItems(attempt, reads, parameters, results)
		} else if s.BeforeSearchAskStates != nil {
			if err := s.BeforeSearchAskStates(attempt); err != nil {
				return nil, err
			}
		}
		if readErr != nil {
			return nil, readErr
		}
		return s.drawPage(attempt, reads, parameters, captured, items, results)
	})
	step.endWith(ctx, SearchFailed(ctx, err))
	if err != nil {
		return err
	}
	copy(results, drawn)
	return nil
}

func (s *Server) readPageItems(ctx context.Context, reads searchReads, parameters SearchParameters, results []displaymodel.SearchResult) (_ *pageItems, display searchStepClock, _ error) {
	trace := SearchTraceOf(ctx)
	step := trace.start(searchStepPostMarks)
	items, err := s.openPageItems(ctx, reads, parameters, results)
	step.endWith(ctx, SearchFailed(ctx, err))
	if err != nil {
		return nil, display, err
	}
	defer items.reads.end(ctx)
	if parameters.Display == nil {
		return items, display, nil
	}
	if _, atCut := asof.CutFrom(ctx); atCut {
		step = trace.start(searchStepAsksAtCut)
		err = s.searchAsksAtTheCut(ctx, items.reads, results, items.asksRead, parameters.Trees)
		step.endWith(ctx, SearchFailed(ctx, err))
		if err != nil {
			return nil, display, err
		}
	}
	display = trace.start(searchStepDisplay)
	return items, display, s.readResolvedAnswers(ctx, items)
}

func (s *Server) drawPage(ctx context.Context, reads searchReads, parameters SearchParameters, captured searchDisplayRead, items *pageItems, results []displaymodel.SearchResult) ([]displaymodel.SearchResult, error) {
	drawn := slices.Clone(results)
	if err := s.drawSearchCapture(ctx, reads, captured, parameters, drawn); err != nil {
		return nil, err
	}
	if captured.scanned != nil && s.SearchScanned != nil {
		scanned := *captured.scanned
		scanned.Results = slices.Clone(scanned.Results)
		for index := range scanned.Results {
			hit, from := &scanned.Results[index], &drawn[index]
			hit.Snippet, hit.SnippetTree, hit.SnippetTreeTaskComments = from.Snippet, from.SnippetTree, from.SnippetTreeTaskComments
		}
		KeepDisplayAnswer(ctx, func() { s.SearchScanned(scanned) })
	}
	trees := s.ReadDisplayTrees(ctx, parameters.Trees).readingOn(reads)
	for index := range drawn {
		hit := &drawn[index]
		if hit.Kind != "ask" {
			continue
		}
		if ask, read := items.askStates[hit.ID]; read {
			hit.Ask = &displaymodel.SearchAsk{
				State:      ask.State,
				Answer:     NewAskAnswerWithTree(ask.Answer, trees),
				Resolution: NewAskResolutionWithTree(ask.Resolution, trees),
			}
		}
	}
	trees.Resolve()
	return drawn, nil
}

type pageItems struct {
	hits                     map[[2]string]*displaymodel.SearchResult
	asks, comments, messages []string
	asksRead, asksResolved   []string
	askStates                map[string]*model.Ask
	reads                    searchReads
}

func pageItemsOf(results []displaymodel.SearchResult) *pageItems {
	items := &pageItems{hits: map[[2]string]*displaymodel.SearchResult{}, askStates: map[string]*model.Ask{}}
	for index := range results {
		hit := &results[index]
		switch hit.Kind {
		case "ask":
			items.asks = append(items.asks, hit.ID)
		case "comment":
			items.comments = append(items.comments, hit.ID)
		case "message":
			items.messages = append(items.messages, hit.ID)
		default:
			continue
		}
		items.hits[[2]string{hit.Kind, hit.ID}] = hit
	}
	return items
}

// openPageItems reads the items of a page's hits in one read-only snapshot that reads the reader's
// access again, and leaves the snapshot open for the reads that depend on what it found. An item
// the reader may no longer read keeps what the page had and gets nothing newer.
func (s *Server) openPageItems(ctx context.Context, reads searchReads, parameters SearchParameters, results []displaymodel.SearchResult) (*pageItems, error) {
	display := parameters.Display != nil
	if display && s.BeforeSearchAskStates != nil {
		if err := s.BeforeSearchAskStates(ctx); err != nil {
			return nil, err
		}
	}
	items := pageItemsOf(results)
	posts, asks := len(items.comments)+len(items.messages) > 0, display && len(items.asks) > 0
	if !posts && !asks {
		return items, nil
	}
	snapshot, viewer, err := s.openSnapshot(ctx, reads)
	if err != nil {
		return nil, err
	}
	batch := &pgx.Batch{}
	err = snapshot.queueBound(batch)
	if err == nil {
		credential, sees := refs.VisibilityArg(parameters.Who), access.VisibilityArgument(viewer)
		if posts {
			batch.Queue(searchPostMarksQuery, items.comments, items.messages, sees).Query(items.stampSearchPostMarks)
		}
		if asks {
			batch.Queue(searchAskStatesQuery, items.asks, credential, sees).Query(items.attachAskStates)
		}
		if posts && display {
			batch.Queue(searchHitAuthorsQuery, items.comments, items.messages, credential, sees).Query(items.attachItemAuthors)
		}
		err = snapshot.tx.SendBatch(ctx, batch).Close()
	}
	if err != nil {
		snapshot.end(ctx)
		return nil, err
	}
	items.reads = snapshot
	return items, nil
}

func (p *pageItems) stampSearchPostMarks(rows pgx.Rows) error {
	for rows.Next() {
		var kind, id string
		var editedAt, deletedAt *time.Time
		var deletedBy []byte
		if err := rows.Scan(&kind, &id, &editedAt, &deletedAt, &deletedBy); err != nil {
			return fmt.Errorf("scan the marks of a search's post: %w", err)
		}
		at, by, err := model.DeletedPostMark(deletedAt, deletedBy)
		if err != nil {
			return fmt.Errorf("the %s %s: %w", kind, id, err)
		}
		hit := p.hits[[2]string{kind, id}]
		hit.EditedAt, hit.DeletedAt, hit.DeletedBy = editedAt, at, by
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the marks of the search's posts: %w", err)
	}
	return nil
}

func (p *pageItems) attachAskStates(rows pgx.Rows) error {
	for rows.Next() {
		var nodeAnswer []byte
		var scope *string
		ask, err := docs.ScanAsk(rows, &nodeAnswer, &scope)
		if err != nil {
			return fmt.Errorf("scan search ask state: %w", err)
		}
		node, err := asks.ReadNodeAnswer(nodeAnswer)
		if err != nil {
			return fmt.Errorf("read search ask %s: %w", ask.ID, err)
		}
		node.ApplyTo(&ask)
		p.asksRead = append(p.asksRead, ask.ID)
		if ask.State == "resolved" {
			p.asksResolved = append(p.asksResolved, ask.ID)
		}
		p.askStates[ask.ID] = &ask
		hit := p.hits[[2]string{"ask", ask.ID}]
		hit.Author = &ask.Author
		hit.NamedDocument = model.NamedDocumentOf(model.ScopeNamed(scope))
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load search ask states: %w", err)
	}
	return nil
}

func (p *pageItems) attachItemAuthors(rows pgx.Rows) error {
	for rows.Next() {
		var kind, id string
		var author model.Actor
		var scope *string
		if err := rows.Scan(&kind, &id, &author, &scope); err != nil {
			return fmt.Errorf("scan search hit author: %w", err)
		}
		hit := p.hits[[2]string{kind, id}]
		hit.Author = &author
		hit.NamedDocument = model.NamedDocumentOf(model.ScopeNamed(scope))
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load search hit authors: %w", err)
	}
	return nil
}

func (s *Server) readResolvedAnswers(ctx context.Context, items *pageItems) error {
	if len(items.asksResolved) == 0 {
		return nil
	}
	answers, err := s.loadAskAnswersByAsk(ctx, items.reads, items.asksResolved)
	if err != nil {
		return fmt.Errorf("load search ask answers: %w", err)
	}
	for _, id := range items.asksResolved {
		if history := answers[id]; len(history) > 0 {
			items.askStates[id].Answer = &history[len(history)-1]
		}
	}
	return nil
}

var searchPostMarksQuery = `
		select 'comment', c.id::text, c.edited_at, c.deleted_at, c.deleted_by from comments c
		where c.id = any($1::uuid[]) and (c.edited_at is not null or c.deleted_at is not null)
		  and ` + access.ItemOwnerClause("c.issue_key", "c.artifact_id", "$3") + `
		union all
		select 'message', m.id::text, m.edited_at, m.deleted_at, m.deleted_by from messages m
		where m.id = any($2::uuid[]) and (m.edited_at is not null or m.deleted_at is not null)
		  and ` + access.IssueProjectClause("m.issue_key", "$3")

var searchAskStatesQuery = `select ` + docs.AskColumns + `, ` + asks.NodeAnswerColumn("a") + `, ` + AskReaderScopeColumn(2) + `
		from asks a where a.id = any($1::uuid[])
		  and ` + access.ItemOwnerClause("a.issue_key", "coalesce(a.artifact_id, a.block_artifact_id)", "$3")

var searchHitAuthorsQuery = `
		select 'comment', c.id::text, c.author, ` + refs.ScopeColumn("comment", "c.id", "$3") + ` from comments c
		where c.id = any($1::uuid[]) and ` + access.ItemOwnerClause("c.issue_key", "c.artifact_id", "$4") + `
		union all
		select 'message', m.id::text, m.author, ` + refs.ScopeColumn("message", "m.id", "$3") + ` from messages m
		where m.id = any($2::uuid[]) and ` + access.IssueProjectClause("m.issue_key", "$4")
