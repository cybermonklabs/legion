package graph

import (
	"net/http"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var (
	readerUnnamedRefusal        = apicode.Refusal{Condition: apicode.ReaderUnnamed, Code: apicode.InvalidQuery}
	readerWordsForbiddenRefusal = apicode.Refusal{Condition: apicode.ReaderWordsOfAnotherPerson, Code: apicode.ReaderWordsForbidden}
)

type readerWordsQuery struct {
	core.PageQuery `dispatch:"private"`
	Reader         string `query:"reader"`
}

func readsWordsOf(caller model.Actor, human bool, login string) bool {
	return !human || model.CanonicalLogin(caller.ID) == model.CanonicalLogin(login)
}

func (s *Server) getReaderWords(w http.ResponseWriter, r *http.Request) {
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	query := core.V2Query[readerWordsQuery](r)
	login := model.CanonicalLogin(strings.TrimSpace(query.Reader))
	if login == "" {
		core.WriteError(w, r, apicode.InvalidQuery, "reader names the person whose words are read, by their login")
		return
	}
	if !readsWordsOf(actor, human, login) {
		core.WriteError(w, r, apicode.ReaderWordsForbidden, "a person reads their own recorded words alone; an agent's token reads any reader's")
		return
	}
	seen := store.WordsSeen{}
	if viewer, held := core.ViewerFrom(r.Context()); held && !access.SeesEveryRow(viewer) {
		seen = store.WordsSeen{Clause: core.DefinitionVisible, Viewer: access.VisibilityArgument(viewer)}
	}
	words, total, err := s.Deps.Store.ReaderWordsPage(r.Context(), login, time.Time{}, seen, query.Limit, query.Offset)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, core.NewPage(words, total, query.PageQuery))
}
