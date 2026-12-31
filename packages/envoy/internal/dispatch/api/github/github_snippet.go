package github

import (
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"unicode"

	"strconv"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubauthority"
	"github.com/sjawhar/envoy/internal/dispatch/issues"
	"github.com/sjawhar/envoy/internal/dispatch/reponame"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/connwait"
)

type gitHubSnippetQuery struct {
	Blob string `query:"blob"`
	From int    `query:"from" min:"1" max:"2147483647"`
	To   *int   `query:"to" min:"1" max:"2147483647"`
}

const gitHubSnippetBlobMax = 4096 + 256

func (query gitHubSnippetQuery) lines() (segments []string, first, last int, err error) {
	invalid := func() error {
		return core.Errorf(apicode.InvalidQuery, "blob must name a ref and a file of the repository, "+
			"as a link names them after blob/: 2 or more /-separated names, none empty, . or .., within %d bytes, "+
			"with no control character", gitHubSnippetBlobMax)
	}
	if len(query.Blob) > gitHubSnippetBlobMax || strings.ContainsFunc(query.Blob, unicode.IsControl) {
		return nil, 0, 0, invalid()
	}
	segments = strings.Split(query.Blob, "/")
	if len(segments) < 2 ||
		slices.ContainsFunc(segments, func(name string) bool { return name == "" || name == "." || name == ".." }) {
		return nil, 0, 0, invalid()
	}
	if query.From < 1 {
		return nil, 0, 0, core.Errorf(apicode.InvalidQuery, "from must name the first line, counted from 1")
	}
	last = query.From
	if query.To != nil {
		last = *query.To
	}
	if last < query.From {
		return nil, 0, 0, core.Errorf(apicode.InvalidQuery, "to must be from or a later line")
	}
	return segments, query.From, last, nil
}

type gitHubSnippetAnswer struct {
	Snippet *gitHubSnippetLines `json:"snippet"`
}

type gitHubSnippetLines struct {
	Commit string   `json:"commit"`
	Path   string   `json:"path"`
	Lines  []string `json:"lines"`
}

func (s *Server) getGitHubSnippet(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	caller, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	owner, name, err := reponame.Path(r.PathValue("owner"), r.PathValue("repo"))
	if err != nil {
		s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidRepository, "%v", err))
		return
	}
	query := core.V2Query[gitHubSnippetQuery](r)
	segments, first, last, err := query.lines()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	repository := strings.ToLower(owner + "/" + name)
	viewer, err := s.ViewerAt(r.Context(), caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	stop := core.AuthTimeOf(r.Context()).Span()
	named, err := issues.ProjectsNameRepository(r.Context(), pool, viewer.Sees, repository)
	stop()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !named {
		core.WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{})
		return
	}
	owner, name, _ = strings.Cut(repository, "/")
	warn := func(message string, err error) {
		if !gitHubSnippetUnreadable(err) && !accesslog.ClosedByClient(w, err) {
			slog.Warn(message, append([]any{"repository", repository, "blob", query.Blob}, apirefusal.LogFields(err)...)...)
		}
	}
	withoutLines := func(message string, err error) {
		if _, refused := connwait.Refused(err); refused {
			s.WriteHandlerError(w, r, err)
			return
		}
		warn(message, err)
		core.WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{})
	}
	reader, as, err := s.snippetReader(r, caller, human)
	if _, refused := connwait.Refused(err); refused {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err != nil {
		warn("dispatch: the linked reader of a GitHub snippet could not be read, so it reads public source only", err)
		reader, as = githubauthority.Reader{}, githubapp.Credential{}
	}
	backing := store.GitHubSnippets{Pool: pool}
	authority, err := snippetAuthority(r.Context(), backing, repository, reader)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if verdict, _ := githubauthority.Judge(authority.State); verdict == githubauthority.Deny {
		core.WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{})
		return
	}
	file, err := s.GithubSnippets.Read(r.Context(), s.Deps.GitHub, pool, reader, as, authority.Generation, owner, name, query.Blob, segments)
	if err != nil {
		withoutLines("dispatch: the file of a GitHub snippet could not be read", err)
		return
	}
	lines, held := gitHubSnippetLinesOf(file.Content, first, last)
	if !held {
		core.WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{})
		return
	}
	var grant githubauthority.Grant
	for checks := 0; ; checks++ {
		reader, err = s.currentSnippetReader(r.Context(), reader)
		if err != nil {
			withoutLines("dispatch: the linked reader of a GitHub snippet could not be read again before its lines were answered", err)
			return
		}
		authority, err = snippetAuthority(r.Context(), backing, repository, reader)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		verdict, evidence := githubauthority.Judge(authority.State)
		if verdict == githubauthority.Serve {
			grant = evidence
			break
		}
		if verdict == githubauthority.Deny || checks >= 2 {
			core.WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{})
			return
		}
		endWait := s.TimeGitHubSnippetWait(snippetWaitRecheck)
		err = s.recheckSnippetAuthority(r.Context(), pool, repository, owner, name, reader, as, verdict)
		endWait()
		if err != nil {
			withoutLines("dispatch: the authority of a GitHub snippet's repository could not be checked again", err)
			return
		}
	}
	w.Header().Set(contracts.GitHubSnippetRepositoryIDHeader, strconv.FormatInt(authority.RepositoryID, 10))
	w.Header().Set(contracts.GitHubSnippetValidityMSHeader, strconv.FormatInt(grant.Validity(authority.Now).Milliseconds(), 10))
	core.WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{Snippet: &gitHubSnippetLines{Commit: file.Commit, Path: file.Path, Lines: lines}})
}

func gitHubSnippetLinesOf(content string, first, last int) ([]string, bool) {
	if last > len(content) {
		return nil, false
	}
	lines := make([]string, 0, last-first+1)
	rest := content
	for number := 1; number <= last; number++ {
		if rest == "" {
			return nil, false
		}
		line := rest
		if end := strings.IndexByte(rest, '\n'); end >= 0 {
			line, rest = rest[:end], rest[end+1:]
		} else {
			rest = ""
		}
		if number >= first {
			lines = append(lines, strings.TrimSuffix(line, "\r"))
		}
	}
	return lines, true
}

func gitHubSnippetUnreadable(err error) bool {
	return errors.Is(err, githubapp.ErrNoAppKey) || errors.Is(err, githubapp.ErrNoInstallation) ||
		errors.Is(err, githubapp.ErrNoBranch) || errors.Is(err, githubapp.ErrRepositoryUnreadable) ||
		errors.Is(err, core.ErrGitHubSnippetUndrawable)
}
