package collect

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// TraceSources is what a collection reads of one trace manifest (Config.TraceManifests): its
// SHA-256, and each source run its traces name, by repository, with the attempts they name.
type TraceSources struct {
	Digest string
	Runs   map[string]map[int64][]int
}

// tracedRuns is each run the trace manifests of a collection name, by repository, each once, with
// the attempts its traces name, and the SHA-256 of each manifest, in the order given, which a
// resume is held to.
type tracedRuns struct {
	runs    map[string]map[int64][]int
	digests []string
}

// readTraceManifests reads each trace manifest the configuration names with its decoder
// (Config.ReadTraceManifest, the strict decoder `capacity run` reads the manifest with,
// capacity.ReadTraceManifest), before the collection sends any request: a manifest the decoder
// refuses stops the collection there.
func readTraceManifests(cfg Config) (tracedRuns, error) {
	out := tracedRuns{runs: map[string]map[int64][]int{}}
	if len(cfg.TraceManifests) == 0 {
		return out, nil
	}
	if cfg.ReadTraceManifest == nil {
		return tracedRuns{}, errors.New("collect: trace manifests are named with no decoder to read them")
	}
	for _, path := range cfg.TraceManifests {
		sources, err := cfg.ReadTraceManifest(path)
		if err != nil {
			return tracedRuns{}, fmt.Errorf("collect: %w", err)
		}
		out.digests = append(out.digests, sources.Digest)
		for repo, runs := range sources.Runs {
			if !raw.IsRepositoryName(repo) {
				return tracedRuns{}, fmt.Errorf("collect: trace manifest %s names %q, which is no repository", path, repo)
			}
			if out.runs[repo] == nil {
				out.runs[repo] = map[int64][]int{}
			}
			for id, attempts := range runs {
				for _, attempt := range attempts {
					if !slices.Contains(out.runs[repo][id], attempt) {
						out.runs[repo][id] = append(out.runs[repo][id], attempt)
					}
				}
			}
		}
	}
	return out, nil
}

// readTraced reads each run the trace manifests name, once whatever the attempts its traces name:
// the run (GET /repos/{owner}/{repo}/actions/runs/{run_id}), which keeps its physical head and its
// attempt, into raw.TracedRunsDir, and every page of its jobs of every attempt with their steps
// (filter=all), into raw.TracedJobsDir. Those are its only reads: a trace manifest enables no other
// capacity read, of its repositories or of any other. A repository whose owner no token is given
// for is named among the inputs the window lacks. A collection with no output directory (GitWants)
// reads none of them.
func (c *collection) readTraced(ctx context.Context) error {
	if c.out == "" {
		return nil
	}
	for _, repo := range sortedKeys(c.traced.runs) {
		name := c.canonicalRepo(repo)
		r := &repoReads{name: name, owner: ownerOf(name)}
		if _, held := c.github.tokenFor(r.owner); !held {
			c.cannotRead("repository", name, ReasonNoToken, fmt.Sprintf("no GitHub token of %s was given for the runs a trace manifest names", r.owner))
			continue
		}
		runs := c.traced.runs[repo]
		for _, id := range slices.Sorted(maps.Keys(runs)) {
			if err := c.readTracedRun(ctx, r, id, runs[id]); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *collection) readTracedRun(ctx context.Context, r *repoReads, id int64, attempts []int) error {
	run := strconv.FormatInt(id, 10)
	name := capacityPath(r.name, raw.TracedRunsDir, run+".json")
	body, held, err := c.reuse(name)
	if err != nil {
		return err
	}
	if !held {
		first := c.repository(r.name).JoinPath("actions", "runs", run)
		before := c.counts.GitHubReads
		read, _, err := c.github.read(ctx, r.owner, first)
		fmt.Fprintf(c.stderr(), "collect: GET %s: %d requests\n", first.Path, c.counts.GitHubReads-before)
		if err != nil {
			return err
		}
		if body, err = raw.CompactPage(read); err != nil {
			return err
		}
	}
	parsed, err := raw.ParseRun(body)
	if err != nil {
		return fmt.Errorf("collect: traced run %d: %w", id, err)
	}
	if parsed.ID != id {
		return fmt.Errorf("collect: the read of traced run %d answered run %d", id, parsed.ID)
	}
	if !held {
		if err := c.put(name, body); err != nil {
			return err
		}
	}
	first := paged(c.repository(r.name).JoinPath("actions", "runs", run, "jobs"))
	q := first.Query()
	q.Set("filter", "all")
	first.RawQuery = q.Encode()
	pages, err := c.capacityPages(ctx, r, capacityPath(r.name, raw.TracedJobsDir, run+".jsonl"), first)
	if err != nil {
		return err
	}
	total, seen, read := -1, map[int64]bool{}, map[int]bool{}
	for _, page := range pages {
		count, jobs, err := raw.ParseJobs(page)
		if err != nil {
			return err
		}
		if total >= 0 && count != total {
			return fmt.Errorf("collect: job page totals disagree for traced run %d", id)
		}
		total = count
		for _, job := range jobs {
			if job.RunID != id || seen[job.ID] {
				return fmt.Errorf("collect: job %d is repeated or belongs to another run than traced run %d", job.ID, id)
			}
			seen[job.ID], read[job.Attempt] = true, true
		}
	}
	if len(seen) != total {
		return fmt.Errorf("collect: traced run %d returned %d of %d jobs", id, len(seen), total)
	}
	slices.Sort(attempts)
	for _, attempt := range attempts {
		if !read[attempt] {
			fmt.Fprintf(c.stderr(), "collect: %s: traced run %d's jobs hold no job of attempt %d, which a trace names\n", r.name, id, attempt)
		}
	}
	return nil
}
