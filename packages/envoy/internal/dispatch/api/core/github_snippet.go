package core

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubauthority"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var ErrGitHubSnippetUndrawable = errors.New("the path holds no lines to draw at its commit: no file, a file over the read's bound, or no whole UTF-8 text")

type GitHubSnippetFile struct {
	Commit, Path string `json:"-" dispatch:"private"`
	Content      string `json:"-" dispatch:"private"`
	resolvedAt   time.Time
}

type gitHubSnippetBranch struct {
	commit, path string
	at           time.Time
}

type gitHubSnippetRead struct {
	done chan struct{}
	file GitHubSnippetFile
	err  error
}

type GitHubSnippetFiles struct {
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

func (c *GitHubSnippetFiles) init() {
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

func (c *GitHubSnippetFiles) Read(ctx context.Context, github *githubapp.Client, pool *store.Pool, reader githubauthority.Reader, as githubapp.Credential, generation int64, owner, name, blob string, segments []string) (GitHubSnippetFile, error) {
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
	kept := func() (GitHubSnippetFile, bool, error) {
		commit, path := candidates[0].Ref, candidates[0].Path
		if branchKey != "" {
			answer, held := c.branches[branchKey]
			if !held || !c.now().Before(answer.at.Add(store.GitHubSnippetBranchFresh)) {
				return GitHubSnippetFile{}, false, nil
			}
			commit, path = answer.commit, answer.path
		}
		key := gitHubSnippetFileKey(owner, name, commit, path)
		if _, undrawable := c.undrawable.Get(key); undrawable {
			return GitHubSnippetFile{}, true, ErrGitHubSnippetUndrawable
		}
		content, held := c.files.Get(key)
		return GitHubSnippetFile{Commit: commit, Path: path, Content: content}, held, nil
	}
	localKey := readKey + " " + GitHubReaderReadKey(reader.Key)
	return c.Shared(ctx, localKey, kept, func(file GitHubSnippetFile, err error) {
		if file.Commit == "" {
			return
		}
		if _, held := c.generations[repository]; !held && len(c.generations) >= store.GitHubSnippetBranchesMax {
			for old := range c.generations {
				c.evictLocked(old)
				break
			}
		}
		key := gitHubSnippetFileKey(owner, name, file.Commit, file.Path)
		if err == nil {
			c.files.PutSize(key, file.Content, int64(len(file.Content)+len(key))+store.GitHubSnippetEntryBytes)
		} else if errors.Is(err, ErrGitHubSnippetUndrawable) {
			c.undrawable.PutSize(key, "", int64(len(key))+store.GitHubSnippetEntryBytes)
		} else {
			return
		}
		if branchKey != "" {
			c.keepBranch(branchKey, gitHubSnippetBranch{commit: file.Commit, path: file.Path, at: file.resolvedAt})
		}
		if kept, held := c.generations[repository]; !held || generation < kept {
			c.generations[repository] = generation
		}
	}, func(ctx context.Context) (GitHubSnippetFile, error) {
		load := func() (GitHubSnippetFile, bool, error) {
			var f store.GitHubFile
			var at time.Time
			var held bool
			var err error
			if branchKey == "" {
				f, held, err = backing.File(ctx, repository, candidates[0].Ref, candidates[0].Path)
			} else {
				f, at, held, err = backing.Ref(ctx, repository, blob, c.now())
			}
			file := GitHubSnippetFile{Commit: f.Commit, Path: f.Path, Content: f.Content, resolvedAt: at}
			if held && f.Undrawable {
				return file, true, ErrGitHubSnippetUndrawable
			}
			return file, held, err
		}
		for {
			if f, held, err := load(); held || err != nil {
				return f, err
			}
			a, err := backing.Authority(ctx, repository, reader)
			if err != nil {
				return GitHubSnippetFile{}, err
			}
			reader.CachedAppOnly = a.Reader.CachedAppOnly
			if verdict, _ := githubauthority.Judge(a.State); verdict == githubauthority.Deny {
				return GitHubSnippetFile{}, githubapp.ErrRepositoryUnreadable
			}
			claim, won, err := backing.Claim(ctx, repository, store.GitHubCacheKey(readKey))
			if err != nil {
				return GitHubSnippetFile{}, err
			}
			if !won {
				if err := c.WaitForClaim(ctx, readKey); err != nil {
					return GitHubSnippetFile{}, err
				}
				continue
			}
			if f, held, err := load(); held || err != nil {
				_ = backing.Release(ctx, claim)
				return f, err
			}
			a, err = backing.Authority(ctx, repository, reader)
			if err != nil {
				_ = backing.Release(ctx, claim)
				return GitHubSnippetFile{}, err
			}
			reader.CachedAppOnly = a.Reader.CachedAppOnly
			if verdict, _ := githubauthority.Judge(a.State); verdict == githubauthority.Deny {
				_ = backing.Release(ctx, claim)
				return GitHubSnippetFile{}, githubapp.ErrRepositoryUnreadable
			}
			credential := as
			if !a.Reader.Linked {
				credential = githubapp.Credential{}
			}
			switch {
			case a.Reader.CachedAppOnly:
				token, ok := github.CachedRepositoryToken(owner, name)
				if !ok {
					_ = backing.Release(ctx, claim)
					return GitHubSnippetFile{}, githubapp.ErrRepositoryUnreadable
				}
				credential = githubapp.InstallationCredential(token)
			case credential.GitHubUserID() == 0:
				token, tokenErr := github.RepositoryToken(ctx, owner, name)
				if tokenErr != nil {
					_ = backing.Release(ctx, claim)
					return GitHubSnippetFile{}, tokenErr
				}
				credential = githubapp.InstallationCredential(token)
			}
			found, fetchErr := github.FileAtRefs(ctx, credential, owner, name, candidates)
			var limited *githubapp.RateLimitError
			if credential.GitHubUserID() != 0 && errors.As(fetchErr, &limited) {
				a, err = backing.Authority(ctx, repository, reader)
				if err != nil {
					_ = backing.Release(ctx, claim)
					return GitHubSnippetFile{}, err
				}
				if verdict, _ := githubauthority.Judge(a.State); a.Reader.CachedAppOnly || verdict == githubauthority.Deny {
					_ = backing.Release(ctx, claim)
					return GitHubSnippetFile{}, githubapp.ErrRepositoryUnreadable
				}
				if token, tokenErr := github.RepositoryToken(ctx, owner, name); tokenErr == nil {
					credential = githubapp.InstallationCredential(token)
					found, fetchErr = github.FileAtRefs(ctx, credential, owner, name, candidates)
				}
			}
			publication := GitHubSnippetPublication(claim, a.Generation, a.Reader, credential, found.Repository, fetchErr)
			file := GitHubSnippetFile{}
			if found.Commit != "" {
				file = GitHubSnippetFile{Commit: found.Commit, Path: candidates[found.Candidate].Path, Content: found.Content, resolvedAt: c.now()}
				confirmed := publication.Decision != nil && publication.Decision.Visibility != ""
				if fetchErr == nil || (confirmed && (errors.Is(fetchErr, notes.ErrFileTooLarge) || errors.Is(fetchErr, githubapp.ErrNotText))) {
					publication.Files = []store.GitHubFile{{Commit: file.Commit, Path: file.Path, Content: file.Content, Undrawable: fetchErr != nil}}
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
				return GitHubSnippetFile{}, err
			}
			if !published {
				continue
			}
			if fetchErr != nil {
				if errors.Is(fetchErr, notes.ErrFileTooLarge) || errors.Is(fetchErr, githubapp.ErrNotText) {
					if publication.Decision == nil || publication.Decision.Visibility == "" {
						file = GitHubSnippetFile{}
					}
					return file, ErrGitHubSnippetUndrawable
				}
				return GitHubSnippetFile{}, fetchErr
			}
			return file, nil
		}
	})
}

func (c *GitHubSnippetFiles) keepBranch(key string, answer gitHubSnippetBranch) {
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

func (c *GitHubSnippetFiles) Shared(
	ctx context.Context,
	key string,
	kept func() (GitHubSnippetFile, bool, error),
	keep func(GitHubSnippetFile, error),
	fetch func(context.Context) (GitHubSnippetFile, error),
) (GitHubSnippetFile, error) {
	c.mu.Lock()
	if file, held, err := kept(); held {
		c.mu.Unlock()
		return file, err
	}
	read, joined := c.reads[key]
	if !joined {
		if err := ctx.Err(); err != nil {
			c.mu.Unlock()
			return GitHubSnippetFile{}, err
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
		return GitHubSnippetFile{}, ctx.Err()
	case <-read.done:
		return read.file, read.err
	}
}
