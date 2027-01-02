package searchkit

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/displaymodel"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
	"github.com/cybermonklabs/legion/dispatch/internal/text"
	"github.com/cybermonklabs/legion/dispatch/internal/texttrees"
)

func scanSearchRows(rows pgx.Rows, q string, limit, offset int, trees bool) (displaymodel.SearchResponse, error) {
	page, err := scanSearchPage(rows, q, limit, offset, trees, false)
	return page.SearchResponse, err
}

func scanSearchPage(rows pgx.Rows, q string, limit, offset int, trees, rerank bool) (searchPage, error) {
	response := searchPage{SearchResponse: displaymodel.SearchResponse{Results: []displaymodel.SearchResult{}, Limit: limit, Offset: offset}}
	for rows.Next() {
		var result displaymodel.SearchResult
		var kind, ownerKind, id, indexed, passageID, headline, source *string
		var start, stop string
		var pairFree bool
		var windowStart int
		var originText *string
		var originPieces []string
		var headlineParts, textParts *string
		var ownerKey, ownerTitle, ownerStatus, ownerProject, ownerSlug, ownerArtifactID, ownerName, slug, name *string
		var primary bool
		var blockID *string
		var matchBlockID *string
		var rank *float64
		var leads *bool
		fields := [...]any{
			&response.Total,
			&response.Reachable,
			&kind,
			&ownerKind,
			&ownerKey,
			&ownerTitle,
			&ownerStatus,
			&ownerProject,
			&ownerSlug,
			&ownerArtifactID,
			&ownerName,
			&slug,
			&name,
			&primary,
			&id,
			&blockID,
			&matchBlockID,
			&rank,
			&headline,
			&source,
			&start,
			&stop,
			&pairFree,
			&windowStart,
			&originText,
			&originPieces,
			&headlineParts,
			&textParts,
			&response.TotalCapped,
			&indexed,
			&passageID,
			&leads,
		}
		n := len(fields)
		if !rerank {
			n -= 3
		}
		if err := rows.Scan(fields[:n]...); err != nil {
			return searchPage{}, err
		}
		if kind == nil {
			continue
		}
		ofIssue := ownerKind != nil && *ownerKind == "issue"
		if id == nil || rank == nil || ownerKind == nil || ofIssue && ownerKey == nil ||
			!ofIssue && (ownerSlug == nil || ownerArtifactID == nil || ownerName == nil) || slug != nil && name == nil {
			return searchPage{}, fmt.Errorf("search: the page shows the %s %q without its rank, its owner or its name", *kind, core.Deref(id))
		}
		if rerank {
			response.passageIDs = append(response.passageIDs, core.Deref(passageID))
		}
		if rerank && len(response.Results) < SearchRerankDepth {
			response.addRerankInput(*kind, core.Deref(ownerKey), core.Deref(ownerTitle), cmp.Or(core.Deref(name), core.Deref(ownerName)), core.Deref(indexed))
			if *leads {
				response.leads++
			}
		}
		result.Kind, result.ID, result.Rank, result.BlockID = *kind, *id, *rank, matchBlockID
		if ofIssue {
			result.Owner = model.SearchOwner{Kind: *ownerKind, Key: *ownerKey, Title: core.Deref(ownerTitle), Status: core.Deref(ownerStatus)}
			result.Issue = &model.SearchIssue{Key: *ownerKey, Title: core.Deref(ownerTitle), Status: core.Deref(ownerStatus)}
		} else {
			result.Owner = model.SearchOwner{
				Kind:       *ownerKind,
				Project:    core.Deref(ownerProject),
				Slug:       *ownerSlug,
				ArtifactID: *ownerArtifactID,
				Name:       *ownerName,
			}
		}
		if slug != nil {
			result.Artifact = &model.SearchArtifact{Slug: *slug, Name: *name}
		}
		headlineText := core.Deref(headline)
		mode := texttrees.ModeOfKind(result.Kind)
		setBackInto := core.Deref(source)
		if !pairFree {
			setBackInto = ""
		}
		if headlineParts != nil && textParts != nil && pairFree && strings.Contains(*headlineParts, start) {
			if parts, ok := pmdoc.PartsHeadline(*headlineParts, *textParts, setBackInto, start, stop); ok {
				headlineText = parts
			}
		}
		snippet := pmdoc.SearchSnippet(headlineText, setBackInto, start, stop, mode)
		result.Snippet = markSnippet(snippet.Markdown, start, stop)
		if trees {
			var tree json.RawMessage
			var eligible []int
			var err error
			if result.Kind == "ask" && originText != nil && originPieces == nil {
				err = errors.New("search snippet origin: ask source has no authored pieces")
			} else {
				tree, eligible, err = pmdoc.DisplaySearchSnippetJSON(snippet, core.Deref(source), start, stop, mode,
					pmdoc.SearchSource{Text: core.Deref(originText), WindowStart: windowStart, Pieces: originPieces})
			}
			if err != nil {
				slog.Warn(searchSnippetOriginMissEvent, "kind", result.Kind, "id", result.ID, "error", err)
				tree, eligible = pmdoc.DisplaySnippetJSON(snippet.Markdown, start, stop, mode), nil
			}
			result.SnippetTree = displaymodel.DisplayTree(tree)
			result.SnippetTreeTaskComments = eligible
		}
		result.Href = searchHref(result.Kind, result.Owner, result.Artifact, primary, result.ID, blockID, matchBlockID, q)
		response.Results = append(response.Results, result)
	}
	if err := rows.Err(); err != nil {
		return searchPage{}, err
	}
	return response, nil
}

func markSnippet(headline, start, stop string) string {
	return strings.NewReplacer(start, "<mark>", stop, "</mark>").Replace(html.EscapeString(headline))
}

func issueDocumentHref(issueHref, slug string, primary bool) string {
	if primary {
		return issueHref + "/spec"
	}
	return issueHref + "/artifacts/" + url.PathEscape(slug)
}

func projectDocumentHref(project, slug string) string {
	return "/projects/" + url.PathEscape(project) + "/documents/" + url.PathEscape(slug)
}

func searchHref(kind string, owner model.SearchOwner, artifact *model.SearchArtifact, primary bool, id string, blockID, matchBlock *string, query string) string {
	issueHref := "/issues/" + owner.Key
	documentHref := ""
	if owner.Kind == "document" {
		documentHref = projectDocumentHref(owner.Project, owner.Slug)
	} else if artifact != nil {
		documentHref = issueDocumentHref(issueHref, artifact.Slug, primary)
	}

	switch kind {
	case "issue":
		return issueHref
	case "document":
		href := documentHref
		href += "?q=" + url.QueryEscape(query)
		if matchBlock != nil {
			href += "#b-" + text.EncodeBlockID(*matchBlock)
		}
		return href
	case "comment":
		if documentHref == "" {
			return issueHref + "/comments/" + id
		}
		return documentHref + "?comment=" + url.QueryEscape(id)
	case "ask":
		if documentHref == "" {
			return issueHref + "/asks/" + id
		}
		if blockID != nil {
			return documentHref + "#b-" + text.EncodeBlockID(*blockID)
		}
		return documentHref + "?ask=" + url.QueryEscape(id)
	case "message":
		return issueHref + "/messages/" + id
	default:
		return ""
	}
}
