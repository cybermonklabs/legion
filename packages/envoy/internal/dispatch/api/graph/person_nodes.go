package graph

import (
	"net/http"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/ownhistory"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

func (s *Server) listPersonNodes(w http.ResponseWriter, r *http.Request) {
	credential, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	caller, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	limit, offset, err := ownhistory.Page(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	read, shown, err := s.ReadPersonNodes(r.Context(), caller, credential, r.PathValue("login"), nil, limit, offset)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !shown {
		core.WriteError(w, r, apicode.NotFound, "not found")
		return
	}
	core.PersonNodeTitleTrees(read.Rows, texttrees.Wanted(r))
	core.WriteJSON(w, http.StatusOK, read)
}

type personNodesV2Query struct {
	core.PageQuery `dispatch:"private"`
	Person         *string  `query:"person"`
	Project        []string `query:"project"`
}

func (s *Server) listPersonNodesV2(w http.ResponseWriter, r *http.Request) {
	credential, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	caller, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	query := core.V2Query[personNodesV2Query](r)
	if query.Person == nil || strings.TrimSpace(*query.Person) == "" {
		core.WriteError(w, r, apicode.InvalidQuery, "person is required: the login of the person whose nodes this lists")
		return
	}
	projects := []string{}
	for _, value := range query.Project {
		project := strings.TrimSpace(value)
		if !core.ProjectKeyPattern.MatchString(project) {
			core.WriteError(w, r, apicode.InvalidProject, core.ProjectKeyProblem("project", project))
			return
		}
		if !slices.Contains(projects, project) {
			projects = append(projects, project)
		}
	}
	read, _, err := s.ReadPersonNodes(r.Context(), caller, credential, *query.Person, projects, query.Limit, query.Offset)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.PersonNodeTitleTrees(read.Rows, texttrees.Wanted(r))
	core.WriteJSON(w, http.StatusOK, core.NewPage(read.Rows, read.Total, query.PageQuery))
}
