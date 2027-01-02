package nodelist

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	ops "github.com/sjawhar/envoy/dispatchops/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const documentsNamed = `
	select a.id::text, coalesce(a.ref_key, ''), a.name, a.issue_key, coalesce(a.project_key, ''), a.session_id, a.slug, a.kind, a.is_primary
	from artifacts a
	where a.id in (
		select id from artifacts where ref_key = any($1::text[])
		union
		select id from artifacts where id = any($2::uuid[])
		union
		select owned.id from unnest($3::text[], $4::text[]) named (project, slug)
		join artifacts owned on owned.project_key = named.project and owned.slug = named.slug and owned.issue_key is null
	)`

type documentKey struct{ refKey, id, project, slug string }

func (r row) document() (key documentKey, block string, held bool) {
	if !r.resolved() || r.kind() == graphstore.KindArtifact {
		return documentKey{}, "", false
	}
	if r.target.Kind == refs.BlockNodeKind {
		refKey, block, found := strings.Cut(r.target.ID, "#")
		return documentKey{refKey: refKey}, block, found
	}
	if parent := r.name.Node.Parent; parent != nil && parent.Kind == graphstore.KindArtifact {
		return documentKey{id: parent.ID}, "", true
	}
	if ref, ok := text.ParseRef(r.name.Node.Ref, text.Origins{}); ok && ref.Project != "" && ref.Document != "" {
		return documentKey{project: ref.Project, slug: ref.Document}, "", true
	}
	return documentKey{}, "", false
}

func (read reading) documents(ctx context.Context, rows []row, items []ops.Node) error {
	refKeys, ids, projects, slugs := []string{}, []string{}, []string{}, []string{}
	for index, r := range rows {
		items[index].Document = r.holder
		switch key, _, held := r.document(); {
		case !held || r.holder != nil:
		case key.refKey != "":
			refKeys = append(refKeys, key.refKey)
		case key.id != "":
			ids = append(ids, key.id)
		default:
			projects, slugs = append(projects, key.project), append(slugs, key.slug)
		}
	}
	if len(refKeys)+len(ids)+len(projects) == 0 {
		return nil
	}
	found, err := read.StoreOf(ctx).Pool.Query(ctx, documentsNamed, refKeys, ids, projects, slugs)
	if err != nil {
		return fmt.Errorf("read the documents of nodes: %w", err)
	}
	defer found.Close()
	documents := map[documentKey]ops.Document{}
	for found.Next() {
		var id, refKey, name, project, slug, kind string
		var issue, session *string
		var primary bool
		if err := found.Scan(&id, &refKey, &name, &issue, &project, &session, &slug, &kind, &primary); err != nil {
			return fmt.Errorf("scan the document of a node: %w", err)
		}
		document := ops.Document{ArtifactID: id, Address: refs.ArtifactRef(issue, project, session, slug, kind, primary), Name: name}
		documents[documentKey{refKey: refKey}] = document
		documents[documentKey{id: id}] = document
		if issue == nil {
			documents[documentKey{project: project, slug: slug}] = document
		}
	}
	if err := found.Err(); err != nil {
		return fmt.Errorf("read the documents of nodes: %w", err)
	}
	for index, r := range rows {
		key, block, held := r.document()
		if document, known := documents[key]; held && known && r.holder == nil {
			document.BlockID = block
			items[index].Document = &document
		}
	}
	return nil
}

func hrefOf(address string, issue *string) string {
	ref, ok := text.ParseRef(address, text.Origins{})
	fragment := ""
	if !ok {
		// No reference names a block of a conversation's file, so text.ParseRef reads the file alone.
		file, block, _ := strings.Cut(address, "#")
		if ref, ok = text.ParseRef(file, text.Origins{}); !ok || ref.Session == "" {
			return issuePage(issue)
		}
		fragment = "#" + block
	}
	kind := ref.Kind
	if kind == refs.BlockNodeKind {
		kind, fragment = graphstore.KindArtifact, "#b-"+text.EncodeBlockID(ref.Block)
		if ref.Item != "" {
			kind = ref.Item
		}
	}
	switch kind {
	case graphstore.KindArtifact:
		switch {
		case ref.Session != "":
			return "/agents/" + url.PathEscape(ref.Session) + "/artifacts/" + url.PathEscape(ref.ID) + fragment
		case ref.IssueKey == "":
			return projectDocumentPage(ref.Project, ref.ID) + fragment
		case ref.ID == "spec":
			return issuePage(&ref.IssueKey) + "/spec" + fragment
		}
		return issuePage(&ref.IssueKey) + "/artifacts/" + url.PathEscape(ref.ID) + fragment
	case graphstore.KindAsk, graphstore.KindComment, graphstore.KindMessage:
		if ref.Document != "" {
			return projectDocumentPage(ref.Project, ref.Document) + "?" + kind + "=" + url.QueryEscape(ref.ID) + fragment
		}
		return issuePage(&ref.IssueKey) + "/" + kind + "s/" + url.PathEscape(ref.ID) + fragment
	case "component":
		return "/projects/" + url.PathEscape(ref.Project) + "/architecture?component=" + url.QueryEscape(ref.ID)
	case graphstore.KindIssue:
		return issuePage(&ref.IssueKey)
	}
	return issuePage(issue)
}

func issuePage(key *string) string {
	if key == nil || *key == "" {
		return ""
	}
	return "/issues/" + url.PathEscape(*key)
}

func projectDocumentPage(project, slug string) string {
	return "/projects/" + url.PathEscape(project) + "/documents/" + url.PathEscape(slug)
}
