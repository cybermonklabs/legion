package collect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

type sourceRequest struct{ repository, revision, path string }

// workflowPath strips the run path's optional @ref without treating the ref as
// an immutable revision. Only a source-provided SHA can identify a source tree.
func workflowPath(p string) string {
	p, _, _ = strings.Cut(p, "@")
	if sourcePath(p) && strings.HasPrefix(p, ".github/workflows/") {
		return p
	}
	return ""
}

func referencedSource(repo string, w raw.ReferencedWorkflow) (sourceRequest, bool) {
	p, _, _ := strings.Cut(w.Path, "@")
	if i := strings.Index(p, "/.github/workflows/"); i >= 0 {
		repo, p = p[:i], p[i+1:]
	}
	return sourceRequest{repo, w.SHA, p}, raw.IsRepositoryName(repo) && raw.IsCommitSHA(w.SHA) && sourcePath(p)
}

var checkoutSHA = regexp.MustCompile(`(?:^|\s)([0-9a-f]{40})\s*$`)

func (c *collection) sourceRequests(ctx context.Context, r *repoReads, logs map[int64]raw.CheckoutLog, candidate string) []sourceRequest {
	requests := map[sourceRequest]bool{}
	add := func(repo, revision, file string) {
		if raw.IsRepositoryName(repo) && raw.IsCommitSHA(revision) && sourcePath(file) {
			requests[sourceRequest{repo, revision, file}] = true
		}
	}
	// Index the base record once. Runs need an interval and its preceding tip,
	// not a new scan of the repository's entire activity history.
	base := make([]raw.Activity, 0, len(r.activity))
	for _, entry := range r.activity {
		if entry.SourceRepository == r.name && entry.MovesTip("refs/heads/"+r.defaultBranch) {
			base = append(base, entry)
		}
	}
	// Equal-time entries keep the raw scan's first-source tie break.
	slices.Reverse(base)
	slices.SortStableFunc(base, func(a, b raw.Activity) int { return a.At.Compare(b.At) })
	for _, run := range r.capacityRuns {
		file := workflowPath(run.Path)
		add(r.name, run.HeadSHA, file)
		for _, reference := range run.ReferencedWorkflows {
			if request, valid := referencedSource(r.name, reference); valid {
				requests[request] = true
				// A revision of the event ref also supplies the caller's file.
				if request.repository == r.name && (reference.Ref == run.HeadBranch || reference.Ref == "refs/heads/"+run.HeadBranch || strings.HasPrefix(reference.Ref, "refs/pull/")) {
					add(r.name, reference.SHA, file)
				}
			}
		}
		for _, pull := range run.PullRequestRefs {
			add(r.name, pull.Base.SHA, file)
			add(r.name, pull.Base.SHA, ".github/CODEOWNERS")
		}
		for _, line := range logs[run.ID].Lines {
			if match := checkoutSHA.FindStringSubmatch(line); match != nil {
				add(r.name, match[1], file)
			}
		}
		// Retain files for all possible base tips between event creation and
		// execution, including the preceding tip. cr-select proves which was used.
		if file != "" && needsCheckout(run, r.name) {
			preceding := sort.Search(len(base), func(i int) bool { return base[i].At.After(run.Created) })
			if preceding > 0 {
				add(r.name, base[preceding-1].After, file)
			}
			from := sort.Search(len(base), func(i int) bool { return !base[i].At.Before(run.Created) })
			for i := from; i < len(base) && base[i].At.Before(c.end); i++ {
				if !run.Started.IsZero() && base[i].At.After(run.Started) {
					break
				}
				add(r.name, base[i].Before, file)
				add(r.name, base[i].After, file)
			}
		}
	}
	for _, n := range r.numbers {
		add(r.name, r.pulls[n].BaseSHA, ".github/CODEOWNERS")
	}
	from := sort.Search(len(base), func(i int) bool { return !base[i].At.Before(c.reach) })
	if from > 0 {
		add(r.name, base[from-1].After, ".github/CODEOWNERS")
	}
	for i := from; i < len(base) && base[i].At.Before(c.end); i++ {
		add(r.name, base[i].Before, ".github/CODEOWNERS")
		add(r.name, base[i].After, ".github/CODEOWNERS")
	}
	paths := r.workflowPaths
	if dir, held := c.gitDir(r.name); held && candidate != "" {
		if run := c.clone(dir).read(ctx, nil, "ls-tree", "-r", "--name-only", "-z", candidate, "--", ".github/workflows"); run.ok() {
			paths = strings.Split(strings.TrimSuffix(string(run.stdout), "\x00"), "\x00")
		}
	}
	for _, p := range paths {
		if p = workflowPath(p); p != "" {
			add(r.name, candidate, p)
		}
	}
	add(r.name, candidate, ".github/CODEOWNERS")
	out := make([]sourceRequest, 0, len(requests))
	for request := range requests {
		if request.revision != strings.Repeat("0", 40) {
			out = append(out, request)
		}
	}
	slices.SortFunc(out, func(a, b sourceRequest) int {
		if order := strings.Compare(a.repository, b.repository); order != 0 {
			return order
		}
		if order := strings.Compare(a.revision, b.revision); order != 0 {
			return order
		}
		return strings.Compare(a.path, b.path)
	})
	return out
}

func (c *collection) candidateRevision(ctx context.Context, r *repoReads) (string, error) {
	if body, held, err := c.held(capacityPath(r.name, "coverage.json")); err != nil {
		return "", err
	} else if held {
		var coverage raw.CapacityCoverage
		if err := json.Unmarshal(body, &coverage); err != nil {
			return "", err
		}
		return coverage.CandidateRevision, nil
	}
	if dir, held := c.gitDir(r.name); held {
		run := c.clone(dir).read(ctx, nil, "rev-parse", "--verify", "HEAD^{commit}")
		if run.ok() {
			sha := strings.TrimSpace(string(run.stdout))
			if raw.IsCommitSHA(sha) {
				return sha, nil
			}
		}
	}
	return "", nil
}

func (c *collection) readSources(ctx context.Context, r *repoReads, logs map[int64]raw.CheckoutLog) (string, error) {
	candidate, err := c.candidateRevision(ctx, r)
	if err != nil {
		return "", err
	}
	for _, request := range c.sourceRequests(ctx, r, logs, candidate) {
		name := capacityPath(r.name, "sources", capacityKey(request.repository+"\x00"+request.revision+"\x00"+request.path)+".json")
		if _, held, err := c.reuse(name); err != nil {
			return "", err
		} else if held {
			continue
		}
		file, read, err := c.readSource(ctx, request)
		if err != nil {
			return "", err
		}
		if !read {
			continue
		}
		if err := c.putCapacity(name, file); err != nil {
			return "", err
		}
	}
	return candidate, nil
}

// readSource reads one immutable file from local git, else with a GET of the contents
// route. Only an answer about the file itself is a source file a resume takes whole:
// its bytes, or GitHub's 404 of that path at that revision. A refusal for now, a spent
// rate limit or a refused credential ends the collection with its error, after the
// reader's own retries and waits, so a resume reads the file again. With no token of the
// owner, the file is an input the window lacks (cannotRead) and read is false.
func (c *collection) readSource(ctx context.Context, request sourceRequest) (file raw.SourceFile, read bool, err error) {
	file = raw.SourceFile{Repository: request.repository, Revision: request.revision, Path: request.path,
		ReadAt: time.Now().UTC(), Source: "unreadable"}
	if c.cfg.Now != nil {
		file.ReadAt = c.cfg.Now().UTC()
	}
	if dir, held := c.gitDir(request.repository); held {
		run := c.clone(dir).read(ctx, nil, "show", request.revision+":"+request.path)
		if run.ok() {
			content, blob := raw.ParseContents(run.stdout)
			file.Content, file.BlobSHA, file.Source = &content, blob, "git"
			return file, true, nil
		}
	}
	if c.github == nil {
		file.Unavailable = "local git cannot read this immutable file; no network read was allowed"
		return file, true, nil
	}
	subject := request.repository + "@" + request.revision + ":" + request.path
	c.tried("source", subject)
	if _, held := c.github.tokenFor(ownerOf(request.repository)); !held {
		c.cannotRead("source", subject, ReasonNoToken, "no GitHub token of the file's owner was given")
		return raw.SourceFile{}, false, nil
	}
	first := c.repository(request.repository).JoinPath("contents", request.path)
	first.RawQuery = url.Values{"ref": {request.revision}}.Encode()
	before := c.counts.GitHubReads
	body, _, err := c.github.read(ctx, ownerOf(request.repository), first)
	fmt.Fprintf(c.stderr(), "collect: GET %s: %d requests\n", first.Path, c.counts.GitHubReads-before)
	switch {
	case errors.Is(err, errNotFound):
		file.Unavailable = "http-404"
		return file, true, nil
	case err != nil:
		return raw.SourceFile{}, false, err
	}
	content, blob := raw.ParseContents(body)
	file.Content, file.BlobSHA, file.Source = &content, blob, "contents"
	return file, true, nil
}

// LocalCapacitySources supplies candidate definitions from the caller's clone
// during `capacity inputs`. It shares the collector's no-transport git runner;
// it cannot fall back to GitHub, and changes neither raw files nor the clone.
func LocalCapacitySources(ctx context.Context, facts *raw.CapacityFacts, gitDirs map[string]string) error {
	c := &collection{cfg: Config{GitDirs: gitDirs}, guard: &gitGuard{limit: DefaultMemoryCap},
		reach: facts.Manifest.From.Add(-time.Duration(facts.Manifest.Before)), end: facts.Manifest.To.Add(time.Duration(facts.Manifest.After))}
	c.renames = map[string]string{}
	for _, renamed := range facts.Manifest.Renamed {
		c.renames[renamed.From] = renamed.To
	}
	for _, name := range sortedKeys(facts.Repositories) {
		factsRepo := facts.Repositories[name]
		if factsRepo.Coverage == nil || factsRepo.Coverage.OccupancyOnly {
			continue
		}
		if _, held := c.gitDir(name); !held {
			return fmt.Errorf("capacity inputs: no --git-dir clone of %s", name)
		}
		r := &repoReads{name: name, defaultBranch: factsRepo.DefaultBranch, capacityRuns: factsRepo.Runs,
			pulls: factsRepo.Pulls, numbers: slices.Sorted(maps.Keys(factsRepo.Pulls)), activity: factsRepo.Activity}
		for _, w := range factsRepo.Workflows {
			r.workflowPaths = append(r.workflowPaths, w.Path)
		}
		candidate := factsRepo.Coverage.CandidateRevision
		if candidate == "" {
			var err error
			candidate, err = c.candidateRevision(ctx, r)
			if err != nil {
				return err
			}
			factsRepo.Coverage.CandidateRevision = candidate
		}
		if candidate == "" {
			return fmt.Errorf("capacity inputs: clone of %s cannot resolve HEAD", name)
		}
		held := map[sourceRequest]bool{}
		for _, file := range factsRepo.Sources {
			held[sourceRequest{file.Repository, file.Revision, file.Path}] = true
		}
		for _, request := range c.sourceRequests(ctx, r, factsRepo.CheckoutLogs, candidate) {
			if held[request] {
				continue
			}
			file, read, err := c.readSource(ctx, request)
			if err != nil {
				return err
			}
			if read {
				factsRepo.Sources = append(factsRepo.Sources, file)
			}
		}
	}
	return nil
}
