package core

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/filetext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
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

// readAfterPage completes a page's hits with what their asks, comments, messages and files hold
// beyond the page's own statement: the marks of edited and deleted posts and, for a route
// (parameters.display), the asks' states and answers, the authors, and which files are longer than
// what a search reads of them. All of it comes from the one
// snapshot of openPageItems. The display trees are read once that snapshot has ended, since each is
// named by the hash of a text that the hits hold by then.
func (s *Server) readAfterPage(ctx context.Context, reads searchReads, parameters SearchParameters, results []displaymodel.SearchResult) error {
	if len(results) == 0 {
		return nil
	}
	trace := SearchTraceOf(ctx)
	display := parameters.Display
	var trees *texttrees.Reader
	if display {
		nameSearchHitDocuments(results)
		trees = s.ReadDisplayTrees(ctx, parameters.Trees).ReadingOn(reads)
	}
	step := trace.start(searchStepPostMarks)
	items, err := s.openPageItems(ctx, reads, parameters, results, display, trees)
	step.endWith(ctx, SearchFailed(ctx, err))
	if err != nil {
		return err
	}
	defer items.reads.end(ctx)
	if !display {
		return nil
	}
	if _, atCut := asof.CutFrom(ctx); atCut {
		step = trace.start(searchStepAsksAtCut)
		err = s.searchAsksAtTheCut(ctx, items.reads, results, items.asksRead, parameters.Trees)
		step.endWith(ctx, SearchFailed(ctx, err))
		if err != nil {
			return err
		}
	}
	step = trace.start(searchStepDisplay)
	err = attachResolvedAnswers(ctx, items, trees)
	items.reads.end(ctx)
	if err == nil {
		trees.Resolve()
	}
	step.endWith(ctx, SearchFailed(ctx, err))
	return err
}

type pageItems struct {
	hits                     map[[2]string]*displaymodel.SearchResult
	asks, comments, messages []string
	asksRead, asksResolved   []string
	reads                    searchReads
}

func pageItemsOf(results []displaymodel.SearchResult) *pageItems {
	items := &pageItems{hits: map[[2]string]*displaymodel.SearchResult{}}
	for index := range results {
		hit := &results[index]
		switch hit.Kind {
		case "ask":
			items.asks = append(items.asks, hit.ID)
		case "comment":
			items.comments = append(items.comments, hit.ID)
		case "message":
			items.messages = append(items.messages, hit.ID)
		case "document":
			items.documents = append(items.documents, hit.ID)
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
func (s *Server) openPageItems(ctx context.Context, reads searchReads, parameters SearchParameters, results []displaymodel.SearchResult, display bool, trees *texttrees.Reader) (*pageItems, error) {
	if display && s.BeforeSearchAskStates != nil {
		if err := s.BeforeSearchAskStates(ctx); err != nil {
			return nil, err
		}
	}
	items := pageItemsOf(results)
	posts, asked := len(items.comments)+len(items.messages) > 0, display && len(items.asks) > 0
	fileBytes := s.FileBytesSearched(parameters)
	files := display && fileBytes > 0 && len(items.documents) > 0
	if !posts && !asked && !files {
		return items, nil
	}
	snapshot, viewer, err := s.openSnapshot(ctx, reads)
	if err != nil {
		return nil, err
	}
	batch := &pgx.Batch{}
	err = snapshot.queueBound(batch)
	if err == nil {
		if posts {
			credential, sees := refs.VisibilityArg(parameters.Who), access.VisibilityArgument(viewer)
			batch.Queue(searchPostMarksQuery, items.comments, items.messages, sees).Query(items.stampSearchPostMarks)
			if display {
				batch.Queue(searchHitAuthorsQuery, items.comments, items.messages, credential, sees).Query(items.attachItemAuthors)
			}
		}
		if asked {
			asks.QueueEndings(batch, items.asks, parameters.Who, viewer, func(found asks.Ended) {
				items.attachAskState(found, trees)
			})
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

func (p *pageItems) attachAskState(found asks.Ended, trees *texttrees.Reader) {
	p.asksRead = append(p.asksRead, found.ID)
	if found.State == asks.StateResolved {
		p.asksResolved = append(p.asksResolved, found.ID)
	}
	hit := p.hits[[2]string{"ask", found.ID}]
	hit.Ask = &displaymodel.SearchAsk{
		State:      found.State,
		Answer:     texttrees.NewAskAnswer(found.Answer, trees),
		Resolution: NewAskResolutionWithTree(found.Resolution, trees),
	}
	hit.Author = &found.Author
	hit.NamedDocument = model.NamedDocumentOf(found.Scope)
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

func attachResolvedAnswers(ctx context.Context, items *pageItems, trees *texttrees.Reader) error {
	if len(items.asksResolved) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	if err := items.reads.queueBound(batch); err != nil {
		return fmt.Errorf("load search ask answers: %w", err)
	}
	given := asks.QueueAnswersUnchecked(ctx, batch, items.asksResolved)
	if err := items.reads.tx.SendBatch(ctx, batch).Close(); err != nil {
		return fmt.Errorf("load search ask answers: %w", err)
	}
	answers := given()
	for _, id := range items.asksResolved {
		if history := answers[id]; len(history) > 0 {
			items.hits[[2]string{"ask", id}].Ask.Answer = texttrees.NewAskAnswer(&history[len(history)-1], trees)
		}
	}
	return nil
}

var searchLongFilesQuery = `
		select a.id::text from artifacts a
		  join file_text f on f.artifact_id = a.id and f.state = 'text'
		  join artifact_versions v on v.artifact_id = f.artifact_id and v.number = f.number
		where a.id = any($1::uuid[]) and v.size > $3 and ` + access.DocumentClause("a", "$2")

var searchPostMarksQuery = `
		select 'comment', c.id::text, c.edited_at, c.deleted_at, c.deleted_by from comments c
		where c.id = any($1::uuid[]) and (c.edited_at is not null or c.deleted_at is not null)
		  and ` + access.ItemOwnerClause("c.issue_key", "c.artifact_id", "$3") + `
		union all
		select 'message', m.id::text, m.edited_at, m.deleted_at, m.deleted_by from messages m
		where m.id = any($2::uuid[]) and (m.edited_at is not null or m.deleted_at is not null)
		  and ` + access.IssueProjectClause("m.issue_key", "$3")

var searchHitAuthorsQuery = `
		select 'comment', c.id::text, c.author, ` + refs.ScopeColumn("comment", "c.id", "$3") + ` from comments c
		where c.id = any($1::uuid[]) and ` + access.ItemOwnerClause("c.issue_key", "c.artifact_id", "$4") + `
		union all
		select 'message', m.id::text, m.author, ` + refs.ScopeColumn("message", "m.id", "$3") + ` from messages m
		where m.id = any($2::uuid[]) and ` + access.IssueProjectClause("m.issue_key", "$4")
