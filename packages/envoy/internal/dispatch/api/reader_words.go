package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// reader_words.go serves the words a reader asked about: the words of their
// recorded word questions, Define uses among them (store.ReaderWords), which Define records
// (definitions.go). Rewrite and Define read them as part of the record (reviewer.BuildRecord).

// The refusals of GET /words beside its caller's and its page's.
var (
	readerUnnamedRefusal        = apicode.Refusal{Condition: apicode.ReaderUnnamed, Code: apicode.InvalidQuery}
	readerWordsForbiddenRefusal = apicode.Refusal{Condition: apicode.ReaderWordsOfAnotherPerson, Code: apicode.ReaderWordsForbidden}
)

// readerWordsQuery is GET /words's query: the reader, the person whose words are read, and the
// page.
type readerWordsQuery struct {
	pageQuery
	// Reader is the login of the person whose words are read.
	Reader string `query:"reader"`
}

// readsWordsOf reports whether a caller reads the recorded words of the person login: any agent's
// token reads any reader's, because an agent writes for the
// person who reads it, and a person signed in at a browser (human) reads their own alone. A person
// in person is a browser's caller; every bearer, a personal token included, is the credential an
// agent writes with.
func readsWordsOf(caller model.Actor, human bool, login string) bool {
	return !human || model.CanonicalLogin(caller.ID) == model.CanonicalLogin(login)
}

// getReaderWords is GET /words?reader=<login>: one page of the reader's words, the most recently
// asked first, and how many words they asked about. It serves the caller readsWordsOf lets read the
// reader's words, and refuses every other person, 403 READER_WORDS_FORBIDDEN.
func (s *server) getReaderWords(w http.ResponseWriter, r *http.Request) {
	actor, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	query := v2Query[readerWordsQuery](r)
	login := model.CanonicalLogin(strings.TrimSpace(query.Reader))
	if login == "" {
		writeError(w, r, apicode.InvalidQuery, "reader names the person whose words are read, by their login")
		return
	}
	if !readsWordsOf(actor, human, login) {
		writeError(w, r, apicode.ReaderWordsForbidden, "a person reads their own recorded words alone; an agent's token reads any reader's")
		return
	}
	visible, err := s.readerWordsVisibleTo(r.Context(), actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	words, total, err := s.deps.Store.ReaderWordsPage(r.Context(), login, time.Time{}, query.Limit, query.Offset, visible)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, newPage(words, total, query.pageQuery))
}

// readerWordsVisibleTo keeps a reader's words to those recorded from texts of the projects caller
// reads (store.ReaderWordsVisibility): a word a person asked about inside a private project
// reaches no caller who cannot read that project.
func (s *server) readerWordsVisibleTo(ctx context.Context, caller model.Actor) (store.ReaderWordsVisibility, error) {
	viewer, err := s.viewerOf(ctx, caller)
	if err != nil {
		return store.ReaderWordsVisibility{}, err
	}
	return store.ReaderWordsVisibility{Clause: access.ProjectClause("q.project", "$3"), Viewer: access.VisibilityArgument(viewer)}, nil
}
