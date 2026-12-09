package api

// github_snippet.go answers GET /api/v2/repositories/{owner}/{repo}/snippet, and its /api/v1 path:
// the lines of a file at a commit that a GitHub line link names
// (`https://github.com/OWNER/REPO/blob/REF/PATH#La-Lb`), which the web app draws under such a link
// when the link stands alone in its paragraph.
//
// Every request checks the project's repository filter before reading retained bytes or GitHub.
// That filter grants no private access. PUBLIC requires GitHub-confirmed visibility.
// PRIVATE and INTERNAL also require a verified browser principal, a linked GitHub connection,
// and a current proof under that reader's own token. Durable generations end older evidence.
// Machine credentials, header identities and sessions without principals stay public-only.
// File bytes and ref resolutions use bounded hot copies backed by a shared PostgreSQL cache.
// Neither bytes nor read claims grant access. The handler checks durable authority again before
// returning lines, including after an in-flight read. A missing visibility grants no lines.
//
// Unreadable, oversized, nontext and out-of-range files all answer 200 with snippet null.
// Answers containing lines carry repository identity and remaining authority in response headers.
//
// Which ref and which path. A link writes its ref and its file's path as one run of segments after
// `blob/`, and a branch's name may hold a `/` (`feature/snippets`), so the address alone does not
// say where the ref ends. The route takes the run whole (blob): a first segment of 40 hexadecimal
// digits is a commit, and the rest is the path; otherwise each split of the run is a candidate,
// the ref the first segment, then the first two, and so on, and the first, shortest, whose ref
// names a commit holding the rest as a file is the answer's. Git keeps one branch from being a
// prefix of another (a branch `a` and a branch `a/b` cannot both exist), so a run names one branch
// at most; a ref that names a commit that does not hold the rest still gives way to a longer one,
// for a tag `a` beside a branch `a/b`. Every split is tried, so a ref of any number of names is
// read; the blob's own bound (gitHubSnippetBlobMax) bounds the splits, at most 2,175, and so the
// answer GitHub is read within (githubapp.Client.FileAtRefs).
//
// What GitHub is asked. One GraphQL request reads every candidate of a link at once, each ref
// resolved to its commit and the file at its path in that same commit
// (githubapp.Client.FileAtRefs), so the lines and the commit the answer names come from one
// snapshot of a branch. What it answers of a commit is kept by repository, commit and path: each
// file, and each path a commit holds no file at or no lines to draw in. The answer a branch or a
// tag gave is kept for gitHubSnippetBranchFresh, and the reads a request starts are shared: every
// request for one ref and file that comes while its read is out waits on that read rather than
// starting another (gitHubSnippetFiles). So a page of links asks GitHub at most once for each
// distinct ref and file its links write: twenty links to two files on one branch ask twice. A link
// at a commit asks nothing where that commit's file is kept, after a second draw of it, and after
// a branch's read that resolved to that commit, which kept the file under it.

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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubauthority"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// gitHubSnippetQuery is the query of GET /api/v2/repositories/{owner}/{repo}/snippet: what a
// GitHub line link names after its repository.
type gitHubSnippetQuery struct {
	// Blob is what the link names after `blob/`, unescaped: its ref (a branch, a tag or a commit)
	// and the file's path, which the route tells apart.
	Blob string `query:"blob"`
	// From is the first line the link names, counted from 1.
	From int `query:"from" min:"1" max:"2147483647"`
	// To is the last line the link names; absent for a link to one line.
	To *int `query:"to" min:"1" max:"2147483647"`
}

// gitHubSnippetBlobMax bounds a snippet's blob: a git ref of a few hundred bytes and a path within
// GitHub's own 4,096 bytes. Past it, the value names nothing GitHub holds.
const gitHubSnippetBlobMax = 4096 + 256

// lines is the blob's segments and the range the query names, first and last counted from 1, or
// 400 INVALID_QUERY for a blob that can name no ref and file of a repository, or a range that ends
// before it starts. The blob's bound and its characters are read before it is split. A space is
// allowed, since a path may hold one (`test data/main.go`); the ref and the path reach GitHub as
// GraphQL variables, never in the query's text.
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

// gitHubSnippetAnswer is the snippet route's answer: the lines, or none, where the web app draws
// the link alone.
type gitHubSnippetAnswer struct {
	// Snippet is the lines the link names, or null: for a reader who sees no project whose
	// repositories include the repository, a ref that names no commit, a file the App cannot read,
	// a range past the file's end, and a file over the read's bound or no UTF-8 text alike.
	Snippet *gitHubSnippetLines `json:"snippet"`
}

// gitHubSnippetLines is the lines of one file at one commit.
type gitHubSnippetLines struct {
	// Commit is the commit the lines are read at, 40 lower-case hexadecimal digits: the link's own
	// commit, or the one its branch or tag named when the snippet was read.
	Commit string `json:"commit"`
	// Path is the file's path in the repository: what the blob names after its ref.
	Path string `json:"path"`
	// Lines is each line the link names, in order, without its line end.
	Lines []string `json:"lines"`
}

// getGitHubSnippet answers GET /api/v2/repositories/{owner}/{repo}/snippet (the file's comment).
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
	// GitHub answers only the canonical name, the first spelling; a stored row may hold any.
	spellings := s.deps.Renames.Spellings(owner + "/" + name)
	repository := spellings[0]
	viewer, err := access.Resolve(r.Context(), pool, caller)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var named bool
	if err := pool.QueryRow(r.Context(), projectsNameRepositoryQuery, viewer.Sees, spellings).Scan(&named); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !named {
		WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{})
		return
	}
	owner, name, _ = strings.Cut(repository, "/")
	reader, as, err := s.snippetReader(r, caller, human)
	if err != nil {
		WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{})
		return
	}
	backing := store.GitHubSnippets{Pool: pool}
	authority, err := backing.Authority(r.Context(), repository, reader)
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
		if !gitHubSnippetUnreadable(err) && !accesslog.ClosedByClient(w, err) {
			slog.Warn("dispatch: the file of a GitHub snippet could not be read", "repository", repository,
				"blob", query.Blob, "error", err)
		}
		WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{})
		return
	}
	lines, held := gitHubSnippetLinesOf(file.content, first, last)
	if !held {
		WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{})
		return
	}
	// Always read durable authority again, including after an in-flight file read. Hot bytes grant nothing.
	var grant githubauthority.Grant
	for checks := 0; ; checks++ {
		reader, err = s.currentSnippetReader(r.Context(), reader)
		if err != nil {
			WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{})
			return
		}
		authority, err = backing.Authority(r.Context(), repository, reader)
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
			WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{})
			return
		}
	}
	w.Header().Set(contracts.GitHubSnippetRepositoryIDHeader, strconv.FormatInt(authority.RepositoryID, 10))
	w.Header().Set(contracts.GitHubSnippetValidityMSHeader, strconv.FormatInt(grant.Validity(authority.Now).Milliseconds(), 10))
	WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{Snippet: &gitHubSnippetLines{Commit: file.commit, Path: file.path, Lines: lines}})
}

// projectsNameRepositoryQuery is whether a project of $1, the projects the reader sees, has one of
// $2, every spelling of the repository (refs.Renames.Spellings), among its repositories: as its
// default repository, or as the repository one of its issues names as its own. An issue that
// names none resolves to an issue above it in its own project, or to the project's default
// (refs.IssueRepository), so these two are every repository an issue of the project resolves to.
// Both columns hold names in lower case (parseIssueRepo, projects_default_repo's check), as the
// spellings are, and the second read takes the issues_repo index.
const projectsNameRepositoryQuery = `
	select exists (select from projects p where p.key = any($1::text[]) and p.default_repo = any($2::text[]))
		or exists (select from issues i where i.repo = any($2::text[]) and i.project_key = any($1::text[]))`

// gitHubSnippetLinesOf is lines first to last of content, counted from 1 as GitHub counts a
// file's lines: a line ends at a line feed, a carriage return before it is no part of the line,
// and a last line feed ends the last line rather than starting another, so "a\nb\n" holds two lines
// and an empty file none. It answers false where last is past the file's last line. It reads the
// content no further than last, and each line it answers is part of content, never a copy.
func gitHubSnippetLinesOf(content string, first, last int) ([]string, bool) {
	// A line holds at least its line end, but for the last one, so no file holds more lines than
	// bytes, and a range past that is past the end before anything is read.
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

// errGitHubSnippetUndrawable is the read of a path that holds no lines to draw at its commit: no
// file at all (a *githubapp.NoFileError), one over notes.MaxFileSize, or one GitHub answers no
// whole text of. Each is a fact of the commit, which never changes, so the answer is kept
// (gitHubSnippetFiles.undrawable) and the path is not read again at that commit.
var errGitHubSnippetUndrawable = errors.New("the path holds no lines to draw at its commit: no file, a file over the read's bound, or no whole UTF-8 text")

// gitHubSnippetUnreadable reports whether err is a read that GitHub, or the file, answered: the App
// has no key or no installation on the repository, no ref the blob starts with names a commit,
// the App cannot read the file, or the file holds no lines to draw. Each is a fact of the link, and
// its snippet is the link alone with nothing logged. Any other error (a GitHub that did not
// answer, a rate limit) is logged.
func gitHubSnippetUnreadable(err error) bool {
	return errors.Is(err, githubapp.ErrNoAppKey) || errors.Is(err, githubapp.ErrNoInstallation) ||
		errors.Is(err, githubapp.ErrNoBranch) || errors.Is(err, githubapp.ErrRepositoryUnreadable) ||
		errors.Is(err, errGitHubSnippetUndrawable)
}

const (
	// gitHubSnippetFilesBytes bounds what the kept files are charged together, per process. Each is
	// charged its bytes, its key's and gitHubSnippetEntryBytes; the least recently read leaves first
	// (bytelru). A file is at most notes.MaxFileSize, 1 MiB, so at least 32 of the largest files
	// fit, and a few hundred of the tens of kilobytes a source file usually holds.
	gitHubSnippetFilesBytes = 32 << 20
	// gitHubSnippetUndrawableBytes bounds the keys of the paths kept as holding no lines to draw at
	// their commit, each charged its key's bytes and gitHubSnippetEntryBytes: some two thousand.
	gitHubSnippetUndrawableBytes = 256 << 10
	// gitHubSnippetEntryBytes is what one kept entry costs beside its key and its bytes: the
	// cache's list element, its entry and its map slot.
	gitHubSnippetEntryBytes = 128
	// gitHubSnippetBranchFresh is how long the commit and path a link at a branch or a tag was read
	// at stand for that link: fifteen seconds, as long as the GitHub proxy takes a pull request's
	// answer as fresh (githubapi's proxyFreshWindow). Draws within the window reuse the resolved
	// commit even after the shared read finishes. The first draw after the window resolves the
	// branch again.
	gitHubSnippetBranchFresh = 15 * time.Second
	// gitHubSnippetBranchesMax bounds the answers kept of links at a branch or a tag: a key, a
	// commit, a path and a time each. The limit counts entries, not bytes. At capacity, a new
	// answer first drops every expired answer, then one fresh answer if needed. Evicting a fresh
	// answer costs that link one more read.
	gitHubSnippetBranchesMax = 4096
	// gitHubSnippetReadTimeout ends a shared read whatever its waiters do, since no one waiter's
	// cancellation ends it: thirty seconds, the web app's request deadline, past the client's own
	// bound on each GitHub call (githubapp.RequestTimeout), as the GitHub proxy's shared reads end
	// (githubapi's proxySharedReadTimeout).
	gitHubSnippetReadTimeout = 30 * time.Second
)

// gitHubSnippetFile is one file a snippet is read from: the commit it was read at, its path, and
// its text, as GitHub's answer held it.
type gitHubSnippetFile struct {
	commit, path string
	content      string
	resolvedAt   time.Time
}

// gitHubSnippetBranch is what a link at a branch or a tag was last read at: the commit and the
// path its read answered, and when.
type gitHubSnippetBranch struct {
	commit, path string
	at           time.Time
}

// gitHubSnippetRead is one read of GitHub in flight, which every request that asks for what it
// reads while it is out waits on. done is closed once file and err are set.
type gitHubSnippetRead struct {
	done chan struct{}
	file gitHubSnippetFile
	err  error
}

// gitHubSnippetFiles is what the snippet route keeps of GitHub for the life of the process, and
// the reads of it in flight. files holds each file read, by repository, commit and path
// (gitHubSnippetFileKey), and undrawable the keys of the paths that hold no lines to draw at
// their commit; a commit never changes, so neither goes stale, and an entry leaves to make room,
// or when a GitHub event ends its repository's authority (evictInvalidated). branches holds, by
// repository and blob, the commit and path a link at a branch or a tag was last read at, which
// stands for the link for gitHubSnippetBranchFresh. One lock holds the
// caches and the reads in flight together, so a request that finds no entry either joins the read
// that will make it or finds the entry that read made. The zero value is ready: the first read
// makes the caches. Nothing here decides who may read a file: the route reads the caller's access
// before it asks.
type gitHubSnippetFiles struct {
	once       sync.Once
	mu         sync.Mutex
	files      *bytelru.Cache[string, string]
	undrawable *bytelru.Cache[string, string]
	branches   map[string]gitHubSnippetBranch
	reads      map[string]*gitHubSnippetRead
	// generations holds, for each repository with an entry kept here, the lowest durable
	// invalidation generation that a request read before it kept an entry of that repository. A
	// repository whose durable generation differs has its entries removed (evictInvalidated).
	generations map[string]int64
	// now is the clock branches' answers are aged by; init takes time.Now where a test set none.
	now func() time.Time
	// joined, which only a test sets before its first request, is called with a read's key each
	// time a request waits on a read another request started, after the request has joined it.
	joined func(key string)
	// lost, which only a test sets before its first request, is called with the key a request
	// claims a read under (before store.GitHubCacheKey) each time it finds another claimant
	// holding that claim, before the request waits for it.
	lost func(key string)
	// compared, set only by a test before the loop starts, reports a finished eviction pass.
	compared func()
}

func (c *gitHubSnippetFiles) init() {
	c.once.Do(func() {
		c.files = bytelru.New[string, string](gitHubSnippetFilesBytes)
		c.undrawable = bytelru.New[string, string](gitHubSnippetUndrawableBytes)
		c.branches = map[string]gitHubSnippetBranch{}
		c.reads = map[string]*gitHubSnippetRead{}
		c.generations = map[string]int64{}
		if c.now == nil {
			c.now = time.Now
		}
	})
}

// gitHubSnippetFileKey is the key a file is kept under: `owner/name@commit:path`.
func gitHubSnippetFileKey(owner, name, commit, path string) string {
	return owner + "/" + name + "@" + commit + ":" + path
}

// gitHubCommitRef reports whether ref is a whole commit id, 40 hexadecimal digits, which names
// its commit with no read.
func gitHubCommitRef(ref string) bool {
	if len(ref) != 40 {
		return false
	}
	for _, digit := range []byte(ref) {
		if !('0' <= digit && digit <= '9' || 'a' <= digit && digit <= 'f' || 'A' <= digit && digit <= 'F') {
			return false
		}
	}
	return true
}

// read is the file blob, whose /-separated names are segments, names in owner/name, through
// github (the file's comment): kept, or read in one GraphQL request (githubapp.Client.FileAtRefs)
// of every candidate the blob holds: a whole commit id and the path after it alone, or each split
// of the blob into a ref and a path, the shortest ref first, every split tried, each a part of
// blob. A file, and a path that holds no lines to draw at its commit, is kept under its own key; a
// link at a branch or a tag is kept under its blob for gitHubSnippetBranchFresh, standing for the
// commit and path it was read at. A ref that names no commit, a repository GitHub answers none of
// and any error of GitHub's are kept nowhere, so a later request asks again. A request waits for
// the read until its own ctx ends; the read itself runs on ctx's values without its cancellation,
// bounded by gitHubSnippetReadTimeout, since other requests may be waiting on it. An installation
// token is minted only for a read GitHub is asked, so a request whose file is kept asks GitHub
// nothing at all. generation is the repository's durable invalidation generation as the request
// read it before it called read, which an entry kept here is recorded under (generations).
func (c *gitHubSnippetFiles) read(ctx context.Context, github *githubapp.Client, pool *store.Pool, reader githubauthority.Reader, as githubapp.Credential, generation int64, owner, name, blob string, segments []string) (gitHubSnippetFile, error) {
	c.init()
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
			if !held || !c.now().Before(answer.at.Add(gitHubSnippetBranchFresh)) {
				return gitHubSnippetFile{}, false, nil
			}
			commit, path = answer.commit, answer.path
		}
		key := gitHubSnippetFileKey(owner, name, commit, path)
		if _, undrawable := c.undrawable.Get(key); undrawable {
			return gitHubSnippetFile{}, true, errGitHubSnippetUndrawable
		}
		content, held := c.files.Get(key)
		return gitHubSnippetFile{commit: commit, path: path, content: content}, held, nil
	}
	// A local in-flight result belongs to its initiating reader. Shared bytes do not carry proof.
	localKey := readKey + " " + gitHubReaderReadKey(reader.Key)
	return c.shared(ctx, localKey, kept, func(file gitHubSnippetFile, err error) {
		if file.commit == "" {
			return
		}
		// Bound the repository bookkeeping as well as the byte caches.
		if _, held := c.generations[repository]; !held && len(c.generations) >= gitHubSnippetBranchesMax {
			for old := range c.generations {
				c.evictLocked(old)
				break
			}
		}
		key := gitHubSnippetFileKey(owner, name, file.commit, file.path)
		if err == nil {
			c.files.PutSize(key, file.content, int64(len(file.content)+len(key))+gitHubSnippetEntryBytes)
		} else if errors.Is(err, errGitHubSnippetUndrawable) {
			c.undrawable.PutSize(key, "", int64(len(key))+gitHubSnippetEntryBytes)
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
			file := gitHubSnippetFile{commit: f.Commit, path: f.Path, content: f.Content, resolvedAt: at}
			if held && f.Undrawable {
				return file, true, errGitHubSnippetUndrawable
			}
			return file, held, err
		}
		for {
			if f, held, err := load(); held || err != nil {
				return f, err
			}
			a, err := backing.Authority(ctx, repository, reader)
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
			// Another claimant can publish between our first load and our claim.
			if f, held, err := load(); held || err != nil {
				_ = backing.Release(ctx, claim)
				return f, err
			}
			a, err = backing.Authority(ctx, repository, reader)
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
			found, fetchErr := github.FileAtRefsAs(ctx, credential, owner, name, candidates)
			// A rate refusal grants nothing and never falls back to App private authority.
			// An App read can still obtain PUBLIC data while this user's GraphQL points are spent.
			var limited *githubapp.RateLimitError
			if credential.GitHubUserID() != 0 && errors.As(fetchErr, &limited) {
				if token, tokenErr := github.RepositoryToken(ctx, owner, name); tokenErr == nil {
					credential = githubapp.InstallationCredential(token)
					found, fetchErr = github.FileAtRefsAs(ctx, credential, owner, name, candidates)
				}
			}
			publication := gitHubSnippetPublication(claim, a.Generation, reader, credential, found.Repository, fetchErr)
			file := gitHubSnippetFile{}
			if found.Commit != "" {
				file = gitHubSnippetFile{commit: found.Commit, path: candidates[found.Candidate].Path, content: found.Content, resolvedAt: c.now()}
				confirmed := publication.Decision != nil && publication.Decision.Visibility != ""
				if fetchErr == nil || (confirmed && (errors.Is(fetchErr, notes.ErrFileTooLarge) || errors.Is(fetchErr, githubapp.ErrNotText))) {
					publication.Files = []store.GitHubFile{{Commit: file.commit, Path: file.path, Content: file.content, Undrawable: fetchErr != nil}}
					if branchKey != "" {
						publication.Blob, publication.ResolvedAt = blob, file.resolvedAt
					}
				}
			}
			var missing *githubapp.NoFileError
			if errors.As(fetchErr, &missing) && publication.Decision != nil && publication.Decision.Visibility != "" {
				for _, f := range missing.Missing {
					publication.Files = append(publication.Files, store.GitHubFile{Commit: f.Commit, Path: f.Path, Undrawable: true})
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

// keepBranch keeps answer as what the link at a branch or a tag key was read at, within
// gitHubSnippetBranchesMax (the constant's comment). The caller holds c.mu.
func (c *gitHubSnippetFiles) keepBranch(key string, answer gitHubSnippetBranch) {
	if _, held := c.branches[key]; !held && len(c.branches) >= gitHubSnippetBranchesMax {
		for kept, old := range c.branches {
			if answer.at.Sub(old.at) >= gitHubSnippetBranchFresh {
				delete(c.branches, kept)
			}
		}
		for kept := range c.branches {
			if len(c.branches) < gitHubSnippetBranchesMax {
				break
			}
			delete(c.branches, kept)
		}
	}
	c.branches[key] = answer
}

// shared answers key from what is kept (kept), else from key's read in flight, which it starts with
// fetch when none is out and the request's ctx has not ended. Once the read has answered, keep is
// given its answer, under the same lock that takes the read out of reads, so a later request finds
// either the read or what it kept. Each request waits until the read answers or its own ctx ends,
// with ctx's error.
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
		// A request that has ended starts no read that no one would wait on.
		if err := ctx.Err(); err != nil {
			c.mu.Unlock()
			return gitHubSnippetFile{}, err
		}
		read = &gitHubSnippetRead{done: make(chan struct{})}
		c.reads[key] = read
		go func() {
			readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), gitHubSnippetReadTimeout)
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
