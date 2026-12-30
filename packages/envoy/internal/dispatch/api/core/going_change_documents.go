package core

import (
	"context"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	changeDocumentsRead = 100
	changeDocumentHits  = 20
)

func (w *changeWork) Documents(ctx context.Context, owner string) ([]changeplan.Document, error) {
	path := "/api/v2/projects/" + url.PathEscape(owner) + "/artifacts"
	if strings.Contains(owner, "-") {
		path = "/api/v2/issues/" + url.PathEscape(owner) + "/artifacts"
	}
	var listed Page[ArtifactV2]
	if _, err := w.read(ctx, path, url.Values{"limit": {strconv.Itoa(changeDocumentsRead)}}, &listed); err != nil {
		return nil, err
	}
	var documents []changeplan.Document
	for _, artifact := range listed.Items {
		if artifact.Kind != "doc" {
			continue
		}
		document := changeplan.Document{ID: artifact.ID, Name: artifact.Name, Slug: artifact.Slug, Project: artifact.Project, Primary: artifact.Primary}
		if artifact.IssueKey != nil {
			document.Issue = *artifact.IssueKey
		}
		documents = append(documents, document)
	}
	return documents, nil
}

func (w *changeWork) FindDocuments(ctx context.Context, project, words string) ([]changeplan.Document, error) {
	origin, err := goingrun.OriginOf(ctx, w.a.S.Deps.Store.Pool, w.run.ID)
	if err != nil {
		return nil, err
	}
	ctx = searchorigin.WithAnswerer(ctx, origin)
	asked, _ := text.HeadUnits16(words, changeQueryUnits)
	query := url.Values{"q": {asked}, "kind": {"document"}, "limit": {strconv.Itoa(changeDocumentHits)}}
	if project != "" {
		query.Set("project", project)
	}
	var found Page[displaymodel.SearchResult]
	if _, err := w.read(ctx, "/api/v2/search-results", query, &found); err != nil {
		return nil, err
	}
	var documents []changeplan.Document
	listed := map[string][]changeplan.Document{}
	for _, hit := range found.Items {
		var document changeplan.Document
		switch {
		case hit.Owner.Kind == "document":
			document = changeplan.Document{ID: hit.Owner.ArtifactID, Name: hit.Owner.Name, Slug: hit.Owner.Slug, Project: hit.Owner.Project}
		case hit.Owner.Kind == "issue" && hit.Artifact != nil:
			if _, read := listed[hit.Owner.Key]; !read {
				if listed[hit.Owner.Key], err = w.Documents(ctx, hit.Owner.Key); err != nil {
					return nil, err
				}
			}
			at := slices.IndexFunc(listed[hit.Owner.Key], func(held changeplan.Document) bool { return held.Slug == hit.Artifact.Slug })
			if at < 0 {
				continue
			}
			document = listed[hit.Owner.Key][at]
			document.IssueTitle = hit.Owner.Title
		default:
			continue
		}
		if document.ID != "" && !slices.ContainsFunc(documents, func(held changeplan.Document) bool { return held.ID == document.ID }) {
			documents = append(documents, document)
		}
	}
	return documents, nil
}

func (w *changeWork) DocumentBlocks(ctx context.Context, document string) ([]changeplan.DocumentBlock, error) {
	var artifact ArtifactV2
	found, err := w.read(ctx, "/api/v2/artifacts/"+url.PathEscape(document), url.Values{"include": {"text,blocks"}}, &artifact)
	if err != nil || !found || artifact.Markdown == nil || artifact.Blocks == nil {
		return nil, err
	}
	markdown := *artifact.Markdown
	var blocks []changeplan.DocumentBlock
	end := 0
	for _, block := range *artifact.Blocks {
		if block.From < end || block.From < 0 || block.To > len(markdown) || block.To < block.From {
			continue
		}
		end = block.To
		blocks = append(blocks, changeplan.DocumentBlock{ID: block.ID, Type: block.Type, Markdown: markdown[block.From:block.To]})
	}
	return blocks, nil
}
