package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const fileUploadPreconditionText = core.FileReplacementText + " " + core.UploadPreconditionRefusalText

type projectArtifactsV2Query struct {
	core.PageQuery `dispatch:"private"`
	Issue          core.QueryFilter[string] `query:"issue"`
	Slug           string                   `query:"slug"`
	Reference      *string                  `query:"reference"`
	IncludeDeleted bool                     `query:"include_deleted"`
	Include        []string                 `query:"include,comma" enum:"text,blocks" renders:"text,blocks"`
}

type agentArtifactsV2Query struct {
	core.PageQuery `dispatch:"private"`
	Slug           string `query:"slug"`
}

var agentArtifactListAuthority = core.AuthorityRuleForAPI{
	Where: core.AuthorityWhereForAPI{In: core.PartQueryForAPI, Name: "slug"}, Absent: true, Scopes: core.RouteScopeSet{model.ScopePerson},
}

func (s *Server) listAgentArtifactsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[agentArtifactsV2Query](r)
	var shape core.ReadShape
	shape.Given("slug", query.Slug != "")
	shape.Page(query.PageQuery)
	core.NoteReadShape(r.Context(), shape)
	if query.Slug == "" {
		if _, ok := s.ActingPersonWithCredential(w, r); !ok {
			return
		}
	}
	session, err := core.RequestSessionID(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var list core.ArtifactList
	list.Where("session_id = " + list.Argument(session))
	if query.Slug != "" {
		list.Where("slug = " + list.Argument(query.Slug))
	}
	s.AnswerArtifactList(w, r, list, query.PageQuery, nil)
}

func (s *Server) listProjectArtifactsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[projectArtifactsV2Query](r)
	var shape core.ReadShape
	shape.List("include", query.Include)
	shape.Flag("include_deleted", query.IncludeDeleted)
	shape.Given("issue", query.Issue.Set)
	shape.Given("reference", query.Reference != nil)
	shape.Given("slug", query.Slug != "")
	shape.Page(query.PageQuery)
	core.NoteReadShape(r.Context(), shape)
	key := r.PathValue("key")
	if _, err := s.LoadProject(r.Context(), s.Deps.Store.Pool, key); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var list core.ArtifactList
	list.Where("project_key = " + list.Argument(key))
	list.Where("not is_primary")
	switch {
	case query.Issue.None:
		list.Where("issue_key is null")
		list.Where("session_id is null")
	case query.Issue.Set:
		list.Where("issue_key = " + list.Argument(query.Issue.Value))
	}
	if query.Reference == nil {
		list.BySlugOrStanding(query.Slug)
	} else {
		list.Standing()
		placeholder := list.Argument(*query.Reference)
		list.Where("(id::text = " + placeholder + " or slug = " + placeholder + " or name = " + placeholder + ")")
		if query.Slug != "" {
			list.BySlugOrStanding(query.Slug)
		}
	}
	if !query.IncludeDeleted {
		list.Live()
	}
	s.AnswerArtifactList(w, r, list, query.PageQuery, query.Include)
}

func (s *Server) uploadProjectArtifactV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if _, err := s.LoadProject(r.Context(), s.Deps.Store.Pool, key); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.UploadArtifactV2(w, r, core.ArtifactTarget{Project: key})
}

func (s *Server) uploadAgentArtifactV2(w http.ResponseWriter, r *http.Request) {
	session, err := core.RequestSessionID(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.UploadArtifactV2(w, r, core.ArtifactTarget{Session: session})
}
