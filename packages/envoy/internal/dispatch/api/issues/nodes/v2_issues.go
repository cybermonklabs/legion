package nodes

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type issueCollaboratorsV2Query struct {
	core.PageQuery `dispatch:"private"`
}

type collaboratorV2 struct {
	Kind      string              `json:"kind" enum:"user,session"`
	Login     string              `json:"login,omitempty"`
	SessionID string              `json:"session_id,omitempty"`
	Title     *string             `json:"title,omitempty"`
	Reasons   []string            `json:"reasons" enum:"assignee,claimed,posted,answered"`
	LastAt    *string             `json:"last_at"`
	Legion    *CollaboratorLegion `json:"legion,omitempty"`
}

type issueCollaboratorsV2 struct {
	core.Page[collaboratorV2] `dispatch:"private"`
	IssueKey                  string `json:"issue_key"`
	LegionRegistry            string `json:"legion_registry" enum:"ok,unavailable"`
}

type IssueDecisionsV2 struct {
	core.Page[displaymodel.Decision] `dispatch:"private"`
	Document                         *string                 `json:"document"`
	OpenQuestions                    *[]displaymodel.AskV2   `json:"open_questions,omitempty"`
	Entries                          *[]decisionEntry        `json:"entries,omitempty"`
	IndexOwed                        *displaymodel.IndexOwed `json:"index_owed,omitempty"`
}

type issueReferencesV2Query struct {
	core.PageQuery `dispatch:"private"`
	Relation       []string `query:"relation,comma" enum:"members,links,linked_from,mentions_out,mentions_in"`
}

func (query issueReferencesV2Query) relations() ([]string, error) {
	if len(query.Relation) == 0 {
		return []string{"members"}, nil
	}
	named := slices.DeleteFunc([]string{"members", "links", "linked_from", "mentions_out", "mentions_in"}, func(relation string) bool {
		return !slices.Contains(query.Relation, relation)
	})
	if len(named) > 1 && slices.ContainsFunc(named, isMentionList) {
		return nil, core.Errorf(apicode.InvalidQuery, "relation must name mentions_out or mentions_in alone: a mention list is read with no other list")
	}
	return named, nil
}

func isMentionList(relation string) bool {
	return relation == "mentions_out" || relation == "mentions_in"
}

type listedReferenceV2 struct {
	relation string
	link     refs.SummaryLink
}

type referenceRowV2 struct {
	Relation string `json:"relation" enum:"members,links,linked_from,mentions_out,mentions_in"`
	model.ReferenceLink
	Artifact       *documentkit.ArtifactV2  `json:"artifact"`
	NameTree       displaymodel.DisplayTree `json:"name_tree,omitempty"`
	AlsoReferences bool                     `json:"also_references,omitempty"`
}

type referenceSummaryV2Query struct {
	Mentions bool `query:"mentions" default:"true"`
}

type referenceSummaryV2 struct {
	Links      referenceDirectionV2 `json:"links"`
	LinkedFrom referenceDirectionV2 `json:"linked_from"`
}

type referenceDirectionV2 struct {
	Deliberate []referenceSummaryRowV2 `json:"deliberate"`
	Mentions   *newestMentionsV2       `json:"mentions"`
}

type newestMentionsV2 struct {
	core.Page[referenceSummaryRowV2]
	TotalIsLeast bool `json:"total_is_least,omitempty"`
}

type referenceSummaryRowV2 struct {
	model.ReferenceLink
	NameTree       displaymodel.DisplayTree `json:"name_tree,omitempty"`
	AlsoReferences bool                     `json:"also_references,omitempty"`
}

var referenceRowsV2Statement = `
	select ` + docs.ArtifactColumns + `, latest.number, latest.written_at, latest.size, ` + model.KeptVersionCount + `
	from artifacts` + docs.ArtifactDeletionJoin + `
	join lateral (
		select v.number, v.created_at as written_at, ` + versions.SizeOf("v") + ` as size
		from artifact_versions v where v.artifact_id = artifacts.id order by v.number desc limit 1
	) latest on true
	where artifacts.id = any($1::uuid[])`

func loadReferenceRowsV2(ctx context.Context, q core.Queryer, ids []string) (map[string]documentkit.ArtifactV2, error) {
	documents := make(map[string]documentkit.ArtifactV2, len(ids))
	if len(ids) == 0 {
		return documents, nil
	}
	rows, err := q.Query(ctx, referenceRowsV2Statement, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var head documentkit.ArtifactHead
		artifact, err := docs.ScanArtifact(rows, &head.Number, &head.WrittenAt, &head.Size, &head.Count)
		if err != nil {
			return nil, err
		}
		documents[artifact.ID] = documentkit.NewArtifactV2(ctx, artifact, head)
	}
	return documents, rows.Err()
}

func (s *Server) issueReferencePageV2(ctx context.Context, who model.Actor, key string, relations []string, page core.PageQuery) (core.Page[listedReferenceV2], error) {
	if isMentionList(relations[0]) {
		links, total, err := s.closureMentions(ctx, who, key, relations[0] == "mentions_in", page)
		listed := make([]listedReferenceV2, len(links))
		for index, link := range links {
			listed[index] = listedReferenceV2{relation: relations[0], link: link}
		}
		return core.Page[listedReferenceV2]{Items: listed, Total: total, Limit: page.Limit, Offset: page.Offset}, err
	}
	closure, err := s.issueClosure(ctx, who, key)
	if err != nil {
		return core.Page[listedReferenceV2]{}, err
	}
	return core.PageOf(issueReferenceRowsV2(closure, relations), page), nil
}

func issueReferenceRowsV2(closure refs.References, relations []string) []listedReferenceV2 {
	var listed []listedReferenceV2
	for _, relation := range relations {
		links := closure.Links
		if relation == "linked_from" {
			links = closure.LinkedFrom
		}
		for _, link := range links {
			if relation != "members" || link.Node.Kind == "artifact" {
				listed = append(listed, listedReferenceV2{relation: relation, link: refs.SummaryLink{ReferenceLink: link}})
			}
		}
	}
	return listed
}

func referenceRowsV2(ctx context.Context, q core.Queryer, listed []listedReferenceV2, trees bool) ([]referenceRowV2, error) {
	rows := make([]referenceRowV2, len(listed))
	var documentRows []int
	var ids []string
	for index, reference := range listed {
		rows[index].Relation, rows[index].ReferenceLink = reference.relation, reference.link.ReferenceLink
		rows[index].AlsoReferences = reference.link.AlsoReferences
		if (reference.relation == "links" || reference.relation == "members") && reference.link.Node.Kind == "artifact" {
			documentRows = append(documentRows, index)
			ids = append(ids, reference.link.Node.ID)
		}
	}
	texttrees.ShapeBuilt(trees, func(reader *texttrees.Reader) {
		for index := range rows {
			reader.TextIn(graphkit.GraphTextMode(rows[index].Node), &rows[index].NameTree, rows[index].Name)
		}
	})
	documents, err := loadReferenceRowsV2(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	for _, index := range documentRows {
		document, ok := documents[rows[index].Node.ID]
		if !ok {
			return nil, fmt.Errorf("reference target %q disappeared while loading closure", rows[index].Node.ID)
		}
		rows[index].Artifact = &document
	}
	return rows, nil
}

func (s *Server) listIssueCollaboratorsV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	collaborators, err := s.issueCollaboratorsOf(r.Context(), key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	rows := make([]collaboratorV2, 0, len(collaborators.People)+len(collaborators.Agents))
	for _, person := range collaborators.People {
		rows = append(rows, collaboratorV2{Kind: person.Kind, Login: person.Login, Reasons: person.Reasons, LastAt: person.LastAt})
	}
	for _, agent := range collaborators.Agents {
		rows = append(rows, collaboratorV2{
			Kind: agent.Kind, SessionID: agent.SessionID, Title: agent.Title, Reasons: agent.Reasons, LastAt: agent.LastAt,
			Legion: agent.Legion,
		})
	}
	routing.WriteJSON(w, http.StatusOK, issueCollaboratorsV2{
		Page:           core.PageOf(rows, core.V2Query[issueCollaboratorsV2Query](r).PageQuery),
		IssueKey:       key,
		LegionRegistry: collaborators.LegionRegistry,
	})
}

func issueReferencesV2ETag(relations string, answer core.Page[referenceRowV2]) (string, error) {
	encoded, err := json.Marshal(answer)
	if err != nil {
		return "", fmt.Errorf("hash the %s page of an issue's references: %w", relations, err)
	}
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "version=v2\nrelation=%s\n", relations)
	_, _ = hash.Write(encoded)
	return `"` + hex.EncodeToString(hash.Sum(nil)) + `"`, nil
}

func (s *Server) listIssueReferencesV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[issueReferencesV2Query](r)
	relations, err := query.relations()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	named := strings.Join(relations, ",")
	var shape core.ReadShape
	shape.Page(query.PageQuery)
	shape.Members = append(shape.Members, core.ReadShapeMember{Name: "offset", Value: strconv.Itoa(query.Offset)},
		core.ReadShapeMember{Name: "relation", Value: named})
	core.NoteReadShape(r.Context(), shape)
	key := r.PathValue("key")
	if !isMentionList(relations[0]) && !s.RequireIssueV2(w, r, key) {
		return
	}
	listed, err := s.issueReferencePageV2(r.Context(), s.RequestReader(r), key, relations, query.PageQuery)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	rows, err := referenceRowsV2(r.Context(), s.Deps.Store.Pool, listed.Items, texttrees.Wanted(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer := core.Page[referenceRowV2]{Items: rows, Total: listed.Total, Limit: listed.Limit, Offset: listed.Offset}
	etag, err := issueReferencesV2ETag(named, answer)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if core.AnswerNotModified(w, r, etag) {
		return
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) getIssueReferenceSummaryV2(w http.ResponseWriter, r *http.Request) {
	mentions := core.V2Query[referenceSummaryV2Query](r).Mentions
	shape := core.ReadShape{Members: []core.ReadShapeMember{{Name: "relation", Value: "summary"}}}
	if !mentions {
		shape.Members = append(shape.Members, core.ReadShapeMember{Name: "mentions", Value: "false"})
	}
	core.NoteReadShape(r.Context(), shape)
	answer, err := s.readReferenceSummaryV2(r.Context(), s.RequestReader(r), r.PathValue("key"), mentions)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	texttrees.ShapeBuilt(texttrees.Wanted(r), func(reader *texttrees.Reader) {
		for _, direction := range [...]referenceDirectionV2{answer.Links, answer.LinkedFrom} {
			shapeSummaryNames(reader, direction.Deliberate)
			if direction.Mentions != nil {
				shapeSummaryNames(reader, direction.Mentions.Items)
			}
		}
	})
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) readReferenceSummaryV2(ctx context.Context, who model.Actor, issueKey string, mentions bool) (referenceSummaryV2, error) {
	if !mentions {
		out, in, err := s.closureDeliberate(ctx, who, issueKey)
		return referenceSummaryV2{
			Links:      referenceDirectionV2{Deliberate: newReferenceSummaryRowsV2(out)},
			LinkedFrom: referenceDirectionV2{Deliberate: newReferenceSummaryRowsV2(in)},
		}, err
	}
	out, in, err := s.closureSummary(ctx, who, issueKey)
	return referenceSummaryV2{Links: newReferenceDirectionV2(out), LinkedFrom: newReferenceDirectionV2(in)}, err
}

func shapeSummaryNames(reader *texttrees.Reader, rows []referenceSummaryRowV2) {
	for index := range rows {
		reader.TextIn(graphkit.GraphTextMode(rows[index].Node), &rows[index].NameTree, rows[index].Name)
	}
}

func newReferenceDirectionV2(links refs.DirectionSummary) referenceDirectionV2 {
	return referenceDirectionV2{
		Deliberate: newReferenceSummaryRowsV2(links.Deliberate),
		Mentions: &newestMentionsV2{
			Page:         core.Page[referenceSummaryRowV2]{Items: newReferenceSummaryRowsV2(links.Mentions), Total: links.MentionCount, Limit: summaryMentions},
			TotalIsLeast: links.CountIsLeast,
		},
	}
}

func newReferenceSummaryRowsV2(links []refs.SummaryLink) []referenceSummaryRowV2 {
	listed := make([]referenceSummaryRowV2, len(links))
	for index, link := range links {
		listed[index] = referenceSummaryRowV2{ReferenceLink: link.ReferenceLink, AlsoReferences: link.AlsoReferences}
	}
	return listed
}
