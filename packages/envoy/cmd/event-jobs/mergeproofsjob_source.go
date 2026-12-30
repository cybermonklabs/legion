package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/codesurvival"
)

type mergeProofSource struct {
	Repository        string `json:"repository"`
	RepositoryID      uint64 `json:"repository_id"`
	DefaultRef        string `json:"default_ref"`
	WalkFromExclusive string `json:"walk_from_exclusive"`
}

var mergeProofRepositoryName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9_.-]+$`)

func readMergeProofSources(path string) ([]mergeProofSource, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	var sources []mergeProofSource
	if err := decoder.Decode(&sources); err != nil {
		return nil, err
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		return nil, errors.New("the sources file must contain one JSON array")
	}
	if len(sources) == 0 {
		return nil, errors.New("the sources file has no staged repository binding")
	}
	names := make(map[string]bool, len(sources))
	ids := make(map[uint64]bool, len(sources))
	for i, source := range sources {
		_, name, _ := strings.Cut(source.Repository, "/")
		if !mergeProofRepositoryName.MatchString(source.Repository) || name == "." || name == ".." || source.RepositoryID == 0 ||
			!strings.HasPrefix(source.DefaultRef, "refs/heads/") || !proofObjectID(source.WalkFromExclusive) ||
			strings.ToLower(source.WalkFromExclusive) != source.WalkFromExclusive {
			return nil, fmt.Errorf("invalid staged source binding at position %d", i+1)
		}
		key := strings.ToLower(source.Repository)
		if names[key] || ids[source.RepositoryID] {
			return nil, fmt.Errorf("duplicate staged source name or repository ID at position %d", i+1)
		}
		names[key], ids[source.RepositoryID] = true, true
	}
	return sources, nil
}

func (j *mergeProofsJob) verifySource(ctx context.Context, source mergeProofSource) error {
	if err := j.github.err; err != nil {
		return err
	}
	owner, name, _ := strings.Cut(source.Repository, "/")
	repo, _, err := j.github.rest.Repositories.Get(ctx, owner, name)
	if err != nil {
		return fmt.Errorf("read the staged repository identity from GitHub: %w", err)
	}
	if repo.GetFullName() != source.Repository || repo.GetID() <= 0 || uint64(repo.GetID()) != source.RepositoryID {
		return errors.New("GitHub repository name or ID differs from the staged binding")
	}
	if branch := repo.GetDefaultBranch(); branch == "" || "refs/heads/"+branch != source.DefaultRef {
		return errors.New("GitHub default ref differs from the staged binding")
	}
	return nil
}

type mergeProofRange struct {
	read      *repoRead
	pairs     []mergePair
	preceding []codesurvival.Commit
}

func (j *mergeProofsJob) readProofRange(ctx context.Context, source mergeProofSource) (mergeProofRange, error) {
	if err := j.verifySource(ctx, source); err != nil {
		return mergeProofRange{}, err
	}
	last, err := j.store.lastRun(ctx, source.Repository)
	if err != nil {
		return mergeProofRange{}, fmt.Errorf("read the last successful git-facts run: %w", err)
	}
	if !proofObjectID(last.Tip) {
		return mergeProofRange{}, errors.New("git-facts has no valid successful tip for the staged repository")
	}
	dir := filepath.Join(j.workDir, "merge-proofs-clones", strconv.FormatUint(source.RepositoryID, 10)+".git")
	if _, err := os.Stat(filepath.Join(dir, "HEAD")); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return mergeProofRange{}, err
		}
		if _, err := j.git.gitOutput(ctx, dir, "init", "--quiet", "--bare"); err != nil {
			return mergeProofRange{}, err
		}
	} else if err != nil {
		return mergeProofRange{}, err
	}
	const localRef = "refs/merge-proofs/default"
	token, err := j.github.token.getFor(ctx, "/"+source.Repository+".git")
	if err != nil {
		return mergeProofRange{}, err
	}
	remote := j.gitBase + "/" + source.Repository + ".git"
	fetch := j.git.gitCommand(ctx, dir, "-c", "http.followRedirects=false", "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--", remote, "+"+source.DefaultRef+":"+localRef)
	fetch.Env = append(gitEnvironment(j.git.home, token), "GIT_NO_REPLACE_OBJECTS=1")
	if _, err := commandOutput(fetch, "fetch"); err != nil {
		return mergeProofRange{}, err
	}
	chain, err := j.git.firstParentChain(ctx, dir, localRef)
	if err != nil {
		return mergeProofRange{}, err
	}
	anchor, tip := -1, -1
	for i, commit := range chain {
		switch commit.SHA {
		case source.WalkFromExclusive:
			anchor = i
		}
		if commit.SHA == last.Tip {
			tip = i
		}
	}
	if anchor < 0 || tip < anchor {
		return mergeProofRange{}, errors.New("the binding anchor and successful git-facts tip do not describe an ordered first-parent range on the current default ref")
	}
	pairs := make([]mergePair, 0, tip-anchor)
	for i := anchor + 1; i <= tip; i++ {
		pairs = append(pairs, mergePair{SHA: chain[i].SHA, FirstParent: chain[i-1].SHA})
	}
	read := &repoRead{repo: codeRepository{name: source.Repository}, dir: dir, tip: last.Tip}
	return mergeProofRange{read: read, pairs: pairs, preceding: chain[:anchor+1]}, nil
}

func (r mergeProofRange) checkRegistryStart(repositoryID uint64, start time.Time, closes []mergedClose) error {
	type pullKey struct {
		sha    string
		number uint64
	}
	latestByPull := make(map[pullKey]int64)
	for _, close := range closes {
		if close.RepositoryID != repositoryID || close.Number == 0 {
			continue
		}
		key := pullKey{sha: close.SHA, number: close.Number}
		at := close.MergedMillis
		if latest := latestByPull[key]; latest == 0 || (at != 0 && at > latest) {
			latestByPull[key] = at
		}
	}
	required := make(map[string]int64)
	startMillis := start.UnixMilli()
	for pull, at := range latestByPull {
		if (at == 0 || at >= startMillis) && required[pull.sha] == 0 {
			required[pull.sha] = at
		}
	}
	for _, commit := range r.preceding {
		if mergedAt, excluded := required[commit.SHA]; excluded {
			if mergedAt == 0 {
				return fmt.Errorf("the binding anchor excludes a merge with unknown merge time: %s", commit.SHA)
			}
			return fmt.Errorf("the binding anchor excludes a merge at or after the registry start: %s", commit.SHA)
		}
	}
	return nil
}
