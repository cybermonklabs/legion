package collect

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

func capacityPath(repo string, parts ...string) string {
	return rawPath(append([]string{raw.RawCapacityDir, raw.RepoDir(repo)}, parts...)...)
}

func capacityKey(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func (c *collection) putCapacity(name string, value any) error {
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return c.put(name, body)
}

// capacityPages takes whole files on resume, written at whichever page size, and validates every
// page with the same parser as raw.Build. Fresh pages are atomically published as one listing,
// the one capacityListing read whole.
func (c *collection) capacityPages(ctx context.Context, r *repoReads, name string, first *url.URL) ([]json.RawMessage, error) {
	pages, held, err := c.reuseLines(name)
	if err != nil {
		return nil, err
	}
	if !held {
		if pages, err = c.capacityListing(ctx, r, first); err != nil {
			return nil, err
		}
	}
	for i, page := range pages {
		if err := raw.ParseCapacityFileValue(name, page); err != nil {
			return nil, fmt.Errorf("collect: %s page %d: %w", name, i+1, err)
		}
	}
	if !held {
		for i, page := range pages {
			compact, err := raw.CompactPage(page)
			if err != nil {
				return nil, err
			}
			pages[i] = compact
		}
		if err := c.putLines(name, pages, true); err != nil {
			return nil, err
		}
	}
	return pages, nil
}

// capacityPageSizes is each page size a capacity listing is read at, the largest first, each
// half the one before. A page too large for GitHub to serve can answer a 5xx, or no whole answer
// within the client's timeout, on every read: page 2 of a run's 195 jobs at 100 a page answered
// 502 Bad Gateway through every retry of two whole collections, while the same listing read
// whole at 50 and at 30 a page.
var capacityPageSizes = [...]int{pageSize, pageSize / 2, pageSize / 4}

// capacityListing reads the listing first starts at each size of capacityPageSizes in turn, each
// from its first page, and answers the pages of the first size that reads it whole. A page the
// reader still meets a refusal for now on after its own retries (retryableGitHub: a 5xx, no whole
// answer) ends that size's read and drops its pages; any other failure, a 404, a rate limit or
// another 4xx, ends the listing as it is, with no other size, and a listing so refused at every
// size fails naming the path and each size. It prints every request all sizes sent on one line,
// with each size refused and the size that read. An inventory whose page paths are its evidence
// (readCensusInventory) is no capacity listing and takes no other size.
func (c *collection) capacityListing(ctx context.Context, r *repoReads, first *url.URL) ([]json.RawMessage, error) {
	before := c.counts.GitHubReads
	var refused []string
	var last error
	for _, size := range capacityPageSizes {
		listing := *first
		q := listing.Query()
		q.Set("per_page", strconv.Itoa(size))
		listing.RawQuery = q.Encode()
		read := 0
		pages, err := c.github.pageListing(ctx, r.owner, &listing, func(string, string) { read++ })
		if !retryableGitHub(err) {
			outcome := ""
			if len(refused) > 0 {
				outcome = "; after the reader's retries, " + strings.Join(refused, ", ")
				if err == nil {
					outcome += fmt.Sprintf("; per_page=%d read the listing whole", size)
				}
			}
			fmt.Fprintf(c.stderr(), "collect: GET %s: %d requests%s\n", first.Path, c.counts.GitHubReads-before, outcome)
			return pages, err
		}
		what := "got no whole answer"
		var refusal *serverRefusal
		if errors.As(err, &refusal) {
			what = fmt.Sprintf("answered %d %s", refusal.status, http.StatusText(refusal.status))
		}
		refused = append(refused, fmt.Sprintf("per_page=%d page %d %s", size, read+1, what))
		last = err
	}
	fmt.Fprintf(c.stderr(), "collect: GET %s: %d requests; after the reader's retries, %s\n", first.Path,
		c.counts.GitHubReads-before, strings.Join(refused, ", "))
	return nil, fmt.Errorf("collect: GET %s: GitHub served the listing whole at no page size tried, after the reader's "+
		"retries (%s): %w", first.Path, strings.Join(refused, ", "), last)
}

func paged(first *url.URL) *url.URL {
	q := first.Query()
	q.Set("per_page", strconv.Itoa(pageSize))
	first.RawQuery = q.Encode()
	return first
}

// readCensus keeps the named, base-filtered census and an exhaustive created-order
// repository inventory. Current base and updated_at cannot prove historical membership.
func (c *collection) readCensus(ctx context.Context, r *repoReads) error {
	branches := map[string]bool{}
	if r.defaultBranch != "" {
		branches[r.defaultBranch] = true
	}
	for _, number := range r.numbers {
		if branch := r.pulls[number].BaseRef; branch != "" {
			branches[branch] = true
		}
	}
	for _, run := range r.runs {
		if run.Group != nil {
			branches[run.Group.Base] = true
		}
	}
	if len(branches) == 0 {
		return fmt.Errorf("collect: %s names no default or recorded base branch for the census", r.name)
	}
	for _, branch := range sortedKeys(branches) {
		name := capacityPath(r.name, "census", capacityKey(branch)+".jsonl")
		pages, held, err := c.reuseLines(name)
		if err != nil {
			return err
		}
		if !held {
			first := paged(c.repository(r.name).JoinPath("pulls"))
			q := first.Query()
			q.Set("state", "all")
			q.Set("base", branch)
			q.Set("sort", "updated")
			q.Set("direction", "desc")
			first.RawQuery = q.Encode()
			before := c.counts.GitHubReads
			for next := first; next != nil; {
				if len(pages) == pageLimit {
					return fmt.Errorf("collect: census of %s exceeds %d pages", r.name, pageLimit)
				}
				body, link, err := c.github.read(ctx, r.owner, next)
				if err != nil {
					return err
				}
				pulls, err := raw.ParsePulls(body)
				if err != nil {
					return err
				}
				compact, err := raw.CompactPage(body)
				if err != nil {
					return err
				}
				pages = append(pages, compact)
				old := false
				for _, pull := range pulls {
					if pull.Updated.IsZero() {
						return fmt.Errorf("collect: census pull request %s#%d lacks updated_at", r.name, pull.Number)
					}
					old = old || pull.Updated.Before(c.reach)
				}
				next = nil
				if match := nextPage.FindStringSubmatch(link); match != nil && !old {
					next, err = url.Parse(match[1])
					if err != nil || next.Scheme != c.github.api.Scheme || next.Host != c.github.api.Host {
						return fmt.Errorf("collect: census next page is not at the GitHub API")
					}
				}
			}
			fmt.Fprintf(c.stderr(), "collect: GET %s/pulls?base=%s: %d requests\n", c.repository(r.name).Path, url.QueryEscape(branch), c.counts.GitHubReads-before)
			if err := c.putLines(name, pages, true); err != nil {
				return err
			}
		}
		if err := c.keepCensusPages(r, pages); err != nil {
			return err
		}
	}
	if err := c.readCensusInventory(ctx, r); err != nil {
		return err
	}
	slices.Sort(r.numbers)
	r.numbers = slices.Compact(r.numbers)
	return c.readPullRequests(ctx, r)
}

func (c *collection) readCapacityRuns(ctx context.Context, r *repoReads) error {
	name := capacityPath(r.name, "runs.jsonl")
	pages, held, err := c.reuseLines(name)
	if err != nil {
		return err
	}
	if held {
		for _, page := range pages {
			_, runs, err := raw.ParseRuns(page)
			if err != nil {
				return err
			}
			r.capacityRuns = append(r.capacityRuns, runs...)
		}
	} else {
		listing := &repoReads{name: r.name, owner: r.owner}
		before := c.counts.GitHubReads
		if err := c.readRunRange(ctx, listing, "", c.reach, c.end, &pages); err != nil {
			return err
		}
		fmt.Fprintf(c.stderr(), "collect: GET %s/actions/runs (all events): %d requests\n", c.repository(r.name).Path, c.counts.GitHubReads-before)
		r.capacityRuns = listing.runs
		for i, page := range pages {
			compact, err := raw.CompactPage(page)
			if err != nil {
				return err
			}
			pages[i] = compact
		}
		if err := c.putLines(name, pages, true); err != nil {
			return err
		}
	}
	seen := map[int64]bool{}
	for _, run := range r.capacityRuns {
		if seen[run.ID] {
			return fmt.Errorf("collect: all-events listing repeats run %d", run.ID)
		}
		seen[run.ID] = true
	}
	fmt.Fprintf(c.stderr(), "collect: %s: %d all-event runs; reading every attempt's jobs\n", r.name, len(r.capacityRuns))
	return nil
}

func (c *collection) readCapacityJobs(ctx context.Context, r *repoReads) error {
	r.capacityJobs = map[int64][]raw.Job{}
	for _, run := range r.capacityRuns {
		name := capacityPath(r.name, "jobs", strconv.FormatInt(run.ID, 10)+".jsonl")
		first := paged(c.repository(r.name).JoinPath("actions", "runs", strconv.FormatInt(run.ID, 10), "jobs"))
		q := first.Query()
		q.Set("filter", "all")
		first.RawQuery = q.Encode()
		pages, err := c.capacityPages(ctx, r, name, first)
		if err != nil {
			return err
		}
		total := -1
		seen := map[int64]bool{}
		for _, page := range pages {
			count, jobs, err := raw.ParseJobs(page)
			if err != nil {
				return err
			}
			if total >= 0 && count != total {
				return fmt.Errorf("collect: job page totals disagree for run %d", run.ID)
			}
			total = count
			for _, job := range jobs {
				if job.RunID != run.ID || seen[job.ID] {
					return fmt.Errorf("collect: job %d is repeated or belongs to another run", job.ID)
				}
				seen[job.ID] = true
			}
			r.capacityJobs[run.ID] = append(r.capacityJobs[run.ID], jobs...)
		}
		if len(seen) != total {
			return fmt.Errorf("collect: run %d returned %d of %d jobs", run.ID, len(seen), total)
		}
	}
	return nil
}

// readCapacity reads the capacity facts of one repository the window's inputs name: its runs of
// every event, every attempt's jobs, its activity, each pull request's commits, each head's
// check runs, each reviewer's permission, its workflow list, checkout lines, the cancellation
// lines of each actor job's log and the cancel annotations of each cancelled run, and source files.
// Only a collection that names a census repository reads them, of every repository it reads;
// one that names none reads no capacity fact of any repository its inputs name and writes no
// capacity file, and an occupancy repository is read for its runs and jobs either way
// (readOccupancy).
func (c *collection) readCapacity(ctx context.Context, r *repoReads) error {
	// GitWants reads the census and git dependencies, not capacity-only data.
	if c.out == "" || c.cfg.CensusRepository == "" {
		return nil
	}
	if err := c.readCapacityRuns(ctx, r); err != nil {
		return err
	}
	if err := c.readCapacityJobs(ctx, r); err != nil {
		return err
	}
	if err := c.readActivity(ctx, r); err != nil {
		return err
	}
	heads := map[string]bool{}
	// A User's approval submitted before the reach can still stand inside it, so the
	// permission of each User who reviewed before the inputs' end is read once for the
	// repository, as it stands at the read. A Bot's review reads no permission.
	reviewers := map[string]bool{}
	for _, number := range r.numbers {
		pull := r.pulls[number]
		heads[pull.HeadSHA] = true
		for _, event := range r.timelines[number] {
			if event.Commit != "" {
				heads[event.Commit] = true
			}
			if event.Kind == raw.EventReviewed && event.At.Before(c.end) && event.ActorType == "User" {
				reviewers[event.Actor] = true
			}
		}
		first := paged(c.repository(r.name).JoinPath("pulls", strconv.Itoa(number), "commits"))
		if _, err := c.capacityPages(ctx, r, capacityPath(r.name, "commits", strconv.Itoa(number)+".jsonl"), first); err != nil {
			return err
		}
	}
	for _, run := range r.capacityRuns {
		if run.Group != nil {
			heads[run.HeadSHA] = true
		}
		for _, pull := range run.PullRequestRefs {
			heads[pull.Head.SHA] = true
		}
	}
	// A filter=latest listing an earlier collector left under raw.LatestCheckRunsDir stays as it
	// is: it holds only the newest report of each name, so the head is read again with
	// filter=all into raw.CheckRunsDir, where a later resume takes it whole.
	if err := c.reuseUnder(capacityPath(r.name, raw.LatestCheckRunsDir)); err != nil {
		return err
	}
	for _, head := range sortedKeys(heads) {
		if !raw.IsCommitSHA(head) {
			continue
		}
		// GitHub's default filter=latest serves only the newest check run of each name;
		// filter=all keeps the earlier reports of that name with their own ids and times.
		first := paged(c.repository(r.name).JoinPath("commits", head, "check-runs"))
		q := first.Query()
		q.Set("filter", "all")
		first.RawQuery = q.Encode()
		pages, err := c.capacityPages(ctx, r, capacityPath(r.name, raw.CheckRunsDir, head+".jsonl"), first)
		if err != nil {
			return err
		}
		total, read := -1, 0
		for _, page := range pages {
			count, checks, err := raw.ParseCheckRuns(page)
			if err != nil {
				return err
			}
			if total >= 0 && count != total {
				return fmt.Errorf("collect: check-run page totals disagree on %s", head)
			}
			total, read = count, read+len(checks)
		}
		if read != total {
			return fmt.Errorf("collect: %s returned %d of %d check runs", head, read, total)
		}
	}
	for _, login := range sortedKeys(reviewers) {
		name := capacityPath(r.name, "permissions", capacityKey(login)+".json")
		if _, held, err := c.reuse(name); err != nil {
			return err
		} else if held {
			continue
		}
		first := c.repository(r.name).JoinPath("collaborators", login, "permission")
		before := c.counts.GitHubReads
		body, _, err := c.github.read(ctx, r.owner, first)
		fmt.Fprintf(c.stderr(), "collect: GET %s: %d requests\n", first.Path, c.counts.GitHubReads-before)
		if err != nil {
			return err
		}
		permission, err := raw.ParsePermission(body)
		if err != nil {
			return err
		}
		if permission.User.Login != login {
			return fmt.Errorf("collect: permission response names another user than %s", login)
		}
		if err := c.putCapacity(name, raw.PermissionRead{ReadAt: c.github.clock().UTC(), Permission: permission}); err != nil {
			return err
		}
	}
	pages, err := c.capacityPages(ctx, r, capacityPath(r.name, "workflows.jsonl"), paged(c.repository(r.name).JoinPath("actions", "workflows")))
	if err != nil {
		return err
	}
	total, read := -1, 0
	for _, page := range pages {
		count, workflows, err := raw.ParseWorkflows(page)
		if err != nil {
			return err
		}
		if total >= 0 && total != count {
			return errors.New("collect: workflow page totals disagree")
		}
		total, read = count, read+len(workflows)
		for _, w := range workflows {
			r.workflowPaths = append(r.workflowPaths, w.Path)
		}
	}
	if total != read {
		return fmt.Errorf("collect: %s returned %d of %d workflows", r.name, read, total)
	}
	logs, err := c.readJobLogs(ctx, r)
	if err != nil {
		return err
	}
	if err := c.readCancelDiagnostics(ctx, r); err != nil {
		return err
	}
	candidate, err := c.readSources(ctx, r, logs)
	if err != nil {
		return err
	}
	return c.capacityCoverage(r, false, candidate)
}

// readActivity retains every page, including tips no ancestor walk can find and
// the page that establishes the tip at the opening bound. No time_period filter.
func (c *collection) readActivity(ctx context.Context, r *repoReads) error {
	type branch struct{ repository, ref string }
	refs := map[string]branch{}
	add := func(repo, ref string) {
		if repo != "" && ref != "" {
			refs[repo+"\x00"+ref] = branch{repo, "refs/heads/" + ref}
		}
	}
	add(r.name, r.defaultBranch)
	for _, n := range r.numbers {
		pull := r.pulls[n]
		add(r.name, pull.BaseRef)
		if pull.HeadRepo == "" {
			c.cannotRead("activity", fmt.Sprintf("%s#%d head", r.name, n), "unknown-repository", "GitHub names no head repository")
		} else {
			add(pull.HeadRepo, pull.HeadRef)
		}
	}
	for _, key := range sortedKeys(refs) {
		ref := refs[key]
		if _, held := c.github.tokenFor(ownerOf(ref.repository)); !held {
			c.cannotRead("activity", ref.repository+":"+ref.ref, ReasonNoToken, "no GitHub token of the head repository's owner was given")
			continue
		}
		first := paged(c.repository(ref.repository).JoinPath("activity"))
		q := first.Query()
		q.Set("ref", ref.ref)
		first.RawQuery = q.Encode()
		source := &repoReads{name: ref.repository, owner: ownerOf(ref.repository)}
		name := capacityPath(r.name, "activity", raw.RepoDir(ref.repository)+"@"+capacityKey(ref.ref)+".jsonl")
		pages, err := c.capacityPages(ctx, source, name, first)
		if err != nil {
			return err
		}
		for _, page := range pages {
			entries, err := raw.ParseActivity(page)
			if err != nil {
				return err
			}
			for i := range entries {
				entries[i].SourceRepository = ref.repository
			}
			r.activity = append(r.activity, entries...)
		}
	}
	return nil
}

func needsCheckout(run raw.Run, repository string) bool {
	if run.Event != "pull_request" && run.Event != "pull_request_review" && run.Event != "pull_request_target" {
		return false
	}
	for _, w := range run.ReferencedWorkflows {
		source, valid := referencedSource(repository, w)
		if valid && source.repository == repository && (w.Ref == "refs/heads/"+run.HeadBranch || strings.HasPrefix(w.Ref, "refs/pull/") || w.Ref == run.HeadBranch) {
			return false
		}
	}
	return true
}

// readJobLogs reads the log of each job a capacity fact needs one of, and keeps only the lines
// each fact needs, under a name of its own: the checkout lines of the first job that ran of the
// attempt of each run that needsCheckout (checkout/<run>.json), and the cancellation lines of
// each job of raw.CancelActs that ran (raw.CancelLogsDir/<job>.json). A job that supplies both is
// read once, and a job each of whose files a resume holds is read not at all. A 404 or a 410 is
// the log unavailable, kept with its reason under each name; any other refusal ends the
// collection with no file of the log written, so `--resume` reads it again. It answers the
// checkout lines by run.
func (c *collection) readJobLogs(ctx context.Context, r *repoReads) (map[int64]raw.CheckoutLog, error) {
	logs := map[int64]raw.CheckoutLog{}
	for _, run := range r.capacityRuns {
		jobs := r.capacityJobs[run.ID]
		checkout := -1
		if needsCheckout(run, r.name) {
			checkout = slices.IndexFunc(jobs, func(j raw.Job) bool { return j.Ran() && j.Attempt == run.Attempt })
		}
		for i, job := range jobs {
			var checkoutName, cancelName string
			if i == checkout {
				checkoutName = capacityPath(r.name, "checkout", strconv.FormatInt(run.ID, 10)+".json")
				body, held, err := c.reuse(checkoutName)
				if err != nil {
					return nil, err
				}
				if held {
					log, err := raw.ParseCheckoutLog(body)
					if err != nil {
						return nil, err
					}
					logs[run.ID], checkoutName = log, ""
				}
			}
			act, actor := raw.CancelActOf(run, job)
			if actor && job.Ran() {
				cancelName = capacityPath(r.name, raw.CancelLogsDir, strconv.FormatInt(job.ID, 10)+".json")
				if _, held, err := c.reuse(cancelName); err != nil {
					return nil, err
				} else if held {
					cancelName = ""
				}
			}
			if checkoutName == "" && cancelName == "" {
				continue
			}
			body, readAt, unavailable, err := c.readJobLog(ctx, r, job.ID)
			if err != nil {
				return nil, err
			}
			if checkoutName != "" {
				log := raw.CheckoutLog{JobID: job.ID, ReadAt: readAt, Lines: []string{}, Unavailable: unavailable}
				if unavailable == "" {
					if log, err = raw.FilterCheckoutLog(job.ID, readAt, bytes.NewReader(body)); err != nil {
						return nil, err
					}
				}
				if err := c.putCapacity(checkoutName, log); err != nil {
					return nil, err
				}
				logs[run.ID] = log
			}
			if cancelName != "" {
				log := raw.CancelLog{JobID: job.ID, RunID: job.RunID, Attempt: job.Attempt, Act: act, ReadAt: readAt,
					Lines: []raw.CancelLine{}, Unavailable: unavailable}
				if unavailable == "" {
					if log, err = raw.FilterCancelLog(job, act, readAt, bytes.NewReader(body)); err != nil {
						return nil, err
					}
				}
				if err := c.putCapacity(cancelName, log); err != nil {
					return nil, err
				}
			}
		}
	}
	return logs, nil
}

// readJobLog reads one job's log, with one request counted and printed: its bytes and the time it
// was read, or the reason GitHub has none (unavailableReason).
func (c *collection) readJobLog(ctx context.Context, r *repoReads, job int64) ([]byte, time.Time, string, error) {
	before := c.counts.GitHubReads
	first := c.repository(r.name).JoinPath("actions", "jobs", strconv.FormatInt(job, 10), "logs")
	body, _, err := c.github.read(ctx, r.owner, first)
	fmt.Fprintf(c.stderr(), "collect: GET %s: %d requests\n", first.Path, c.counts.GitHubReads-before)
	unavailable, err := unavailableReason(err)
	return body, c.github.clock().UTC(), unavailable, err
}

// readCancelDiagnostics reads, for each run that concluded cancelled, the annotations GitHub
// attached to the check run of one of its jobs (raw.CancelDiagnosticJob), every page at 100 a
// page, and keeps only those naming a concurrency group or a forced cancel's actor
// (raw.CancelDiagnosticsDir/<run>.json). A run none of whose jobs ran and concluded cancelled
// has nothing read and no file, which the capacity input names; a job that links no check run
// is kept unavailable with no read. A 404 or a 410 is the annotations unavailable, kept with its
// reason; any other refusal ends the collection with no file of them written, so `--resume`
// reads them again.
func (c *collection) readCancelDiagnostics(ctx context.Context, r *repoReads) error {
	for _, run := range r.capacityRuns {
		if run.Conclusion != "cancelled" {
			continue
		}
		job, found := raw.CancelDiagnosticJob(run, r.capacityJobs[run.ID])
		if !found {
			continue
		}
		name := capacityPath(r.name, raw.CancelDiagnosticsDir, strconv.FormatInt(run.ID, 10)+".json")
		if _, held, err := c.reuse(name); err != nil {
			return err
		} else if held {
			continue
		}
		check, linked := job.CheckRunID()
		d := raw.CancelDiagnostics{RunID: run.ID, Attempt: job.Attempt, JobID: job.ID, CheckRunID: check,
			ReadAt: c.github.clock().UTC(), Annotations: []raw.CancelAnnotation{}, Unavailable: "no-check-run-url"}
		if linked {
			first := paged(c.repository(r.name).JoinPath("check-runs", strconv.FormatInt(check, 10), "annotations"))
			before := c.counts.GitHubReads
			pages, err := c.github.pages(ctx, r.owner, first)
			fmt.Fprintf(c.stderr(), "collect: GET %s: %d requests\n", first.Path, c.counts.GitHubReads-before)
			if d.Unavailable, err = unavailableReason(err); err != nil {
				return err
			}
			d.ReadAt = c.github.clock().UTC()
			if d.Unavailable == "" {
				if d, err = raw.FilterCancelAnnotations(job, check, d.ReadAt, pages); err != nil {
					return fmt.Errorf("collect: GET %s: %w", first.Path, err)
				}
			}
		}
		if err := c.putCapacity(name, d); err != nil {
			return err
		}
	}
	return nil
}

// unavailableReason is the reason a GitHub read that answered that it has no such input keeps
// that input as unavailable: a 404 or a 410. Any other refusal is no answer about the input and
// is answered as the error it is.
func unavailableReason(err error) (string, error) {
	var refused *serverRefusal
	switch {
	case errors.Is(err, errNotFound):
		return "http-404", nil
	case errors.As(err, &refused) && refused.status == http.StatusGone:
		return "http-410", nil
	}
	return "", err
}

func (c *collection) readOccupancy(ctx context.Context) error {
	if c.out == "" {
		return nil
	}
	for _, name := range slices.Compact(slices.Sorted(slices.Values(c.cfg.OccupancyRepositories))) {
		// A name GitHub renamed a project repository from, which an input gives it, is that
		// repository's, however the configuration spells it.
		if canonical := c.canonicalRepo(name); slices.ContainsFunc(c.repos, func(r *repoReads) bool { return r.name == canonical }) {
			return fmt.Errorf("collect: occupancy-only repository %s is also a project repository (%s)", name, canonical)
		}
		r := &repoReads{name: name, owner: ownerOf(name)}
		if err := c.readCapacityRuns(ctx, r); err != nil {
			return err
		}
		if err := c.readCapacityJobs(ctx, r); err != nil {
			return err
		}
		if err := c.capacityCoverage(r, true, ""); err != nil {
			return err
		}
		c.occupancy = append(c.occupancy, raw.OccupancyRepository{Repository: name, From: c.reach, End: c.end})
		c.occupancyReads = append(c.occupancyReads, r)
	}
	return nil
}

func (c *collection) capacityCoverage(r *repoReads, occupancy bool, candidate string) error {
	name := capacityPath(r.name, "coverage.json")
	if _, held, err := c.reuse(name); err != nil || held {
		return err
	}
	return c.putCapacity(name, raw.CapacityCoverage{Repository: r.name, From: c.reach, End: c.end,
		ReadAt: c.github.clock().UTC(), OccupancyOnly: occupancy, CandidateRevision: candidate})
}

// sourcePath rejects references that could make git show or a contents request
// read anything other than a repository-relative workflow or CODEOWNERS file.
func sourcePath(p string) bool {
	return path.Clean(p) == p && !strings.ContainsAny(p, "\\:\x00") &&
		(p == ".github/CODEOWNERS" || strings.HasPrefix(p, ".github/workflows/"))
}
