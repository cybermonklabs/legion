package github

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"unicode"

	"strconv"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	dispatchgithub "github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/issues"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/reponame"
)

type gitHubSnippetQuery struct {
	Blob string `query:"blob" required:"true"`
	From int    `query:"from" required:"true" min:"1" max:"2147483647"`
	To   *int   `query:"to" min:"1" max:"2147483647"`
}

type snippetsQuery struct {
	Repo string `query:"repo" required:"true"`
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

type gitHubSnippetAnswer struct {
	Snippet *gitHubSnippetLines `json:"snippet"`
}

type gitHubSnippetLines struct {
	Commit string   `json:"commit"`
	Path   string   `json:"path"`
	Lines  []string `json:"lines"`
}

func gitHubSnippetOwnerRules() []ownerrule.Rule {
	return []ownerrule.Rule{
		dispatchgithub.OwnerReadsSnippetAuthority, dispatchgithub.OwnerClaimsSnippetRead,
		dispatchgithub.OwnerReadsSnippetCache, dispatchgithub.OwnerPublishesSnippetRead, dispatchgithub.OwnerReadsOwnTokens,
	}
}

var gitHubSnippetReadClass = routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory,
	WriteNote: "Writes only GitHub file/ref caches, visibility decisions, repository generations, reader proofs and finite read claims, which cache GitHub state and change no Dispatch project or document, " +
		"and, for a verified browser person whose linked GitHub account's access token has expired, that token's refresh in github_connections (github.Connections.Refresh): " +
		"the claim of the connection, then the rotated sealed token pair, reconnect_required with both tokens removed, or the claim's release where GitHub spent nothing. " +
		"No read-only token reaches the refresh: snippetConnection links a verified browser person's account alone."}

const gitHubSnippetReadText = "Read the lines of a GitHub file link as snippet {commit, path, lines}, or snippet null. " +
	"blob contains the ref and path. A ref of " + commitid.Words + ", names a commit, and uppercase digits are read as lowercase. Other refs use the shortest " +
	"split that resolves to a commit containing the file, including branch names with slashes. " +
	"One GraphQL request resolves all candidates and reads repository identity, visibility and file bytes together. " +
	"from and to count lines from 1. Omit to for one line. " +
	"Every request first requires a visible Dispatch project that names this repository. Project metadata is only a filter. " +
	"PUBLIC requires GitHub-confirmed public visibility. PRIVATE and INTERNAL also require a verified browser principal " +
	"with a linked GitHub account and a current proof under that user's token. Machine and header identities are public-only. " +
	"Missing visibility grants nothing. Immutable bytes use a shared bounded PostgreSQL cache, independently of authority. " +
	"Branches stay fresh for 15 seconds. Durable claims share cold reads and authority rechecks across processes. " +
	"Visibility lasts 24 hours. Private proofs last one hour at most, capped by token expiry. Invalidation generations end older evidence. " +
	"Cache hits never renew evidence. Denials and null visibility retry after one minute. "

const gitHubSnippetAnswerText = "Answers with lines include the numeric repository id and " +
	"remaining authority in whole milliseconds. No ETag permits reuse without a current authority check. " +
	"Unreadable, oversized, nontext and out-of-range files all answer null. " +
	"Invalid repository names are 400 INVALID_REPOSITORY. Invalid blobs or line ranges are 400 INVALID_QUERY."

func gitHubSnippetShape() core.RouteShape {
	return core.RouteShape{Status: http.StatusOK, Response: gitHubSnippetAnswer{},
		NoETag: "Every answer requires current authority and carries its remaining lifetime.",
		Headers: map[string]string{
			"Cache-Control": "private, no-store",
			contracts.GitHubSnippetRepositoryIDHeader: "Present with lines. The numeric GitHub repository id as a decimal string.",
			contracts.GitHubSnippetValidityMSHeader:   "Present with lines. Remaining authority in milliseconds, rounded down. Measure from request start, not response arrival.",
		},
	}
}

func gitHubSnippetRefusals() []apicode.Refusal {
	return []apicode.Refusal{
		core.UndeclaredKeyRefusal, core.RepositoryPathInvalidRefusal,
		{Condition: apicode.GitHubSnippetLinkInvalid, Code: apicode.InvalidQuery},
	}
}

func (s *Server) getRepositorySnippet(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	owner, name, err := reponame.Path(r.PathValue("owner"), r.PathValue("repo"))
	if err != nil {
		s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidRepository, "%v", err))
		return
	}
	s.getGitHubSnippet(w, r, owner+"/"+name, core.V2Query[gitHubSnippetQuery](r))
}

func (s *Server) getSnippets(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	query := core.V2Query[snippetsQuery](r)
	owner, name, err := reponame.Key(query.Repo)
	if err != nil {
		s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidRepository, "%v", err))
		return
	}
	s.getGitHubSnippet(w, r, owner+"/"+name, gitHubSnippetQuery{Blob: query.Blob, From: query.From, To: query.To})
}

func (s *Server) getGitHubSnippet(w http.ResponseWriter, r *http.Request, repository string, query gitHubSnippetQuery) {
	caller, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	segments, first, last, err := query.lines()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	shared, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx := core.WithRequestViewer(r.Context(), caller)
	sees, err := s.seesSnippetRepository(ctx, repository)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !sees {
		routing.WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{})
		return
	}
	owner, name, _ := strings.Cut(repository, "/")
	warn := func(message string, err error) {
		if !gitHubSnippetUnreadable(err) && !accesslog.ClosedByClient(w, err) {
			slog.Warn(message, append([]any{"repository", repository, "blob", query.Blob}, apirefusal.LogFields(err)...)...)
		}
	}
	stillSees := func() bool {
		stop := core.AuthTimeOf(ctx).Span()
		again, err := s.CallerAfterWait(ctx)
		stop()
		sees := false
		if err == nil {
			ctx = again
			sees, err = s.seesSnippetRepository(ctx, repository)
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
		} else if !sees {
			routing.WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{})
		}
		return sees && err == nil
	}
	connection, waited, err := s.snippetConnection(w, r, caller, human)
	if waited && !stillSees() {
		return
	}
	var reader dispatchgithub.Reader
	var as githubapp.Credential
	if err == nil {
		reader, as, err = s.snippetReader(ctx, connection)
	}
	if err != nil {
		warn("dispatch: the linked reader of a GitHub snippet could not be read, so it reads public source only", err)
		reader, as = dispatchgithub.Reader{}, githubapp.Credential{}
	}
	own := s.StoreOf(ctx).Pool
	authority, err := snippetAuthority(ctx, own, repository, reader)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if verdict, _ := dispatchgithub.Judge(authority.State); verdict == dispatchgithub.Deny {
		routing.WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{})
		return
	}
	httpanswer.DeclareReadBound(w, snippetReadBound)
	file, waited, err := s.GithubSnippets.Read(ctx, s.Deps.GitHub, shared, reader, as, authority.Generation, owner, name, query.Blob, segments)
	if err != nil {
		warn("dispatch: the file of a GitHub snippet could not be read", err)
		routing.WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{})
		return
	}
	lines, held := gitHubSnippetLinesOf(file.Content, first, last)
	if !held {
		routing.WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{})
		return
	}
	if waited && !stillSees() {
		return
	}
	var grant dispatchgithub.Grant
	generation, askUntil := authority.Generation, authority.Now.Add(dispatchgithub.SnippetReadTimeout)
	for checks := 0; ; checks++ {
		reader, err = s.currentSnippetReader(ctx, reader)
		if err != nil {
			warn("dispatch: the linked reader of a GitHub snippet could not be read again before its lines were answered", err)
			routing.WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{})
			return
		}
		authority, err = snippetAuthority(ctx, own, repository, reader)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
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
			routing.WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{})
			return
		}
		httpanswer.DeclareReadBound(w, snippetReadBound)
		endWait := s.TimeGitHubSnippetWait(snippetWaitRecheck)
		err = s.recheckSnippetAuthority(ctx, shared, repository, owner, name, reader, as, verdict)
		endWait()
		if err != nil {
			warn("dispatch: the authority of a GitHub snippet's repository could not be checked again", err)
			routing.WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{})
			return
		}
		if !stillSees() {
			return
		}
	}
	w.Header().Set(contracts.GitHubSnippetRepositoryIDHeader, strconv.FormatInt(authority.RepositoryID, 10))
	w.Header().Set(contracts.GitHubSnippetValidityMSHeader, strconv.FormatInt(grant.Validity(authority.Now).Milliseconds(), 10))
	routing.WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{Snippet: &gitHubSnippetLines{Commit: file.Commit, Path: file.Path, Lines: lines}})
}

func (s *Server) seesSnippetRepository(ctx context.Context, repository string) (bool, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return false, err
	}
	defer core.AuthTimeOf(ctx).Span()()
	return issues.ProjectsNameRepository(ctx, s.StoreOf(ctx).Pool, viewer.Sees, repository)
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
