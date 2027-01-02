package github

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/dispatchops/snippets"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	dispatchgithub "github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/reponame"
)

type gitHubSnippetQuery struct {
	Blob string `query:"blob" required:"true"`
	From int    `query:"from" required:"true" min:"1" max:"2147483647"`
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

// SnippetOperations binds the operation of the snippets to a handler that runs on the server that server
// answers.
func SnippetOperations(server func() *core.Server) []routing.Binding {
	return []routing.Binding{routing.Bind(snippets.Read, func(ctx context.Context, in *snippets.ReadInput) (*snippets.Answer, error) {
		owner, name, err := reponame.Key(in.Repo)
		if err != nil {
			return nil, apicode.Refuse(apicode.InvalidRepository, "%v", err)
		}
		callers := in.Callers()
		admitted, human, err := callers.Admitted()
		if err != nil {
			return nil, err
		}
		query := gitHubSnippetQuery{Blob: in.Blob, From: in.From}
		if in.To.Set {
			query.To = &in.To.Value
		}
		request, _ := routing.RequestOf(ctx)
		return Of(server()).readSnippet(ctx, request.Writer(), snippetCaller{
			human: human,
			viewer: func(ctx context.Context) (model.Viewer, error) {
				viewer, err := callers.Viewer(ctx)
				if err != nil {
					return model.Viewer{}, err
				}
				return viewer.(model.Viewer), nil
			},
			principal: func() (auth.Principal, bool, error) {
				principal, verified, _, err := callers.Principal(admitted.(model.Actor).ID)
				if err != nil {
					return auth.Principal{}, false, err
				}
				return principal.(auth.Principal), verified, nil
			},
		}, owner+"/"+name, query)
	}, routing.Hooks{})}
}

type snippetCaller struct {
	human     bool
	viewer    func(context.Context) (model.Viewer, error)
	principal func() (principal auth.Principal, verified bool, err error)
}

func (s *Server) getRepositorySnippet(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", snippets.CacheControl)
	owner, name, err := reponame.Path(r.PathValue("owner"), r.PathValue("repo"))
	if err != nil {
		s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidRepository, "%v", err))
		return
	}
	caller, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	answer, err := s.readSnippet(r.Context(), w, snippetCaller{
		human:  human,
		viewer: func(ctx context.Context) (model.Viewer, error) { return s.ViewerAt(ctx, caller) },
		principal: func() (auth.Principal, bool, error) {
			principal, verified, _, err := s.BrowserPrincipal(r, caller.ID)
			return principal, verified, err
		},
	}, owner+"/"+name, core.V2Query[gitHubSnippetQuery](r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if answer.Body.Snippet != nil {
		w.Header().Set(contracts.GitHubSnippetRepositoryIDHeader, answer.RepositoryID)
		w.Header().Set(contracts.GitHubSnippetValidityMSHeader, answer.ValidityMS)
	}
	routing.WriteJSON(w, http.StatusOK, answer.Body)
}

func (s *Server) readSnippet(ctx context.Context, w http.ResponseWriter, caller snippetCaller, repository string, query gitHubSnippetQuery) (*snippets.Answer, error) {
	none := &snippets.Answer{CacheControl: snippets.CacheControl}
	segments, first, last, err := query.lines()
	if err != nil {
		return nil, err
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, err
	}
	viewer, err := caller.viewer(ctx)
	if err != nil {
		return nil, err
	}
	stop := core.AuthTimeOf(ctx).Span()
	named, err := issues.ProjectsNameRepository(ctx, pool, viewer.Sees, repository)
	stop()
	if err != nil {
		return nil, err
	}
	if !named {
		return none, nil
	}
	owner, name, _ := strings.Cut(repository, "/")
	warn := func(message string, err error) {
		if !gitHubSnippetUnreadable(err) && !accesslog.ClosedByClient(w, err) {
			slog.Warn(message, append([]any{"repository", repository, "blob", query.Blob}, apirefusal.LogFields(err)...)...)
		}
	}
	reader, as, err := s.snippetReader(ctx, w, caller)
	if err != nil {
		warn("dispatch: the linked reader of a GitHub snippet could not be read, so it reads public source only", err)
		reader, as = dispatchgithub.Reader{}, githubapp.Credential{}
	}
	authority, err := snippetAuthority(ctx, pool, repository, reader)
	if err != nil {
		return nil, err
	}
	if verdict, _ := dispatchgithub.Judge(authority.State); verdict == dispatchgithub.Deny {
		return none, nil
	}
	httpanswer.DeclareReadBound(w, snippetReadBound)
	file, err := s.GithubSnippets.Read(ctx, s.Deps.GitHub, pool, reader, as, authority.Generation, owner, name, query.Blob, segments)
	if err != nil {
		warn("dispatch: the file of a GitHub snippet could not be read", err)
		return none, nil
	}
	lines, held := gitHubSnippetLinesOf(file.Content, first, last)
	if !held {
		return none, nil
	}
	var grant dispatchgithub.Grant
	generation, askUntil := authority.Generation, authority.Now.Add(dispatchgithub.SnippetReadTimeout)
	for checks := 0; ; checks++ {
		reader, err = s.currentSnippetReader(ctx, reader)
		if err != nil {
			warn("dispatch: the linked reader of a GitHub snippet could not be read again before its lines were answered", err)
			return none, nil
		}
		authority, err = snippetAuthority(ctx, pool, repository, reader)
		if err != nil {
			return nil, err
		}
		if authority.Generation != generation && authority.Now.Before(askUntil) {
			generation, checks = authority.Generation, 0
		}
		verdict, evidence := dispatchgithub.Judge(authority.State)
		if verdict == dispatchgithub.Serve && file.RepositoryID != authority.RepositoryID {
			verdict = dispatchgithub.Deny
		}
		if verdict == dispatchgithub.Serve {
			grant = evidence
			break
		}
		if verdict == dispatchgithub.Deny || checks >= 2 {
			return none, nil
		}
		httpanswer.DeclareReadBound(w, snippetReadBound)
		endWait := s.TimeGitHubSnippetWait(snippetWaitRecheck)
		err = s.recheckSnippetAuthority(ctx, pool, repository, owner, name, reader, as, verdict)
		endWait()
		if err != nil {
			warn("dispatch: the authority of a GitHub snippet's repository could not be checked again", err)
			return none, nil
		}
	}
	return &snippets.Answer{
		CacheControl: snippets.CacheControl,
		RepositoryID: strconv.FormatInt(authority.RepositoryID, 10),
		ValidityMS:   strconv.FormatInt(grant.Validity(authority.Now).Milliseconds(), 10),
		Body:         snippets.GitHubSnippetAnswer{Snippet: &snippets.GitHubSnippetLines{Commit: file.Commit, Path: file.Path, Lines: lines}},
	}, nil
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
