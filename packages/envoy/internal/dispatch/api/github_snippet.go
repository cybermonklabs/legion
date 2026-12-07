package api

// github_snippet.go answers GET /api/v2/repositories/{owner}/{repo}/snippet, and its /api/v1 path:
// the lines of a file at a commit that a GitHub line link names
// (`https://github.com/OWNER/REPO/blob/REF/PATH#La-Lb`), which the web app draws under such a link
// when the link stands alone in its paragraph.
//
// Who reads lines. Dispatch reads GitHub through the production GitHub App client, whose
// installation every reader shares, so the route answers lines only to a reader who sees a project
// whose repositories include the link's repository: the project's default repository, or the
// repository an issue of it names as its own. What the reader sees is read through access.Resolve,
// the read that decides which projects a reader sees, on every request and before anything kept
// is read or GitHub is asked anything. A reader of such a project already reads that project's code
// in its issues and documents.
//
// What every other answer is. A reader who sees no such project, a ref that names no commit, a
// file the App cannot read, a range past the file's end, a file over notes.MaxFileSize (the bound
// githubapp.Client.File reads a file within) and a file that is no UTF-8 text are all answered the
// same 200 `{"snippet": null}`: the web app draws the link alone, shows no error, and the answer
// says nothing of which of those it was, so a reader who may not read the repository learns
// nothing of what it holds.
//
// Which ref and which path. A link writes its ref and its file's path as one run of segments after
// `blob/`, and a branch's name may hold a `/` (`feature/snippets`), so the address alone does not
// say where the ref ends. The route takes the run whole (blob) and asks GitHub: a first segment of
// 40 hexadecimal digits is a commit, and the rest is the path; otherwise the ref is the first
// segment, then the first two, and so on, each resolved to its commit when the snippet is read
// (githubapp.Client.Ref), and the first that names a commit holding the rest as a file is the
// answer's. Git keeps one branch from being a prefix of another (a branch `a` and a branch `a/b`
// cannot both exist), so a run names one branch at most, and the shortest ref is tried first
// because most refs are one segment. A ref that names a commit that does not hold the rest still
// gives way to a longer one, for a tag `a` beside a branch `a/b`.
//
// What GitHub is asked. Each file read is kept by repository, commit and path
// (gitHubSnippetFiles), and the reads a request starts are shared: every request for one file, or
// for one ref, that comes while its read is out waits on that read rather than starting another.
// So a second draw of a link at a commit asks GitHub nothing, and a page of links at a commit to
// two files asks GitHub for two files whatever the number of links. A branch's commit is never
// kept, since the branch moves.

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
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
// before it starts.
func (query gitHubSnippetQuery) lines() (segments []string, first, last int, err error) {
	segments = strings.Split(query.Blob, "/")
	if len(segments) < 2 || len(query.Blob) > gitHubSnippetBlobMax ||
		strings.ContainsFunc(query.Blob, unicode.IsControl) || strings.ContainsFunc(query.Blob, unicode.IsSpace) ||
		slices.ContainsFunc(segments, func(name string) bool { return name == "" || name == "." || name == ".." }) {
		return nil, 0, 0, errorf(apicode.InvalidQuery, "blob must name a ref and a file of the repository, "+
			"as a link names them after blob/: 2 or more /-separated names, none empty, . or .., within %d bytes, "+
			"with no space or control character", gitHubSnippetBlobMax)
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
	caller, _, err := s.optionalActor(r)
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
	// A stored repository is under its canonical name, and GitHub answers only that name.
	repository := s.deps.Renames.Canonical(owner + "/" + name)
	viewer, err := access.Resolve(r.Context(), pool, caller)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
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
	file, err := s.githubSnippets.read(r.Context(), s.deps.GitHub, owner, name, segments)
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
	WriteJSON(w, http.StatusOK, gitHubSnippetAnswer{Snippet: &gitHubSnippetLines{Commit: file.commit, Path: file.path, Lines: lines}})
}

// projectsNameRepositoryQuery is whether a project of $1, the projects the reader sees, has $2
// among its repositories: as its default repository, or as the repository one of its issues names
// as its own. An issue that names none resolves to an issue above it in its own project, or to the
// project's default (refs.IssueRepository), so these two are every repository an issue of the
// project resolves to. Both columns hold canonical names in lower case (parseIssueRepo), and the
// second read takes the issues_repo index.
const projectsNameRepositoryQuery = `
	select exists (select from projects p where p.key = any($1::text[]) and p.default_repo = $2)
		or exists (select from issues i where i.repo = $2 and i.project_key = any($1::text[]))`

// gitHubSnippetLinesOf is lines first to last of content, counted from 1 as GitHub counts a
// file's lines: a line ends at a line feed, a carriage return before it is no part of the line,
// and a last line feed ends the last line rather than starting another, so "a\nb\n" holds two lines
// and an empty file none. It answers false where last is past the file's last line. It reads the
// content no further than last, and copies the lines it answers alone.
func gitHubSnippetLinesOf(content []byte, first, last int) ([]string, bool) {
	// A line holds at least its line end, but for the last one, so no file holds more lines than
	// bytes, and a range past that is past the end before anything is read.
	if last > len(content) {
		return nil, false
	}
	var lines []string
	rest := content
	for number := 1; number <= last; number++ {
		if len(rest) == 0 {
			return nil, false
		}
		line := rest
		if end := bytes.IndexByte(rest, '\n'); end >= 0 {
			line, rest = rest[:end], rest[end+1:]
		} else {
			rest = nil
		}
		if number >= first {
			lines = append(lines, string(bytes.TrimSuffix(line, []byte{'\r'})))
		}
	}
	return lines, true
}

// errGitHubSnippetUndrawable is the read of a file that holds no lines to draw: one over
// notes.MaxFileSize, whose read githubapp.Client.File refuses, or one that is no UTF-8 text. Both
// are facts of the file at its commit, which never changes, so the answer is kept
// (gitHubSnippetFiles.undrawable) and the file is not read again.
var errGitHubSnippetUndrawable = errors.New("the file holds no lines to draw: it is over the read's bound or no UTF-8 text")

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
	// gitHubSnippetUndrawableBytes bounds the keys of the files kept as holding no lines to draw,
	// each charged its key's bytes and gitHubSnippetEntryBytes: some two thousand files.
	gitHubSnippetUndrawableBytes = 256 << 10
	// gitHubSnippetEntryBytes is what one kept entry costs beside its key and its bytes: the
	// cache's list element, its entry and its map slot.
	gitHubSnippetEntryBytes = 128
	// gitHubSnippetReadTimeout ends a shared read whatever its waiters do, since no one waiter's
	// cancellation ends it: thirty seconds, the web app's request deadline, past the client's own
	// bound on each GitHub call (githubapp.RequestTimeout), as the GitHub proxy's shared reads end
	// (githubapi's proxySharedReadTimeout).
	gitHubSnippetReadTimeout = 30 * time.Second
)

// gitHubSnippetFile is one file a snippet is read from: the commit it was read at, its path, and
// its bytes.
type gitHubSnippetFile struct {
	commit, path string
	content      []byte
}

// gitHubSnippetRead is one read of GitHub in flight, which every request that asks for what it
// reads while it is out waits on. done is closed once value and err are set.
type gitHubSnippetRead[T any] struct {
	done  chan struct{}
	value T
	err   error
}

// gitHubSnippetFiles is what the snippet route keeps of GitHub for the life of the process, and
// the reads of it in flight. files holds each file read, by repository, commit and path
// (gitHubSnippetFileKey), and undrawable the keys of those that hold no lines to draw; a file at a
// commit never changes, so neither ever goes stale and an entry leaves only to make room. A ref's
// commit is never kept. One lock holds the caches and the reads in flight together, so a request
// that finds no entry either joins the read that will make it or finds the entry that read made.
// The zero value is ready: the first read makes the caches. Nothing here decides who may read a
// file: the route reads the caller's access before it asks.
type gitHubSnippetFiles struct {
	once       sync.Once
	mu         sync.Mutex
	files      *bytelru.Cache[string, []byte]
	undrawable *bytelru.Cache[string, []byte]
	fileReads  map[string]*gitHubSnippetRead[[]byte]
	refReads   map[string]*gitHubSnippetRead[string]
	// joined, which only a test sets before its first request, is called with a read's key each
	// time a request waits on a read another request started, after the request has joined it.
	joined func(key string)
}

func (c *gitHubSnippetFiles) init() {
	c.once.Do(func() {
		c.files = bytelru.New[string, []byte](gitHubSnippetFilesBytes)
		c.undrawable = bytelru.New[string, []byte](gitHubSnippetUndrawableBytes)
		c.fileReads = map[string]*gitHubSnippetRead[[]byte]{}
		c.refReads = map[string]*gitHubSnippetRead[string]{}
	})
}

// gitHubSnippetFileKey is the key a file is kept and read under: `owner/name@commit:path`.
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

// read is the file blob's segments name in owner/name, through github: a whole commit id first
// and the path after it, else the first ref the blob starts with that names a commit holding the
// rest as a file (the file's comment). It answers githubapp.ErrNoBranch where no ref the blob
// starts with names a commit, and the last ref's answer where each named one that does not hold
// its rest. A request waits for each read until its own ctx ends; the read itself runs on ctx's
// values without its cancellation, bounded by gitHubSnippetReadTimeout, since other requests may
// be waiting on it. An installation token is minted only for a read GitHub is asked, so a request
// whose file is kept asks GitHub nothing at all.
func (c *gitHubSnippetFiles) read(ctx context.Context, github *githubapp.Client, owner, name string, segments []string) (gitHubSnippetFile, error) {
	c.init()
	if gitHubCommitRef(segments[0]) {
		return c.file(ctx, github, owner, name, strings.ToLower(segments[0]), strings.Join(segments[1:], "/"))
	}
	err := error(githubapp.ErrNoBranch)
	for split := 1; split < len(segments); split++ {
		ref, path := strings.Join(segments[:split], "/"), strings.Join(segments[split:], "/")
		commit, resolved := sharedGitHubSnippetRead(ctx, c, c.refReads, owner+"/"+name+"@"+ref, nil, nil,
			func(ctx context.Context) (string, error) {
				token, err := github.RepositoryToken(ctx, owner, name)
				if err != nil {
					return "", err
				}
				return github.Ref(ctx, token, owner, name, ref)
			})
		switch {
		case errors.Is(resolved, githubapp.ErrNoBranch):
			continue
		case resolved != nil:
			return gitHubSnippetFile{}, resolved
		}
		var file gitHubSnippetFile
		file, err = c.file(ctx, github, owner, name, commit, path)
		if !errors.Is(err, githubapp.ErrRepositoryUnreadable) {
			return file, err
		}
	}
	return gitHubSnippetFile{}, err
}

// file is path of owner/name at commit: kept, or read from GitHub through github and kept.
func (c *gitHubSnippetFiles) file(ctx context.Context, github *githubapp.Client, owner, name, commit, path string) (gitHubSnippetFile, error) {
	key := gitHubSnippetFileKey(owner, name, commit, path)
	content, err := sharedGitHubSnippetRead(ctx, c, c.fileReads, key,
		func() ([]byte, bool, error) {
			if _, undrawable := c.undrawable.Get(key); undrawable {
				return nil, true, errGitHubSnippetUndrawable
			}
			content, kept := c.files.Get(key)
			return content, kept, nil
		},
		func(content []byte, err error) {
			switch {
			case err == nil:
				c.files.PutSize(key, content, int64(len(content)+len(key))+gitHubSnippetEntryBytes)
			case errors.Is(err, errGitHubSnippetUndrawable):
				c.undrawable.PutSize(key, nil, int64(len(key))+gitHubSnippetEntryBytes)
			}
		},
		func(ctx context.Context) ([]byte, error) {
			token, err := github.RepositoryToken(ctx, owner, name)
			if err != nil {
				return nil, err
			}
			content, err := github.File(ctx, token, owner, name, commit, path)
			var tooLarge *githubapp.ResponseTooLargeError
			switch {
			case errors.Is(err, notes.ErrFileTooLarge), errors.As(err, &tooLarge):
				return nil, errors.Join(errGitHubSnippetUndrawable, err)
			case err != nil:
				return nil, err
			case !utf8.Valid(content):
				return nil, errGitHubSnippetUndrawable
			}
			return content, nil
		})
	if err != nil {
		return gitHubSnippetFile{}, err
	}
	return gitHubSnippetFile{commit: commit, path: path, content: content}, nil
}

// sharedGitHubSnippetRead answers key: from what is kept (kept, nil for a read nothing keeps),
// else from key's read in flight in reads, which it starts with fetch when none is out. Once the
// read has answered, keep (nil for none) is given its answer, under the same lock that takes the
// read out of reads, so a later request finds either the read or what it kept. Each request waits
// until the read answers or its own ctx ends, with ctx's error.
func sharedGitHubSnippetRead[T any](
	ctx context.Context,
	c *gitHubSnippetFiles,
	reads map[string]*gitHubSnippetRead[T],
	key string,
	kept func() (T, bool, error),
	keep func(T, error),
	fetch func(context.Context) (T, error),
) (T, error) {
	c.mu.Lock()
	if kept != nil {
		if value, held, err := kept(); held {
			c.mu.Unlock()
			return value, err
		}
	}
	read, joined := reads[key]
	if !joined {
		read = &gitHubSnippetRead[T]{done: make(chan struct{})}
		reads[key] = read
		go func() {
			readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), gitHubSnippetReadTimeout)
			defer cancel()
			value, err := fetch(readCtx)
			c.mu.Lock()
			if keep != nil {
				keep(value, err)
			}
			delete(reads, key)
			read.value, read.err = value, err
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
		var zero T
		return zero, ctx.Err()
	case <-read.done:
		return read.value, read.err
	}
}
