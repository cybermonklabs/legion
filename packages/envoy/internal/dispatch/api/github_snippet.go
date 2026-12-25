package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"strconv"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubauthority"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type gitHubSnippetQuery struct {
	Blob string `query:"blob"`
	From int    `query:"from" min:"1" max:"2147483647"`
	To   *int   `query:"to" min:"1" max:"2147483647"`
}

const gitHubSnippetBlobMax = 4096 + 256

func (query gitHubSnippetQuery) lines() (segments []string, first, last int, err error) {
	invalid := func() error {
		return errorf(apicode.InvalidQuery, "blob must name a ref and a file of the repository, "+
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
		return nil, 0, 0, errorf(apicode.InvalidQuery, "from must name the first line, counted from 1")
	}
	last = query.From
	if query.To != nil {
		last = *query.To
	}
	if last < query.From {
		return nil, 0, 0, errorf(apicode.InvalidQuery, "to must be from or a later line")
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

func (s *server) getGitHubSnippet(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	caller, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	owner, name, err := githubRepoPath(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	query := v2Query[gitHubSnippetQuery](r)
	segments, first, last, err := query.lines()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	repository := strings.ToLower(owner + "/" + name)
	viewer, err := s.viewerAt(r.Context(), caller)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	hidden, held, err := s.deps.repositoryGateForViewer(r.Context(), viewer, repository)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if hidden {
		WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{})
		return
	}
	if held {
		r = r.WithContext(githubapp.HoldToRepository(r.Context(), owner, name))
	}
	var named bool
	if err := pool.QueryRow(r.Context(), projectsNameRepositoryQuery, viewer.Sees, repository).Scan(&named); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !named {
		WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{})
		return
	}
	owner, name, _ = strings.Cut(repository, "/")
	warn := func(message string, err error) {
		if !gitHubSnippetUnreadable(err) && !accesslog.ClosedByClient(w, err) {
			slog.Warn(message, "repository", repository, "blob", query.Blob, "error", err)
		}
	}
	reader, as, err := s.snippetReader(r, caller, human)
	if err != nil {
		warn("dispatch: the linked reader of a GitHub snippet could not be read, so it reads public source only", err)
		reader, as = githubauthority.Reader{}, githubapp.Credential{}
	}
	backing := store.GitHubSnippets{Pool: pool}
	authority, err := gitHubSnippetAuthority(r.Context(), backing, repository, reader)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if verdict, _ := githubauthority.Judge(authority.State); verdict == githubauthority.Deny {
		WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{})
		return
	}
	file, err := s.githubSnippets.read(r.Context(), s.deps.GitHub, pool, reader, as, authority.Generation, owner, name, query.Blob, segments)
	if err != nil {
		warn("dispatch: the file of a GitHub snippet could not be read", err)
		WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{})
		return
	}
	lines, held := gitHubSnippetLinesOf(file.content, first, last)
	if !held {
		WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{})
		return
	}
	var grant githubauthority.Grant
	for checks := 0; ; checks++ {
		reader, err = s.currentSnippetReader(r.Context(), reader)
		if err != nil {
			warn("dispatch: the linked reader of a GitHub snippet could not be read again before its lines were answered", err)
			WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{})
			return
		}
		authority, err = gitHubSnippetAuthority(r.Context(), backing, repository, reader)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		verdict, evidence := githubauthority.Judge(authority.State)
		if verdict == githubauthority.Serve {
			grant = evidence
			break
		}
		if verdict == githubauthority.Deny || checks >= 2 {
			WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{})
			return
		}
		if err := s.recheckSnippetAuthority(r.Context(), pool, repository, owner, name, reader, as, verdict); err != nil {
			warn("dispatch: the authority of a GitHub snippet's repository could not be checked again", err)
			WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{})
			return
		}
	}
	w.Header().Set(contracts.GitHubSnippetRepositoryIDHeader, strconv.FormatInt(authority.RepositoryID, 10))
	w.Header().Set(contracts.GitHubSnippetValidityMSHeader, strconv.FormatInt(grant.Validity(authority.Now).Milliseconds(), 10))
	WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{Snippet: &gitHubSnippetLines{Commit: file.commit, Path: file.path, Lines: lines}})
}

const projectsNameRepositoryQuery = `
	select exists (select from projects p where p.key = any($1::text[]) and p.default_repo = $2::text)
		or exists (select from issues i where i.repo = $2::text and i.project_key = any($1::text[]))`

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

var errGitHubSnippetUndrawable = errors.New("the path holds no lines to draw at its commit: no file, a file over the read's bound, or no whole UTF-8 text")

func gitHubSnippetUnreadable(err error) bool {
	return errors.Is(err, githubapp.ErrNoAppKey) || errors.Is(err, githubapp.ErrNoInstallation) ||
		errors.Is(err, githubapp.ErrNoBranch) || errors.Is(err, githubapp.ErrRepositoryUnreadable) ||
		errors.Is(err, errGitHubSnippetUndrawable)
}

type gitHubSnippetFile struct {
	commit, path   string
	repositoryName string
	content        string
	resolvedAt     time.Time
}

type gitHubSnippetBranch struct {
	commit, path string
	at           time.Time
}

type gitHubSnippetRead struct {
	done chan struct{}
	file gitHubSnippetFile
	err  error
}

type gitHubSnippetFiles struct {
	once        sync.Once
	mu          sync.Mutex
	files       *bytelru.Cache[string, string]
	undrawable  *bytelru.Cache[string, string]
	branches    map[string]gitHubSnippetBranch
	reads       map[string]*gitHubSnippetRead
	generations map[string]int64
	now         func() time.Time
	joined      func(key string)
	lost        func(key string)
	compared    func()
}

func (c *gitHubSnippetFiles) init() {
	c.once.Do(func() {
		c.files = bytelru.New[string, string](store.GitHubSnippetFilesBytes)
		c.undrawable = bytelru.New[string, string](store.GitHubSnippetUndrawableBytes)
		c.branches = map[string]gitHubSnippetBranch{}
		c.reads = map[string]*gitHubSnippetRead{}
		c.generations = map[string]int64{}
		if c.now == nil {
			c.now = time.Now
		}
	})
}

func gitHubSnippetFileKey(owner, name, commit, path string) string {
	return owner + "/" + name + "@" + commit + ":" + path
}

func gitHubCommitRef(ref string) bool {
	return commitid.Valid(strings.ToLower(ref))
}

func (c *gitHubSnippetFiles) read(ctx context.Context, github *githubapp.Client, pool *store.Pool, reader githubauthority.Reader, as githubapp.Credential, generation int64, owner, name, blob string, segments []string) (gitHubSnippetFile, error) {
	c.init()
	heldRepository := !githubapp.RepositoryNameAllowed(ctx, "")
	repository := owner + "/" + name
	backing := store.GitHubSnippets{Pool: pool}
	var candidates []githubapp.RefFile
	var readKey, branchKey string
	if gitHubCommitRef(segments[0]) {
		commit, path := strings.ToLower(segments[0]), blob[len(segments[0])+1:]
		candidates = []githubapp.RefFile{{Ref: commit, Path: path}}
		readKey = "file " + gitHubSnippetFileKey(owner, name, commit, path)
	} else {
		candidates = make([]githubapp.RefFile, 0, len(segments)-1)
		end := 0
		for _, segment := range segments[:len(segments)-1] {
			end += len(segment)
			candidates = append(candidates, githubapp.RefFile{Ref: blob[:end], Path: blob[end+1:]})
			end++
		}
		branchKey = repository + "@" + blob
		readKey = "blob " + branchKey
	}
	kept := func() (gitHubSnippetFile, bool, error) {
		commit, path := candidates[0].Ref, candidates[0].Path
		if branchKey != "" {
			answer, held := c.branches[branchKey]
			if !held || !c.now().Before(answer.at.Add(store.GitHubSnippetBranchFresh)) {
				return gitHubSnippetFile{}, false, nil
			}
			commit, path = answer.commit, answer.path
		}
		key := gitHubSnippetFileKey(owner, name, commit, path)
		if heldRepository {
			key += "\x00held"
		}
		if _, undrawable := c.undrawable.Get(key); undrawable {
			return gitHubSnippetFile{}, true, errGitHubSnippetUndrawable
		}
		content, held := c.files.Get(key)
		return gitHubSnippetFile{commit: commit, path: path, content: content}, held, nil
	}
	localKey := readKey + " " + gitHubReaderReadKey(reader.Key)
	if heldRepository {
		localKey += " held"
	}
	return c.shared(ctx, localKey, kept, func(file gitHubSnippetFile, err error) {
		if file.commit == "" {
			return
		}
		if _, held := c.generations[repository]; !held && len(c.generations) >= store.GitHubSnippetBranchesMax {
			for old := range c.generations {
				c.evictLocked(old)
				break
			}
		}
		key := gitHubSnippetFileKey(owner, name, file.commit, file.path)
		if heldRepository {
			key += "\x00held"
		}
		if err == nil {
			c.files.PutSize(key, file.content, int64(len(file.content)+len(key))+store.GitHubSnippetEntryBytes)
		} else if errors.Is(err, errGitHubSnippetUndrawable) {
			c.undrawable.PutSize(key, "", int64(len(key))+store.GitHubSnippetEntryBytes)
		} else {
			return
		}
		if branchKey != "" {
			c.keepBranch(branchKey, gitHubSnippetBranch{commit: file.commit, path: file.path, at: file.resolvedAt})
		}
		if kept, held := c.generations[repository]; !held || generation < kept {
			c.generations[repository] = generation
		}
	}, func(ctx context.Context) (gitHubSnippetFile, error) {
		load := func() (gitHubSnippetFile, bool, error) {
			var f store.GitHubFile
			var at time.Time
			var held bool
			var err error
			if branchKey == "" {
				f, held, err = backing.File(ctx, repository, candidates[0].Ref, candidates[0].Path)
			} else {
				f, at, held, err = backing.Ref(ctx, repository, blob, c.now())
			}
			if held && !githubapp.RepositoryNameAllowed(ctx, f.RepositoryName) {
				return gitHubSnippetFile{}, false, nil
			}
			file := gitHubSnippetFile{commit: f.Commit, path: f.Path, content: f.Content, resolvedAt: at, repositoryName: f.RepositoryName}
			if held && f.Undrawable {
				return file, true, errGitHubSnippetUndrawable
			}
			return file, held, err
		}
		for {
			if f, held, err := load(); held || err != nil {
				return f, err
			}
			a, err := gitHubSnippetAuthority(ctx, backing, repository, reader)
			if err != nil {
				return gitHubSnippetFile{}, err
			}
			if verdict, _ := githubauthority.Judge(a.State); verdict == githubauthority.Deny {
				return gitHubSnippetFile{}, githubapp.ErrRepositoryUnreadable
			}
			claim, won, err := backing.Claim(ctx, repository, store.GitHubCacheKey(readKey))
			if err != nil {
				return gitHubSnippetFile{}, err
			}
			if !won {
				if err := c.waitForClaim(ctx, readKey); err != nil {
					return gitHubSnippetFile{}, err
				}
				continue
			}
			if f, held, err := load(); held || err != nil {
				_ = backing.Release(ctx, claim)
				return f, err
			}
			a, err = gitHubSnippetAuthority(ctx, backing, repository, reader)
			if err != nil {
				_ = backing.Release(ctx, claim)
				return gitHubSnippetFile{}, err
			}
			credential := as
			if credential.GitHubUserID() == 0 {
				token, tokenErr := github.RepositoryToken(ctx, owner, name)
				if tokenErr != nil {
					_ = backing.Release(ctx, claim)
					return gitHubSnippetFile{}, tokenErr
				}
				credential = githubapp.InstallationCredential(token)
			}
			found, fetchErr := github.FileAtRefs(ctx, credential, owner, name, candidates)
			var limited *githubapp.RateLimitError
			if credential.GitHubUserID() != 0 && errors.As(fetchErr, &limited) {
				if token, tokenErr := github.RepositoryToken(ctx, owner, name); tokenErr == nil {
					credential = githubapp.InstallationCredential(token)
					found, fetchErr = github.FileAtRefs(ctx, credential, owner, name, candidates)
				}
			}
			publication := gitHubSnippetPublication(claim, a.Generation, reader, credential, found.Repository, fetchErr)
			file := gitHubSnippetFile{}
			if found.Commit != "" {
				file = gitHubSnippetFile{commit: found.Commit, path: candidates[found.Candidate].Path, content: found.Content, resolvedAt: c.now(), repositoryName: found.Repository.Name}
				confirmed := publication.Decision != nil && publication.Decision.Visibility != ""
				if fetchErr == nil || (confirmed && (errors.Is(fetchErr, notes.ErrFileTooLarge) || errors.Is(fetchErr, githubapp.ErrNotText))) {
					publication.Files = []store.GitHubFile{{Commit: file.commit, Path: file.path, Content: file.content, RepositoryName: file.repositoryName, Undrawable: fetchErr != nil}}
					if branchKey != "" {
						publication.Blob, publication.ResolvedAt = blob, file.resolvedAt
					}
				}
			}
			var missing *githubapp.NoFileError
			if errors.As(fetchErr, &missing) && publication.Decision != nil && publication.Decision.Visibility != "" {
				for _, f := range missing.Missing {
					publication.Files = append(publication.Files, store.GitHubFile{Commit: f.Commit, Path: f.Path, RepositoryName: found.Repository.Name, Undrawable: true})
				}
			}
			published, err := backing.Publish(ctx, claim, publication)
			if err != nil {
				_ = backing.Release(ctx, claim)
				return gitHubSnippetFile{}, err
			}
			if !published {
				continue
			}
			if fetchErr != nil {
				if errors.Is(fetchErr, notes.ErrFileTooLarge) || errors.Is(fetchErr, githubapp.ErrNotText) {
					if publication.Decision == nil || publication.Decision.Visibility == "" {
						file = gitHubSnippetFile{}
					}
					return file, errGitHubSnippetUndrawable
				}
				return gitHubSnippetFile{}, fetchErr
			}
			return file, nil
		}
	})
}

func (c *gitHubSnippetFiles) keepBranch(key string, answer gitHubSnippetBranch) {
	if _, held := c.branches[key]; !held && len(c.branches) >= store.GitHubSnippetBranchesMax {
		for kept, old := range c.branches {
			if answer.at.Sub(old.at) >= store.GitHubSnippetBranchFresh {
				delete(c.branches, kept)
			}
		}
		for kept := range c.branches {
			if len(c.branches) < store.GitHubSnippetBranchesMax {
				break
			}
			delete(c.branches, kept)
		}
	}
	c.branches[key] = answer
}

func (c *gitHubSnippetFiles) shared(
	ctx context.Context,
	key string,
	kept func() (gitHubSnippetFile, bool, error),
	keep func(gitHubSnippetFile, error),
	fetch func(context.Context) (gitHubSnippetFile, error),
) (gitHubSnippetFile, error) {
	c.mu.Lock()
	if file, held, err := kept(); held {
		c.mu.Unlock()
		return file, err
	}
	read, joined := c.reads[key]
	if !joined {
		if err := ctx.Err(); err != nil {
			c.mu.Unlock()
			return gitHubSnippetFile{}, err
		}
		read = &gitHubSnippetRead{done: make(chan struct{})}
		c.reads[key] = read
		go func() {
			readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), store.GitHubSnippetReadTimeout)
			defer cancel()
			file, err := fetch(readCtx)
			c.mu.Lock()
			keep(file, err)
			delete(c.reads, key)
			read.file, read.err = file, err
			c.mu.Unlock()
			close(read.done)
		}()
	}
	c.mu.Unlock()
	if joined && c.joined != nil {
		c.joined(key)
	}
	select {
	case <-ctx.Done():
		return gitHubSnippetFile{}, ctx.Err()
	case <-read.done:
		return read.file, read.err
	}
}
