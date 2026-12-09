package collect

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// DefaultGitHubAPI is GitHub's REST API, which a collection reads where its caller names no other
// (a GitHub Enterprise server's, or a test's).
const DefaultGitHubAPI = "https://api.github.com"

// The share of the GitHub quota a collection takes where its caller names one: it leaves the
// daemon and the other roles that share the installation's quota DefaultGitHubReserve requests,
// and sends at most DefaultGitHubRate requests a second.
const (
	DefaultGitHubReserve = 3000
	DefaultGitHubRate    = 0.6
)

// githubSlowestRate is the slowest pace a reader takes, one request an hour: a slower one is no
// pace a collection could finish under.
const githubSlowestRate = 1.0 / 3600

// pageSize is how many items a page of a GitHub listing holds, its largest, and pageLimit bounds
// the pages of one listing, so a listing that never ends is refused rather than read for ever.
const (
	pageSize  = 100
	pageLimit = 1000
)

// mergesMargin is how far before the inputs' reach a base branch's commits are listed from: a
// commit's first parent can be committed a little before it, so a walk through the reach's
// commits can pass through a commit of the margin with no read of its own.
const mergesMargin = 24 * time.Hour

// runsBound is the most runs GitHub's listing of a repository's Actions runs serves of one
// range; a range of as many is split in two, so no run of the window is left unread.
const runsBound = 1000

// The bounds of the waits for GitHub's rate limit. rateLimitLongestWait bounds one wait: an hour,
// the window of GitHub's primary limit, and five minutes more for the margin and a clock a little
// behind GitHub's. rateLimitWaits bounds the waits of one read, and rateLimitMargin is how long
// after x-ratelimit-reset the read is tried again.
const (
	rateLimitLongestWait = 65 * time.Minute
	rateLimitWaits       = 5
	rateLimitMargin      = 5 * time.Second
)

// nextPage is the next page's URL in a Link header GitHub writes on a listing's page.
var nextPage = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

// githubReader reads GitHub's REST API with a token an owner, GET alone: the token of the owner
// whose repositories a read names goes in the Authorization header of that request and nowhere
// else. The installation's quota is shared with the daemon and the other roles, so where reserve
// is set the reader leaves them part of it and where rate is set it spaces its own requests; a
// read the rate limit refuses waits out the time GitHub names, which it tells on stderr.
type githubReader struct {
	api     *url.URL
	tokens  map[string]string
	client  *http.Client
	wait    func(ctx context.Context, d time.Duration) error
	stderr  io.Writer
	now     func() time.Time
	reserve int
	rate    float64
	share   *githubShare
	reads   *int
	mu      *sync.Mutex
}

// githubShare is what the reader keeps of its use of the quota, under mu: the moment the reserve
// holds the next request until, with the answer that set it, and the moment the pace lets the
// next request go.
type githubShare struct {
	mu               sync.Mutex
	heldUntil        time.Time
	remaining, limit string
	next             time.Time
}

// newGitHubReader is the reader of the GitHub cfg names, counting its reads under mu.
func newGitHubReader(cfg Config, reads *int, mu *sync.Mutex) (*githubReader, error) {
	api, err := url.Parse(strings.TrimRight(cmp.Or(cfg.GitHubAPI, DefaultGitHubAPI), "/"))
	if err != nil || (api.Scheme != "https" && api.Scheme != "http") || api.Host == "" {
		return nil, fmt.Errorf("collect: %q is no http or https URL of GitHub's API", cfg.GitHubAPI)
	}
	// JoinPath keeps an empty base path relative, although URL.String adds the
	// slash for HTTP. Keep RequestURI evidence identical to the request sent.
	if api.Path == "" {
		api.Path = "/"
	}
	switch {
	case cfg.Reserve < 0:
		return nil, fmt.Errorf("collect: the GitHub reserve %d is below zero", cfg.Reserve)
	case math.IsNaN(cfg.Rate) || math.IsInf(cfg.Rate, 0) || cfg.Rate < 0 || (cfg.Rate > 0 && cfg.Rate < githubSlowestRate):
		return nil, fmt.Errorf("collect: the GitHub rate %v is no number of requests a second from one an hour up, nor 0 for no pacing",
			cfg.Rate)
	}
	return &githubReader{
		api: api, tokens: maps.Clone(cfg.GitHubTokens), client: &http.Client{Timeout: time.Minute}, wait: waitOf(cfg),
		stderr: stderrOf(cfg), now: cfg.Now, reserve: cfg.Reserve, rate: cfg.Rate, share: &githubShare{}, reads: reads, mu: mu,
	}, nil
}

// tokenFor is the token the reads of the owner's repositories carry: the owner's own, else the
// one given for every owner no entry names. held is false where the collection holds neither,
// and reads nothing of that owner's repositories.
func (r *githubReader) tokenFor(owner string) (token string, held bool) {
	if token, held = r.tokens[owner]; held {
		return token, true
	}
	token, held = r.tokens[""]
	return token, held
}

// clock is the reader's time now.
func (r *githubReader) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

// hold waits, before page is requested, while the reserve holds the next request, telling each
// such wait on stderr, then until the pace lets the request go. The lock is never held across a
// wait.
func (r *githubReader) hold(ctx context.Context, page *url.URL) error {
	s := r.share
	for {
		s.mu.Lock()
		now, until, remaining, limit := r.clock(), s.heldUntil, s.remaining, s.limit
		s.mu.Unlock()
		if !now.Before(until) {
			break
		}
		wait := until.Sub(now)
		if wait > rateLimitLongestWait {
			return fmt.Errorf("collect: GitHub's quota left %s requests, at or below the reserve of %d, until %s, %s from now, "+
				"past the %s one wait lasts at most", remaining, r.reserve, stamp(until), wait.Round(time.Second), rateLimitLongestWait)
		}
		fmt.Fprintf(r.stderr, "collect: GitHub's quota left %s of its %s requests, at or below the reserve of %d this collection "+
			"leaves the daemon and the other roles that share it; waiting %s, until %s, before GET %s\n",
			remaining, cmp.Or(limit, "?"), r.reserve, wait.Round(time.Second), stamp(until), page.Redacted())
		if err := r.wait(ctx, wait); err != nil {
			return err
		}
		r.release(until)
	}
	if r.rate <= 0 {
		return nil
	}
	s.mu.Lock()
	now := r.clock()
	slot := now
	if slot.Before(s.next) {
		slot = s.next
	}
	s.next = slot.Add(time.Duration(float64(time.Second) / r.rate))
	s.mu.Unlock()
	if !slot.After(now) {
		return nil
	}
	return r.wait(ctx, slot.Sub(now))
}

// release ends the reserve's hold where it ends by until: the reader waited for it otherwise, as
// for a rate limit's reset.
func (r *githubReader) release(until time.Time) {
	r.share.mu.Lock()
	defer r.share.mu.Unlock()
	if !r.share.heldUntil.After(until) {
		r.share.heldUntil = time.Time{}
	}
}

// spent reads an answer's headers for the quota left: one at or below the reserve holds the next
// request until the answer's reset and rateLimitMargin after it (hold).
func (r *githubReader) spent(header http.Header) {
	if r.reserve <= 0 {
		return
	}
	remaining, err := strconv.Atoi(header.Get("X-RateLimit-Remaining"))
	if err != nil || remaining > r.reserve {
		return
	}
	reset, err := strconv.ParseInt(header.Get("X-RateLimit-Reset"), 10, 64)
	if err != nil {
		return
	}
	r.share.mu.Lock()
	defer r.share.mu.Unlock()
	if until := time.Unix(reset, 0).Add(rateLimitMargin); until.After(r.share.heldUntil) {
		r.share.heldUntil = until
		r.share.remaining, r.share.limit = header.Get("X-RateLimit-Remaining"), header.Get("X-RateLimit-Limit")
	}
}

// pages reads first and every page its Link headers lead to, in order, each carrying the token
// of owner. A next page on another scheme or host than the API's is refused, so the token goes
// nowhere else.
func (r *githubReader) pages(ctx context.Context, owner string, first *url.URL) ([]json.RawMessage, error) {
	return r.pageListing(ctx, owner, first, nil)
}

// pageListing shares the paged reader with inventories that retain each actual
// request path and Link header as evidence of pagination and exhaustion.
func (r *githubReader) pageListing(ctx context.Context, owner string, first *url.URL, observed func(string, string)) ([]json.RawMessage, error) {
	var pages []json.RawMessage
	for next := first; next != nil; {
		if len(pages) == pageLimit {
			return nil, fmt.Errorf("collect: the listing %s runs past %d pages", first.Path, pageLimit)
		}
		if next.Scheme != r.api.Scheme || next.Host != r.api.Host {
			return nil, fmt.Errorf("collect: the next page is at %s://%s, not at the API's %s://%s",
				next.Scheme, next.Host, r.api.Scheme, r.api.Host)
		}
		body, link, err := r.read(ctx, owner, next)
		if err != nil {
			return nil, err
		}
		pages = append(pages, body)
		if observed != nil {
			observed(next.RequestURI(), link)
		}
		next = nil
		if match := nextPage.FindStringSubmatch(link); match != nil {
			if next, err = url.Parse(match[1]); err != nil {
				return nil, fmt.Errorf("collect: the next page %q is no URL: %w", match[1], err)
			}
		}
	}
	return pages, nil
}

// read reads one page, carrying the token of owner. A read GitHub refuses for now (a 5xx, no
// answer) is tried again with a growing wait, and one GitHub's rate limit refuses is tried again
// after the wait GitHub names, each wait told on stderr, at most rateLimitWaits times.
func (r *githubReader) read(ctx context.Context, owner string, page *url.URL) (json.RawMessage, string, error) {
	for waited := 0; ; waited++ {
		var body []byte
		var link string
		err := retry(ctx, r.wait, retryableGitHub, func() (err error) {
			body, link, err = r.get(ctx, owner, page)
			return err
		})
		var refusal *serverRefusal
		if !errors.As(err, &refusal) || !rateLimited(refusal) {
			return body, link, err
		}
		now := r.clock()
		at, wait := rateLimitWait(refusal, now, waited)
		switch {
		case waited == rateLimitWaits:
			return nil, "", fmt.Errorf("collect: GitHub's rate limit refuses the read again after %d waits, the most one read makes, "+
				"and names %s to try again: %w", rateLimitWaits, stamp(at), err)
		case wait > rateLimitLongestWait:
			return nil, "", fmt.Errorf("collect: GitHub's rate limit refuses the read until %s, %s from now, past the %s one wait "+
				"lasts at most: %w", stamp(at), at.Sub(now).Round(time.Second), rateLimitLongestWait, err)
		}
		fmt.Fprintf(r.stderr, "collect: GitHub's rate limit refused GET %s (%v); waiting %s, until %s, wait %d of at most %d "+
			"for this read\n", page.Redacted(), err, wait.Round(time.Second), stamp(now.Add(wait)), waited+1, rateLimitWaits)
		if err := r.wait(ctx, wait); err != nil {
			return nil, "", err
		}
		// The wait for the rate limit's reset is the reserve's wait too, which is not made twice.
		r.release(now.Add(wait))
	}
}

// get sends one GET to GitHub, carrying the token of the owner whose repositories it reads: its
// body and its Link header. It sends the request once the reader's share of the quota lets it
// (hold), and reads the quota the answer leaves (spent).
func (r *githubReader) get(ctx context.Context, owner string, page *url.URL) ([]byte, string, error) {
	token, held := r.tokenFor(owner)
	if !held {
		return nil, "", fmt.Errorf("collect: GET %s: no GitHub token of %s is given", page.Path, owner)
	}
	if err := r.hold(ctx, page); err != nil {
		return nil, "", err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, page.String(), nil)
	if err != nil {
		return nil, "", err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	if strings.Contains(page.Path, "/contents/") {
		request.Header.Set("Accept", "application/vnd.github.raw")
	}
	request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	request.Header.Set("Authorization", "Bearer "+token)
	r.mu.Lock()
	*r.reads++
	r.mu.Unlock()
	response, err := r.client.Do(request)
	if err != nil {
		return nil, "", fmt.Errorf("collect: GET %s: %w: %w", page.Path, errUnanswered, err)
	}
	defer response.Body.Close()
	r.spent(response.Header)
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, "", fmt.Errorf("collect: GET %s: %w: %w", page.Path, errUnanswered, err)
	}
	if response.StatusCode == http.StatusNotFound {
		return nil, "", fmt.Errorf("collect: GET %s: %w", page.Path, errNotFound)
	}
	if response.StatusCode/100 != 2 {
		return nil, "", &serverRefusal{what: "GitHub", target: page.Path, status: response.StatusCode,
			body: string(trimBody(body)), header: response.Header.Clone()}
	}
	return body, response.Header.Get("Link"), nil
}

// rateLimited says whether GitHub's rate limit refused the read, as the daemon reads every answer
// of GitHub's (githubrest.RateLimited): a 429, or a 403 with x-ratelimit-remaining 0, a
// retry-after or a message naming the secondary limit.
func rateLimited(refusal *serverRefusal) bool {
	response := &http.Response{StatusCode: refusal.status, Header: refusal.header}
	if response.Header == nil {
		response.Header = http.Header{}
	}
	return githubrest.RateLimited(response, []byte(refusal.body))
}

// rateLimitWait is when GitHub's rate limit, which refused a read after waited waits for it, lets
// the read be tried again, and how long from now to wait for it, as GitHub's REST documentation
// says: a retry-after of N seconds, N seconds from now, a day at most; else, with
// x-ratelimit-remaining 0, the x-ratelimit-reset epoch second, waited to rateLimitMargin past it;
// else a minute, doubled for each wait before.
func rateLimitWait(refusal *serverRefusal, now time.Time, waited int) (time.Time, time.Duration) {
	header := refusal.header
	if header == nil {
		header = http.Header{}
	}
	if seconds, err := strconv.ParseInt(header.Get("Retry-After"), 10, 64); err == nil && seconds > 0 {
		wait := time.Duration(min(seconds, int64(24*time.Hour/time.Second))) * time.Second
		return now.Add(wait), wait
	}
	if reset, err := strconv.ParseInt(header.Get("X-RateLimit-Reset"), 10, 64); err == nil && header.Get("X-RateLimit-Remaining") == "0" {
		if at := time.Unix(reset, 0); at.After(now) {
			return at, at.Add(rateLimitMargin).Sub(now)
		}
	}
	wait := time.Minute << waited
	return now.Add(wait), wait
}

// githubTooManyFiles is the message of GitHub's 422 refusal of a read of a pull request whose
// diff it cannot compute: the same read answered 200 OK five minutes later, so it is a refusal
// for now.
const githubTooManyFiles = "The request could not be processed because too many files changed"

// retryableGitHub says whether GitHub refused a read for now: a 5xx, its 422 of a pull request
// whose diff it cannot compute, or no whole answer. A refusal of its rate limit is tried again
// after the wait GitHub names instead.
func retryableGitHub(err error) bool {
	var refusal *serverRefusal
	if errors.As(err, &refusal) {
		return !rateLimited(refusal) && (refusal.status >= 500 || tooManyFiles(refusal))
	}
	return errors.Is(err, errUnanswered) && !errors.Is(err, context.Canceled)
}

// tooManyFiles says whether a refusal is GitHub's 422 of a pull request whose diff it cannot
// compute. No other 422 is one.
func tooManyFiles(refusal *serverRefusal) bool {
	return refusal.status == http.StatusUnprocessableEntity && strings.Contains(refusal.body, githubTooManyFiles)
}

// ReasonNoToken is why a collection read nothing of a repository: it holds no GitHub token of
// the repository's owner, so it could send no request for it. A window lists each such
// repository among the inputs it lacks.
const ReasonNoToken = "no-token"

// repoReads is what a collection read of one repository: its name and its owner, whose token
// each read of it carries, the pull requests it read with their timelines, the base branches of
// those, the first-parent commits of each branch, the window's Actions runs, and the reads of a
// merge state the window's log holds of it. unread is each pull request GitHub gave it none of,
// and commitPulls the pull requests GitHub lists of each commit it has read: both are read once
// however many walks ask for them. walks is the walk of each branch a resume replays
// (replayWalk), which this collection asks GitHub for no more.
type repoReads struct {
	name          string
	owner         string
	numbers       []int
	pulls         map[int]raw.PullRequest
	unread        map[int]bool
	timelines     map[int][]raw.TimelineEvent
	commitPulls   map[string]commitPullsRead
	walks         map[string][]raw.Merge
	branches      []string
	merges        []raw.RawMerge
	runs          []raw.Run
	reads         []mergeStateRead
	defaultBranch string
	capacityRuns  []raw.Run
	capacityJobs  map[int64][]raw.Job
	activity      []raw.Activity
	workflowPaths []string
}

// commitPullsRead is what GitHub lists of the pull requests of one commit as a collection read
// it: those pull requests, as the reader takes them, or that GitHub lists none of the commit at
// all. The answers themselves are not kept: a walk of a busy branch reads thousands of commits,
// and the bodies of their answers are hundreds of times the fields the walk places a commit by.
type commitPullsRead struct {
	pulls    []raw.PullRequest
	notFound bool
}

// ownerOf is the owner of the repository owner/name, whose token its reads carry.
func ownerOf(repo string) string {
	owner, _, _ := strings.Cut(repo, "/")
	return owner
}

// repository is the API URL of the repository.
func (c *collection) repository(name string) *url.URL {
	owner, repo, _ := strings.Cut(name, "/")
	return c.github.api.JoinPath("repos", owner, repo)
}

// chooseRepositories is each repository the window's inputs name, under the canonical name
// GitHub gives it: the repository of each issue the collection read, the one each read of a
// merge state names, and the one each attribution moves a pull request in, with the issues and
// the reads of every name of one repository read as that one repository's. A repository the
// configuration skips is read of nothing, and the manifest names it with the issues whose
// inputs name it; so is one whose owner the collection holds no token of, which the window
// lists among the inputs it lacks. The census repository is read whether an input names it or
// not, under the canonical name resolveCensus resolved its name to before the collection wrote
// anything, with the issues and the reads of every name of it: its pull requests are the
// population the collection was asked for.
func (c *collection) chooseRepositories(ctx context.Context) error {
	naming := map[string]map[string]bool{}
	name := func(repo, issue string) {
		if !raw.IsRepositoryName(repo) {
			return
		}
		if naming[repo] == nil {
			naming[repo] = map[string]bool{}
		}
		if issue != "" {
			naming[repo][issue] = true
		}
	}
	for _, key := range sortedKeys(c.issues) {
		facts := c.issues[key]
		name(facts.repo, key)
		for _, moved := range facts.attributions {
			name(moved.Repo, key)
		}
	}
	for _, read := range c.lines.reads {
		name(read.repo, read.issue)
	}
	// The census repository is read whether an input names it or not. A name of it that no
	// input gives is the configuration's alone, and no rename of the window's inputs.
	inputNamesCensus := naming[c.cfg.CensusRepository] != nil
	if c.cfg.CensusRepository != "" {
		name(c.cfg.CensusRepository, "")
	}
	byName := map[string]*repoReads{}
	for _, repo := range sortedKeys(naming) {
		if c.skips(repo) {
			c.skipped = append(c.skipped, raw.RawSkipped{Repo: repo, Issues: sortedKeys(naming[repo])})
			continue
		}
		// The census repository's name was resolved, and its owner's token held, before the
		// collection wrote anything (resolveCensus).
		canonical := c.census
		if repo != c.cfg.CensusRepository {
			if _, held := c.github.tokenFor(ownerOf(repo)); !held {
				c.cannotRead("repository", repo, ReasonNoToken, fmt.Sprintf("no GitHub token of %s was given", ownerOf(repo)))
				continue
			}
			resolved, read, err := c.resolveName(ctx, repo, nil)
			if err != nil {
				return err
			}
			if !read {
				continue
			}
			canonical = resolved
		}
		if canonical != repo && (repo != c.cfg.CensusRepository || inputNamesCensus) {
			c.renames[repo] = canonical
			c.renamed = append(c.renamed, raw.RawRenamed{From: repo, To: canonical})
		}
		reads, held := byName[canonical]
		if !held {
			reads = &repoReads{name: canonical, owner: ownerOf(canonical), pulls: map[int]raw.PullRequest{},
				unread: map[int]bool{}, timelines: map[int][]raw.TimelineEvent{},
				commitPulls: map[string]commitPullsRead{}, walks: map[string][]raw.Merge{}}
			byName[canonical] = reads
			reads.defaultBranch = c.defaultBranches[canonical]
			c.repos = append(c.repos, reads)
		}
		for _, read := range c.lines.reads {
			if read.repo == repo {
				reads.reads = append(reads.reads, read)
			}
		}
	}
	slices.SortFunc(c.repos, func(a, b *repoReads) int { return strings.Compare(a.name, b.name) })
	return nil
}

// resolveCensus resolves the census repository the configuration names to the canonical name
// GitHub gives it, by the read every name of the window's inputs is resolved by (resolveName):
// GitHub answers a name it renamed the repository from, its redirect followed, with the name the
// repository has now, and that repository is the one whose pull requests the collection
// discovers, read and recorded under that name. It runs before the collection writes its marker,
// so the marker and the manifest name the canonical one, and it holds a resume to the census
// repository each record of the directory names (heldCensus): a resume that names the same
// repository by any name GitHub answers with that canonical name carries the collection on, and
// one that adds a census repository to a collection that named none, drops it or names another
// is refused before it writes anything. A canonical name the configuration skips or reads for
// occupancy alone is refused as the name given is (Config.check), and so is a census repository
// whose owner's token the collection does not hold, under either name.
func (c *collection) resolveCensus(ctx context.Context) error {
	given := c.cfg.CensusRepository
	refuse := func(scope heldCensus, now string) error {
		return c.anotherWindow(scope.record, []string{fmt.Sprintf("censusRepository (%s in the directory, %s)",
			cmp.Or(scope.repository, "none"), now)})
	}
	for _, scope := range c.scopes {
		if (scope.repository == "") != (given == "") {
			return refuse(scope, cmp.Or(given, "none")+" now")
		}
	}
	if given == "" {
		return nil
	}
	if _, held := c.github.tokenFor(ownerOf(given)); !held {
		return fmt.Errorf("collect: the census repository %s: no GitHub token of %s was given", given, ownerOf(given))
	}
	canonical, read, err := c.resolveName(ctx, given, func(canonical string) error {
		named, now := canonical, canonical+" now"
		if canonical != given {
			named = fmt.Sprintf("%s, which GitHub names %s,", given, canonical)
			now = fmt.Sprintf("%s now, GitHub's name for %s", canonical, given)
		}
		if slices.Contains(c.cfg.SkipRepositories, canonical) || slices.Contains(c.cfg.OccupancyRepositories, canonical) {
			return fmt.Errorf("collect: the census repository %s is skipped or read for occupancy alone", named)
		}
		if _, held := c.github.tokenFor(ownerOf(canonical)); !held {
			return fmt.Errorf("collect: the census repository %s needs a GitHub token of %s, and none was given", named, ownerOf(canonical))
		}
		for _, scope := range c.scopes {
			if scope.repository != canonical {
				return refuse(scope, now)
			}
		}
		return nil
	})
	switch {
	case err != nil:
		return err
	case !read:
		return fmt.Errorf("collect: the census repository %s could not be read; GitHub has no such repository", given)
	}
	c.census = canonical
	return nil
}

// resolveName is the repository's canonical name, which the collection reads it under: the
// full_name of GET /repos/<owner>/<name>, the name GitHub gives the repository whichever of its
// names the read took, since GitHub answers a read of a name it has renamed with a redirect to
// the repository under the name it has now. read is false for a repository GitHub does not
// have, which the collection reads nothing more of and the window lists among the inputs it
// lacks. accept, where given, is told the canonical name before the collection writes anything
// of the answer, and refuses a name the caller may not take.
//
// A collection that names a census repository keeps the answer under the name it read
// (capacity/<owner>__<repo>/repository.json), whose default branch its census lists, and a
// resume takes that file whole. One that names none writes no capacity file at all and reads
// each name again on a resume, as it reads every name.
func (c *collection) resolveName(ctx context.Context, repo string, accept func(canonical string) error) (canonical string, read bool, err error) {
	c.tried("repository", repo)
	keeps := c.cfg.CensusRepository != ""
	name := capacityPath(repo, "repository.json")
	var body []byte
	reused := false
	if keeps {
		if body, reused, err = c.reuse(name); err != nil {
			return "", false, err
		}
	}
	if !reused {
		body, _, err = c.github.read(ctx, ownerOf(repo), c.repository(repo))
	}
	switch {
	case errors.Is(err, errNotFound):
		c.cannotRead("repository", repo, "http-404", "GitHub has no such repository")
		return "", false, nil
	case err != nil:
		return "", false, fmt.Errorf("collect: the repository %s: %w", repo, err)
	}
	canonical, err = raw.ParseRepositoryName(body)
	if err != nil {
		return "", false, fmt.Errorf("collect: the repository %s: %w", repo, err)
	}
	c.tried("repository", canonical)
	if accept != nil {
		if err := accept(canonical); err != nil {
			return "", false, err
		}
	}
	var metadata struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := json.Unmarshal(body, &metadata); err != nil {
		return "", false, err
	}
	if c.defaultBranches == nil {
		c.defaultBranches = map[string]string{}
	}
	c.defaultBranches[canonical] = metadata.DefaultBranch
	if keeps && !reused {
		if err := c.put(name, body); err != nil {
			return "", false, err
		}
	}
	if _, held := c.github.tokenFor(ownerOf(canonical)); !held {
		c.cannotRead("repository", canonical, ReasonNoToken, fmt.Sprintf("no GitHub token of %s was given", ownerOf(canonical)))
		return "", false, nil
	}
	return canonical, true, nil
}

// canonicalRepo is the name the collection reads the repository under: the name GitHub renamed
// it to where an input names it by a name it had before, else the name given.
func (c *collection) canonicalRepo(repo string) string {
	if to, renamed := c.renames[repo]; renamed {
		return to
	}
	return repo
}

// readGitHub reads each repository the window's inputs name: its Actions runs, each pull request
// of the window's issues and of the queue's other entries with its timeline, each base branch's
// commits with the pull request GitHub records as merged as each, and each queue's settings.
func (c *collection) readGitHub(ctx context.Context) error {
	if err := c.chooseRepositories(ctx); err != nil {
		return err
	}
	if err := c.writeDiscoveryScope(); err != nil {
		return err
	}
	for _, repo := range c.repos {
		if err := c.readRuns(ctx, repo); err != nil {
			return err
		}
		if err := c.readPullRequests(ctx, repo); err != nil {
			return err
		}
		// Only the census repository's whole population of pull requests is read; another
		// repository is read for the pull requests the window's inputs name.
		if repo.name == c.census {
			if err := c.readCensus(ctx, repo); err != nil {
				return err
			}
		}
		if err := c.readMerges(ctx, repo); err != nil {
			return err
		}
		if err := c.readSettings(ctx, repo); err != nil {
			return err
		}
		if err := c.readCapacity(ctx, repo); err != nil {
			return err
		}
	}
	if err := c.readOccupancy(ctx); err != nil {
		return err
	}
	return c.readTraced(ctx)
}

// readRuns reads the Actions runs of the window's reach, of the merge groups and of the pull
// requests, and writes each page as it was served. A range GitHub's listing would cut at
// runsBound runs is read as two halves, so no run of the window is left unread. A resume whose
// directory holds the file of an event takes its pages for the answers they are and sends no
// request for them.
func (c *collection) readRuns(ctx context.Context, r *repoReads) error {
	for _, event := range []string{"merge_group", "pull_request"} {
		name := rawPath(raw.RawRunsDir, raw.RepoDir(r.name), event+".jsonl")
		pages, reused, err := c.reuseLines(name)
		if err != nil {
			return err
		}
		if reused {
			for _, page := range pages {
				_, runs, err := raw.ParseRuns(page)
				if err != nil {
					return fmt.Errorf("collect: the %s runs of %s: %w", event, r.name, err)
				}
				r.runs = append(r.runs, runs...)
			}
			continue
		}
		if err := c.readRunRange(ctx, r, event, c.reach, c.end, &pages); err != nil {
			return err
		}
		if len(pages) == 0 {
			continue
		}
		if err := c.putLines(name, pages, true); err != nil {
			return err
		}
	}
	return nil
}

// readRunRange reads the runs of one event in [from, to), splitting the range in two while its
// listing holds as many runs as GitHub serves of one range.
func (c *collection) readRunRange(ctx context.Context, r *repoReads, event string, from, to time.Time,
	pages *[]json.RawMessage,
) error {
	first := c.repository(r.name).JoinPath("actions", "runs")
	first.RawQuery = url.Values{
		"event":    {event},
		"created":  {createdRange(from, to)},
		"per_page": {strconv.Itoa(pageSize)},
	}.Encode()
	if event == "" {
		query := first.Query()
		query.Del("event")
		first.RawQuery = query.Encode()
	}
	body, link, err := c.github.read(ctx, r.owner, first)
	if err != nil {
		return fmt.Errorf("collect: the %s runs of %s in [%s, %s): %w", event, r.name, stamp(from), stamp(to), err)
	}
	total, runs, err := raw.ParseRuns(body)
	if err != nil {
		return fmt.Errorf("collect: the %s runs of %s: %w", event, r.name, err)
	}
	if total >= runsBound && to.Sub(from) > time.Second {
		middle := from.Add(to.Sub(from) / 2).Truncate(time.Second)
		if !middle.After(from) || !middle.Before(to) {
			return fmt.Errorf("collect: %s has %d runs inside an indivisible created-time range", r.name, total)
		}
		if err := c.readRunRange(ctx, r, event, from, middle, pages); err != nil {
			return err
		}
		return c.readRunRange(ctx, r, event, middle, to, pages)
	}
	if total >= runsBound {
		return fmt.Errorf("collect: %s has %d runs in one second; GitHub's %d-run bound prevents a complete read", r.name, total, runsBound)
	}
	readCount := len(runs)
	rangePages := 1
	*pages = append(*pages, body)
	r.runs = append(r.runs, runs...)
	for next := link; next != ""; {
		match := nextPage.FindStringSubmatch(next)
		if match == nil {
			break
		}
		page, err := url.Parse(match[1])
		if err != nil {
			return fmt.Errorf("collect: the next page %q of the %s runs of %s is no URL: %w", match[1], event, r.name, err)
		}
		if page.Scheme != c.github.api.Scheme || page.Host != c.github.api.Host {
			return fmt.Errorf("collect: the next page of the %s runs of %s is at %s://%s, not at the API's %s://%s",
				event, r.name, page.Scheme, page.Host, c.github.api.Scheme, c.github.api.Host)
		}
		body, next, err = c.github.read(ctx, r.owner, page)
		if err != nil {
			return fmt.Errorf("collect: the %s runs of %s: %w", event, r.name, err)
		}
		count, more, err := raw.ParseRuns(body)
		if err != nil {
			return fmt.Errorf("collect: the %s runs of %s: %w", event, r.name, err)
		}
		if count != total {
			return fmt.Errorf("collect: run page totals disagree for %s: %d and %d", r.name, total, count)
		}
		*pages = append(*pages, body)
		readCount += len(more)
		rangePages++
		if rangePages > pageLimit {
			return fmt.Errorf("collect: runs of %s exceed %d pages", r.name, pageLimit)
		}
		r.runs = append(r.runs, more...)
	}
	if readCount != total {
		return fmt.Errorf("collect: runs of %s returned %d of %d runs; refusing an incomplete listing", r.name, readCount, total)
	}
	return nil
}

// createdRange is [from, to) as GitHub's created filter writes a range, whose end it takes as
// one it holds: a second before to.
func createdRange(from, to time.Time) string {
	return from.UTC().Format(time.RFC3339) + ".." + to.Add(-time.Second).UTC().Format(time.RFC3339)
}

// readPullRequests reads each pull request of the repository the window's issues name, each one
// an attribution moves and each entry of the queue the window's merge groups hold, with its whole
// timeline, and writes each as an input of the raw directory. An issue that names the repository
// by a name GitHub renamed it from names this one, so a pull request of it is read once. A pull
// request GitHub does not have is an input the window lacks, and its timeline is not read.
func (c *collection) readPullRequests(ctx context.Context, r *repoReads) error {
	numbers := map[int]bool{}
	for _, number := range r.numbers {
		numbers[number] = true
	}
	for named := range c.lines.pulls {
		if facts, held := c.issues[named.issue]; held && c.canonicalRepo(facts.repo) == r.name && named.number > 0 {
			numbers[named.number] = true
		}
	}
	for _, facts := range c.issues {
		for _, moved := range facts.attributions {
			if c.canonicalRepo(moved.Repo) == r.name && moved.Number > 0 {
				numbers[moved.Number] = true
			}
		}
	}
	for _, read := range r.reads {
		if read.number > 0 {
			numbers[read.number] = true
		}
	}
	for _, run := range r.runs {
		if run.Group != nil && run.Group.PullRequest > 0 {
			numbers[run.Group.PullRequest] = true
		}
	}
	r.numbers = slices.Sorted(maps.Keys(numbers))
	for _, number := range r.numbers {
		body, held, err := c.readPull(ctx, r, number)
		if err != nil {
			return err
		}
		if !held {
			continue
		}
		if body != nil {
			if err := c.put(rawPath(raw.RawPullsDir, raw.RepoDir(r.name), strconv.Itoa(number)+".json"), body); err != nil {
				return err
			}
		}
		if _, held := r.timelines[number]; held {
			continue
		}
		timeline := rawPath(raw.RawTimelinesDir, raw.RepoDir(r.name), strconv.Itoa(number)+".jsonl")
		pages, reused, err := c.reuseLines(timeline)
		if err != nil {
			return err
		}
		if !reused {
			subject := fmt.Sprintf("%s#%d", r.name, number)
			c.tried("timeline", subject)
			pages, err = c.github.pages(ctx, r.owner, c.timelineURL(r.name, number))
			if errors.Is(err, errNotFound) {
				c.cannotRead("timeline", subject, "http-404", "GitHub has no timeline of it")
				continue
			}
			if err != nil {
				return fmt.Errorf("collect: the timeline of %s#%d: %w", r.name, number, err)
			}
		}
		events, err := raw.ParseTimeline(bytesOf(pages)...)
		if err != nil {
			return fmt.Errorf("collect: the timeline of %s#%d: %w", r.name, number, err)
		}
		r.timelines[number] = events
		if reused {
			continue
		}
		if err := c.putLines(timeline, pages, true); err != nil {
			return err
		}
	}
	r.numbers = slices.DeleteFunc(r.numbers, func(number int) bool { _, held := r.pulls[number]; return !held })
	return nil
}

// timelineURL is the first page of a pull request's timeline.
func (c *collection) timelineURL(repo string, number int) *url.URL {
	first := c.repository(repo).JoinPath("issues", strconv.Itoa(number), "timeline")
	first.RawQuery = url.Values{"per_page": {strconv.Itoa(pageSize)}}.Encode()
	return first
}

// readPull reads one pull request whole and keeps it. held is false where GitHub has none of it,
// or still refuses to read it after the reader's tries because it cannot compute its diff, each
// of which is an input the window lacks, kept so that a second read of that pull request sends
// no request of its own. The body is the caller's to write, and is nil where the pull request is
// one this collection has already (a resume's directory holds its file, or another read of the
// repository read it).
func (c *collection) readPull(ctx context.Context, r *repoReads, number int) (json.RawMessage, bool, error) {
	if _, held := r.pulls[number]; held {
		return nil, true, nil
	}
	if r.unread[number] {
		return nil, false, nil
	}
	subject := fmt.Sprintf("%s#%d", r.name, number)
	kept := func(body []byte) (json.RawMessage, bool, error) {
		pull, err := raw.ParsePullRequest(body)
		if err != nil {
			return nil, false, fmt.Errorf("collect: the pull request %s: %w", subject, err)
		}
		r.pulls[number] = pull
		return body, true, nil
	}
	if body, reused, err := c.reuse(rawPath(raw.RawPullsDir, raw.RepoDir(r.name), strconv.Itoa(number)+".json")); err != nil {
		return nil, false, err
	} else if reused {
		if _, _, err := kept(body); err != nil {
			return nil, false, err
		}
		return nil, true, nil
	}
	c.tried("pull-request", subject)
	body, _, err := c.github.read(ctx, r.owner, c.repository(r.name).JoinPath("pulls", strconv.Itoa(number)))
	var refusal *serverRefusal
	switch {
	case errors.Is(err, errNotFound):
		c.cannotRead("pull-request", subject, "http-404", "GitHub has no such pull request")
		r.unread[number] = true
		return nil, false, nil
	case errors.As(err, &refusal) && tooManyFiles(refusal):
		c.cannotRead("pull-request", subject, fmt.Sprintf("http-%d", refusal.status), githubTooManyFiles)
		r.unread[number] = true
		return nil, false, nil
	case err != nil:
		return nil, false, fmt.Errorf("collect: the pull request %s: %w", subject, err)
	}
	return kept(body)
}

// readMerges reads the first-parent commits of each base branch the repository's pull requests
// and merge groups name, places each at the merge event GitHub records of it, and writes those
// that landed before the inputs' end: the commits before the reach among them, which the
// verdicts of the window's heads rest on. A resume whose directory holds the file of those
// merges whole takes it and walks nothing (reuseMerges); one that holds the answers of the walk
// of the collection before it takes every one of them and sends no request for one (replayWalk).
func (c *collection) readMerges(ctx context.Context, r *repoReads) error {
	branches := map[string]bool{}
	for _, number := range r.numbers {
		if base := r.pulls[number].BaseRef; base != "" {
			branches[base] = true
		}
	}
	for _, run := range r.runs {
		if run.Group != nil && run.Group.Base != "" {
			branches[run.Group.Base] = true
		}
	}
	r.branches = sortedKeys(branches)
	c.replayWalk(r)
	if reused, err := c.reuseMerges(r); err != nil || reused {
		return err
	}
	var merges []raw.RawMerge
	for _, branch := range r.branches {
		walked, err := c.readBranch(ctx, r, branch)
		if err != nil {
			return err
		}
		merges = append(merges, walked...)
	}
	slices.SortStableFunc(merges, func(a, b raw.RawMerge) int { return a.At.Compare(b.At) })
	r.merges = merges
	if len(merges) == 0 {
		return nil
	}
	lines := make([]json.RawMessage, 0, len(merges))
	for _, merge := range merges {
		line, err := json.Marshal(merge)
		if err != nil {
			return fmt.Errorf("collect: encode a merge of %s: %w", r.name, err)
		}
		lines = append(lines, line)
	}
	return c.putLines(rawPath(raw.RawMergesDir, raw.RepoDir(r.name)+".jsonl"), lines, true)
}

// reuseMerges takes the repository's merges where the resume's directory holds them whole: the
// walk that placed them is one request a commit over the thousands of commits of a busy base
// branch, and the file holds what it placed. A directory whose collection finished holds that
// file and no answer of the walk at all, which went with the collection as it finished
// (dropRecords), so the file is the one record of the walk such a resume has. It says whether
// it took the file.
func (c *collection) reuseMerges(r *repoReads) (bool, error) {
	lines, held, err := c.reuseLines(rawPath(raw.RawMergesDir, raw.RepoDir(r.name)+".jsonl"))
	if err != nil || !held {
		return false, err
	}
	merges := make([]raw.RawMerge, 0, len(lines))
	for at, line := range lines {
		var merge raw.RawMerge
		if err := json.Unmarshal(line, &merge); err != nil {
			return false, fmt.Errorf("collect: the merge %d of %s of the collection before this one: %w",
				at+1, r.name, err)
		}
		merges = append(merges, merge)
	}
	r.merges = merges
	return true, nil
}

// readBranch is the first-parent commits of one base branch that landed before the inputs' end,
// each at the time GitHub records its merge: the walk of GitHub's listing from the branch's tip,
// which reaches mergesMargin before the inputs' reach and ends mergesMargin past the inputs'
// end (walkOf).
func (c *collection) readBranch(ctx context.Context, r *repoReads, branch string) ([]raw.RawMerge, error) {
	walk, err := c.walkOf(ctx, r, branch)
	if err != nil {
		return nil, err
	}
	merges := make([]raw.RawMerge, 0, len(walk))
	for _, commit := range walk {
		merge, err := c.mergeEvent(ctx, r, branch, commit)
		if err != nil {
			return nil, err
		}
		if merge.At.Before(c.end) {
			merges = append(merges, merge)
		}
	}
	return merges, nil
}

// walkOf is the first-parent chain of one base branch the walk reads, oldest first: GitHub's
// listing of the branch from its tip, walked from first parent to first parent, without the
// commits committed more than mergesMargin past the inputs' end. The listing runs to the tip
// the branch has now, which on a busy repository is thousands of commits past the window, and
// each commit of the walk costs a request of its own; the margin is kept because GitHub can
// record the merge of a commit a little before the commit itself.
//
// The listing is not asked for with an `until` of its own, which would spare its own pages: a
// listing bounded that way starts at the newest commit of the whole history before the bound,
// and on a branch that holds merge commits that is a commit of a side branch more often than
// not, so the chain walked from it would not be the branch's. Measured on a base branch of
// 8,623 commits, 1,108 of them first-parent: of 42 bounds sampled, four hours apart, 22 had a
// side branch's commit as the newest commit before them.
func (c *collection) walkOf(ctx context.Context, r *repoReads, branch string) ([]raw.Merge, error) {
	if walk, replayed := r.walks[branch]; replayed {
		return walk, nil
	}
	first := c.repository(r.name).JoinPath("commits")
	first.RawQuery = url.Values{
		"sha":      {branch},
		"since":    {c.reach.Add(-mergesMargin).UTC().Truncate(time.Second).Format(time.RFC3339)},
		"per_page": {strconv.Itoa(pageSize)},
	}.Encode()
	lacked := c.unreadCount()
	subject := r.name + ":" + branch
	c.tried("commits", subject)
	pages, err := c.github.pages(ctx, r.owner, first)
	if errors.Is(err, errNotFound) {
		c.cannotRead("commits", subject, "http-404", "GitHub has no such branch")
		return nil, c.keepWalk(walkAnswer{Repo: r.name, Branch: branch, Unread: c.unreadSince(lacked)})
	}
	if err != nil {
		return nil, fmt.Errorf("collect: the commits of %s %s: %w", r.name, branch, err)
	}
	walk, lacking, err := raw.ParseMerges(branch, bytesOf(pages)...)
	if err != nil {
		return nil, fmt.Errorf("collect: the commits of %s %s: %w", r.name, branch, err)
	}
	// The listing is asked for from mergesMargin before the reach, so the walk of a branch older
	// than that bound always ends at a first parent no page holds. That branch's history covers
	// the window all the same: the walk is cut only where it ended inside the reach, with the
	// commits before that moment unread.
	if lacking != "" && len(walk) > 0 && walk[0].At.After(c.reach) {
		c.cannotRead("commits", subject, "cut-history",
			fmt.Sprintf("GitHub's listing since %s lacks the first parent %s, and the oldest commit it holds of the branch is of %s, "+
				"after the window's reach at %s", stamp(c.reach.Add(-mergesMargin)), lacking, stamp(walk[0].At), stamp(c.reach)))
	}
	bound := c.end.Add(mergesMargin)
	walk = slices.DeleteFunc(walk, func(commit raw.Merge) bool { return commit.At.After(bound) })
	return walk, c.keepWalk(walkAnswer{Repo: r.name, Branch: branch, Held: true, Commits: walkedCommits(walk),
		Unread: c.unreadSince(lacked)})
}

// mergeEvent is one first-parent commit of a branch placed at GitHub's merge event of it: the
// pull request whose merge_commit_sha is the commit, whose base is the branch and which merged.
// The pull request the commit's squash suffix names is a hint, read first and taken where it
// matches; else the pull requests GitHub lists of the commit are read and the one that matches is
// taken. A commit GitHub records no such merge of keeps its committer's time, an estimate. What
// GitHub lists of a commit, and its having none of it, are kept, so a commit the walks of two
// branches share is read once, and each answer goes into the walk's own file, which a resume
// takes it from (keepWalk).
func (c *collection) mergeEvent(ctx context.Context, r *repoReads, branch string, commit raw.Merge) (raw.RawMerge, error) {
	estimate := raw.RawMerge{SHA: commit.SHA, At: commit.At.UTC(), Committed: commit.At.UTC(), Branch: branch}
	landed := func(pull raw.PullRequest) raw.RawMerge {
		return raw.RawMerge{SHA: commit.SHA, At: pull.Merged.UTC(), Committed: commit.At.UTC(), Branch: branch,
			PR: pull.Number, Event: true}
	}
	matches := func(pull raw.PullRequest) bool {
		return pull.MergeCommit == commit.SHA && pull.BaseRef == branch && !pull.Merged.IsZero()
	}
	if commit.PR != 0 {
		pull, held, err := c.walkPull(ctx, r, commit.PR)
		if err != nil {
			return raw.RawMerge{}, err
		}
		if held && matches(pull) {
			return landed(pull), nil
		}
	}
	listed, read := r.commitPulls[commit.SHA]
	if !read {
		listing := c.repository(r.name).JoinPath("commits", commit.SHA, "pulls")
		listing.RawQuery = url.Values{"per_page": {strconv.Itoa(pageSize)}}.Encode()
		lacked := c.unreadCount()
		subject := r.name + ":" + commit.SHA
		c.tried("commit-pulls", subject)
		pages, err := c.github.pages(ctx, r.owner, listing)
		switch {
		case errors.Is(err, errNotFound):
			listed = commitPullsRead{notFound: true}
			c.cannotRead("commit-pulls", subject, "http-404", "GitHub lists no pull request of the commit")
		case err != nil:
			return raw.RawMerge{}, fmt.Errorf("collect: the pull requests of the commit %s of %s: %w", commit.SHA, r.name, err)
		default:
			// The pages are read into the fields the walk places a commit by and dropped: the
			// walk of a busy branch meets thousands of commits, and holding their answers is
			// the memory of every pull request body GitHub served.
			for _, page := range pages {
				pulls, err := raw.ParsePulls(page)
				if err != nil {
					return raw.RawMerge{}, fmt.Errorf("collect: the pull requests of the commit %s of %s: %w", commit.SHA, r.name, err)
				}
				listed.pulls = append(listed.pulls, pulls...)
			}
		}
		r.commitPulls[commit.SHA] = listed
		if err := c.keepWalk(walkAnswer{Repo: r.name, Commit: commit.SHA, Held: !listed.notFound,
			Pulls: listed.pulls, Unread: c.unreadSince(lacked)}); err != nil {
			return raw.RawMerge{}, err
		}
	}
	if listed.notFound {
		return estimate, nil
	}
	var matched []raw.PullRequest
	for _, pull := range listed.pulls {
		if pull.MergeCommit == "" && pull.BaseRef == branch && !pull.Merged.IsZero() {
			// The listing may leave the merge commit out, so the pull request is read whole.
			whole, held, err := c.walkPull(ctx, r, pull.Number)
			if err != nil {
				return raw.RawMerge{}, err
			}
			if held {
				pull = whole
			}
		}
		if matches(pull) {
			matched = append(matched, pull)
		}
	}
	if len(matched) != 1 {
		return estimate, nil
	}
	return landed(matched[0]), nil
}

// walkPull is one pull request a walk reads to place a commit of a base branch: the hint a
// commit's squash suffix names, or one a commit's listing leaves the merge commit out of. The
// answer goes into the walk's own file, which a resume takes it from: no file of the raw
// directory holds a pull request read this way, since the window's inputs do not name it.
func (c *collection) walkPull(ctx context.Context, r *repoReads, number int) (raw.PullRequest, bool, error) {
	if pull, held := r.pulls[number]; held {
		return pull, true, nil
	}
	if r.unread[number] {
		return raw.PullRequest{}, false, nil
	}
	lacked := c.unreadCount()
	if _, _, err := c.readPull(ctx, r, number); err != nil {
		return raw.PullRequest{}, false, err
	}
	pull, held := r.pulls[number]
	answer := walkAnswer{Repo: r.name, Pull: number, Held: held, Unread: c.unreadSince(lacked)}
	if held {
		answer.Pulls = []raw.PullRequest{pull}
	}
	return pull, held, c.keepWalk(answer)
}

// readSettings reads the merge queue's settings of each base branch: the rules that apply to the
// branch, the ruleset they come from, and that ruleset's history, which GitHub refuses with every
// credential a collection holds. The refusal is written whole, as an HTTP client receives it, so
// the window names the settings it took and why. A command that writes no raw directory
// (GitWants) reads none of them: no reading of git rests on them.
func (c *collection) readSettings(ctx context.Context, r *repoReads) error {
	if c.out == "" {
		return nil
	}
	for _, branch := range r.branches {
		rulesSubject := r.name + ":" + branch
		c.tried("branch-rules", rulesSubject)
		body, _, err := c.github.read(ctx, r.owner, c.repository(r.name).JoinPath("rules", "branches", branch))
		if errors.Is(err, errNotFound) {
			c.cannotRead("branch-rules", rulesSubject, "http-404", "GitHub has no rules of the branch")
			continue
		}
		if err != nil {
			return fmt.Errorf("collect: the rules of %s %s: %w", r.name, branch, err)
		}
		queue, held, err := raw.ParseBranchRules(body)
		if err != nil {
			return fmt.Errorf("collect: the rules of %s %s: %w", r.name, branch, err)
		}
		if !held {
			continue
		}
		set := raw.RawRuleset{ReadAt: c.github.clock().UTC(), BranchRules: body}
		ruleset := strconv.FormatInt(queue.RulesetID, 10)
		rulesetSubject := r.name + ":" + ruleset
		c.tried("ruleset", rulesetSubject)
		if body, _, err := c.github.read(ctx, r.owner, c.repository(r.name).JoinPath("rulesets", ruleset)); err == nil {
			set.Ruleset = body
		} else if !errors.Is(err, errNotFound) {
			var refusal *serverRefusal
			if !errors.As(err, &refusal) {
				return fmt.Errorf("collect: the ruleset %s of %s: %w", ruleset, r.name, err)
			}
			c.cannotRead("ruleset", rulesetSubject, fmt.Sprintf("http-%d", refusal.status), refusal.body)
		}
		if err := c.readHistory(ctx, r, ruleset, &set); err != nil {
			return err
		}
		content, err := json.Marshal(set)
		if err != nil {
			return fmt.Errorf("collect: encode the settings of %s %s: %w", r.name, branch, err)
		}
		if err := c.put(rawPath(raw.RawRulesetsDir, raw.RepoDir(r.name), branch+".json"), content); err != nil {
			return err
		}
	}
	return nil
}

// readHistory reads each version of the ruleset's history whole into the settings, or keeps
// GitHub's refusal of the history as the answer an HTTP client receives: a window whose history
// is refused takes the settings read at collection and names them as taken. The refusal the
// ruleset's own file holds is what the window lists among the inputs it lacks, with the status
// and the message the reader reads out of it (raw.Build), so the collection names it nowhere
// else.
func (c *collection) readHistory(ctx context.Context, r *repoReads, ruleset string, set *raw.RawRuleset) error {
	history := c.repository(r.name).JoinPath("rulesets", ruleset, "history")
	history.RawQuery = url.Values{"per_page": {strconv.Itoa(pageSize)}}.Encode()
	pages, err := c.github.pages(ctx, r.owner, history)
	var refusal *serverRefusal
	switch {
	case errors.As(err, &refusal):
		set.HistoryRefusal = refusalAnswer(refusal)
		return nil
	case errors.Is(err, errNotFound):
		set.HistoryRefusal = refusalAnswer(&serverRefusal{status: http.StatusNotFound,
			body: `{"message":"Not Found"}`, header: http.Header{}})
		return nil
	case err != nil:
		return fmt.Errorf("collect: the history of the ruleset %s of %s: %w", ruleset, r.name, err)
	}
	for _, page := range pages {
		versions, err := raw.ParseRulesetHistory(page)
		if err != nil {
			return fmt.Errorf("collect: the history of the ruleset %s of %s: %w", ruleset, r.name, err)
		}
		for _, version := range versions {
			body, _, err := c.github.read(ctx, r.owner, c.repository(r.name).JoinPath("rulesets", ruleset, "history",
				strconv.FormatInt(version.ID, 10)))
			if err != nil {
				return fmt.Errorf("collect: the version %d of the ruleset %s of %s: %w", version.ID, ruleset, r.name, err)
			}
			if _, err := raw.ParseRulesetVersion(body); err != nil {
				return fmt.Errorf("collect: the version %d of the ruleset %s of %s: %w", version.ID, ruleset, r.name, err)
			}
			set.HistoryVersions = append(set.HistoryVersions, body)
		}
	}
	return nil
}

// refusalAnswer is GitHub's refusal as an HTTP client receives it, which the window's reader
// reads: the status line, the headers GitHub sent, an empty line and the body.
func refusalAnswer(refusal *serverRefusal) string {
	answer := strings.Builder{}
	fmt.Fprintf(&answer, "HTTP/1.1 %d %s\r\n", refusal.status, http.StatusText(refusal.status))
	for _, name := range slices.Sorted(maps.Keys(refusal.header)) {
		for _, value := range refusal.header[name] {
			fmt.Fprintf(&answer, "%s: %s\r\n", name, value)
		}
	}
	answer.WriteString("\r\n")
	answer.WriteString(refusal.body)
	return answer.String()
}
