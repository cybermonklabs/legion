package core

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	dispatchgithub "github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var ErrGitHubSnippetUndrawable = errors.New("the path holds no lines to draw at its commit: no file, a file over the read's bound, or no whole UTF-8 text")

type GitHubSnippetFile struct {
	RepositoryID int64  `json:"-" dispatch:"private"`
	Commit, Path string `json:"-" dispatch:"private"`
	Content      string `json:"-" dispatch:"private"`
	resolvedAt   time.Time
	waited       bool
}

type gitHubSnippetBranch struct {
	commit, path string
	at           time.Time
}

type GitHubSnippetFiles struct {
	once        sync.Once
	mu          sync.Mutex
	Running     duty.Work       `json:"-" dispatch:"private"`
	Exit        context.Context `json:"-" dispatch:"private"`
	files       *bytelru.Cache[string, string]
	undrawable  *bytelru.Cache[string, string]
	branches    map[string]gitHubSnippetBranch
	reads       singleflight.Group
	generations map[string]int64
	now         func() time.Time
	hooks       snippetTestHooks
}

func (c *GitHubSnippetFiles) init() {
	c.once.Do(func() {
		c.files = bytelru.New[string, string](dispatchgithub.SnippetFilesBytes)
		c.undrawable = bytelru.New[string, string](dispatchgithub.SnippetUndrawableBytes)
		c.branches = map[string]gitHubSnippetBranch{}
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

// Read answers the file that blob names, and whether the caller waited for GitHub: because it asked for the file, or because
// another read did. A file that the process or the database holds needs no such wait.
func (c *GitHubSnippetFiles) Read(ctx context.Context, app *githubapp.Client, pool *store.Pool, reader dispatchgithub.Reader, as githubapp.Credential, generation int64, owner, name, blob string, segments []string) (file GitHubSnippetFile, waited bool, err error) {
	c.init()
	repository := owner + "/" + name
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
			if !held || !c.now().Before(answer.at.Add(dispatchgithub.SnippetBranchFresh)) {
				return GitHubSnippetFile{}, false, nil
			}
			commit, path = answer.commit, answer.path
		}
		key := gitHubSnippetFileKey(owner, name, commit, path)
		if _, undrawable := c.undrawable.Get(key); undrawable {
			return GitHubSnippetFile{}, true, ErrGitHubSnippetUndrawable
		}
		text, held := c.files.Get(key)
		id, content, _ := strings.Cut(text, "\n")
		repositoryID, _ := strconv.ParseInt(id, 10, 64)
		return GitHubSnippetFile{RepositoryID: repositoryID, Commit: commit, Path: path, Content: content}, held, nil
	}
	localKey := readKey + " " + GitHubReaderReadKey(reader.Key)
	file, err = c.Shared(ctx, localKey, kept, func(file GitHubSnippetFile, err error) {
		if file.Commit == "" {
			return
		}
		if _, held := c.generations[repository]; !held && len(c.generations) >= dispatchgithub.SnippetBranchesMax {
			for old := range c.generations {
				c.evictLocked(old)
				break
			}
		}
		key := gitHubSnippetFileKey(owner, name, file.Commit, file.Path)
		if err == nil {
			c.files.PutSize(key, strconv.FormatInt(file.RepositoryID, 10)+"\n"+file.Content, int64(len(file.Content)+len(key))+dispatchgithub.SnippetEntryBytes)
		} else if errors.Is(err, ErrGitHubSnippetUndrawable) {
			c.undrawable.PutSize(key, "", int64(len(key))+dispatchgithub.SnippetEntryBytes)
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
		waited := false
		load := func() (GitHubSnippetFile, bool, error) {
			var f dispatchgithub.File
			var at time.Time
			var held bool
			var err error
			if branchKey == "" {
				f, held, err = dispatchgithub.FileForNobody(ctx, pool, repository, candidates[0].Ref, candidates[0].Path)
			} else {
				f, at, held, err = dispatchgithub.BranchForNobody(ctx, pool, repository, blob, c.now())
			}
			file := GitHubSnippetFile{RepositoryID: f.RepositoryID, Commit: f.Commit, Path: f.Path, Content: f.Content, resolvedAt: at, waited: waited}
			if held && f.Undrawable {
				return file, true, ErrGitHubSnippetUndrawable
			}
			return file, held, err
		}
		for {
			if f, held, err := load(); held || err != nil {
				return f, err
			}
			a, err := dispatchgithub.Authority(ctx, pool, repository, reader)
			if err != nil {
				return GitHubSnippetFile{}, err
			}
			if verdict, _ := dispatchgithub.Judge(a.State); verdict == dispatchgithub.Deny {
				return GitHubSnippetFile{}, githubapp.ErrRepositoryUnreadable
			}
			claim, won, err := dispatchgithub.Claim(ctx, pool, repository, dispatchgithub.CacheKey(readKey))
			if err != nil {
				ReleaseGitHubSnippetClaim(ctx, pool, claim)
				return GitHubSnippetFile{}, err
			}
			if !won {
				if err := c.WaitForClaim(ctx, readKey); err != nil {
					return GitHubSnippetFile{}, err
				}
				waited = true
				continue
			}
			if f, held, err := load(); held || err != nil {
				ReleaseGitHubSnippetClaim(ctx, pool, claim)
				return f, err
			}
			a, err = dispatchgithub.Authority(ctx, pool, repository, reader)
			if err != nil {
				ReleaseGitHubSnippetClaim(ctx, pool, claim)
				return GitHubSnippetFile{}, err
			}
			credential := as
			if credential.GitHubUserID() == 0 {
				token, tokenErr := app.RepositoryToken(ctx, owner, name)
				if tokenErr != nil {
					ReleaseGitHubSnippetClaim(ctx, pool, claim)
					return GitHubSnippetFile{}, tokenErr
				}
				credential = githubapp.InstallationCredential(token)
			}
			found, fetchErr := app.FileAtRefs(ctx, credential, owner, name, candidates)
			var limited *githubapp.RateLimitError
			if credential.GitHubUserID() != 0 && errors.As(fetchErr, &limited) {
				if token, tokenErr := app.RepositoryToken(ctx, owner, name); tokenErr == nil {
					credential = githubapp.InstallationCredential(token)
					found, fetchErr = app.FileAtRefs(ctx, credential, owner, name, candidates)
				}
			}
			publication := GitHubSnippetPublication(claim, a.Generation, reader, credential, found.Repository, fetchErr)
			file := GitHubSnippetFile{}
			if found.Commit != "" {
				file = GitHubSnippetFile{RepositoryID: found.Repository.ID, Commit: found.Commit, Path: candidates[found.Candidate].Path, Content: found.Content, resolvedAt: c.now(), waited: true}
				confirmed := publication.Decision != nil && publication.Decision.Visibility != ""
				if fetchErr == nil || (confirmed && (errors.Is(fetchErr, notes.ErrFileTooLarge) || errors.Is(fetchErr, githubapp.ErrNotText))) {
					publication.Files = []dispatchgithub.File{{Commit: file.Commit, Path: file.Path, Content: file.Content, Undrawable: fetchErr != nil}}
					if branchKey != "" {
						publication.Blob, publication.ResolvedAt = blob, file.resolvedAt
					}
				}
			}
			var missing *githubapp.NoFileError
			if errors.As(fetchErr, &missing) && publication.Decision != nil && publication.Decision.Visibility != "" {
				for _, f := range missing.Missing {
					publication.Files = append(publication.Files, dispatchgithub.File{Commit: f.Commit, Path: f.Path, Undrawable: true})
				}
			}
			published, err := dispatchgithub.Publish(ctx, pool, claim, publication)
			if err != nil {
				ReleaseGitHubSnippetClaim(ctx, pool, claim)
				return GitHubSnippetFile{}, err
			}
			if !published {
				waited = true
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
	waited, file.waited = file.waited, false
	return file, waited, err
}

const gitHubSnippetReleaseBound = 2 * time.Second

func ReleaseGitHubSnippetClaim(ctx context.Context, pool *store.Pool, claim dispatchgithub.ReadClaim) {
	releasing, cancel := context.WithTimeout(context.WithoutCancel(ctx), gitHubSnippetReleaseBound)
	defer cancel()
	_ = dispatchgithub.Release(releasing, pool, claim)
}

func (c *GitHubSnippetFiles) keepBranch(key string, answer gitHubSnippetBranch) {
	if _, held := c.branches[key]; !held && len(c.branches) >= dispatchgithub.SnippetBranchesMax {
		for kept, old := range c.branches {
			if answer.at.Sub(old.at) >= dispatchgithub.SnippetBranchFresh {
				delete(c.branches, kept)
			}
		}
		for kept := range c.branches {
			if len(c.branches) < dispatchgithub.SnippetBranchesMax {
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
	look := func() (GitHubSnippetFile, bool, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		return kept()
	}
	if file, held, err := look(); held {
		return file, err
	}
	if err := ctx.Err(); err != nil {
		return GitHubSnippetFile{}, err
	}
	read := c.reads.DoChan(key, func() (any, error) {
		if file, held, err := look(); held {
			return file, err
		}
		if !c.Running.Begin(1) {
			return GitHubSnippetFile{}, ErrShuttingDown
		}
		defer c.Running.Done()
		readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dispatchgithub.SnippetReadTimeout)
		defer cancel()
		stopAtExit := OnContextEnd(c.Exit, cancel)
		defer stopAtExit()
		var file GitHubSnippetFile
		err := c.Exit.Err()
		if err == nil {
			file, err = fetch(readCtx)
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		keep(file, err)
		return file, err
	})
	select {
	case <-ctx.Done():
		return GitHubSnippetFile{}, ctx.Err()
	case answer := <-read:
		return answer.Val.(GitHubSnippetFile), answer.Err
	}
}
