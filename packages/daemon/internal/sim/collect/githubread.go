package collect

import (
	"bytes"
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

// githubReader reads GitHub's REST API with a token an owner, GET alone, and its GraphQL endpoint
// with a POST of a query alone (query): the token of the owner whose repositories a read names
// goes in the Authorization header of that request and nowhere else, and the reads of an owner's
// grants, rulesets, branch protection and audit log carry that owner's admin read token. The
// installation's quota is shared with the daemon and the other roles, so where reserve is set the
// reader leaves them part of it and where rate is set it spaces its own requests; a read the rate
// limit refuses waits out the time GitHub names, which it tells on stderr. budget counts the
// collection's own spending of each limit and stops it before half of one (BudgetStop).
type githubReader struct {
	api     *url.URL
	graphql *url.URL
	tokens  map[string]string
	admin   map[string]string
	client  *http.Client
	wait    func(ctx context.Context, d time.Duration) error
	stderr  io.Writer
	now     func() time.Time
	reserve int
	rate    float64
	share   *githubShare
	budget  *githubBudget
	probed  map[string]bool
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

// newGitHubReader is the reader of the GitHub cfg names.
func newGitHubReader(cfg Config) (*githubReader, error) {
	api, err := url.Parse(strings.TrimRight(cmp.Or(cfg.GitHubAPI, DefaultGitHubAPI), "/"))
	if err != nil || (api.Scheme != "https" && api.Scheme != "http") || api.Host == "" {
		return nil, fmt.Errorf("collect: %q is no http or https URL of GitHub's API", cfg.GitHubAPI)
	}
	switch {
	case cfg.Reserve < 0:
		return nil, fmt.Errorf("collect: the GitHub reserve %d is below zero", cfg.Reserve)
	case math.IsNaN(cfg.Rate) || math.IsInf(cfg.Rate, 0) || cfg.Rate < 0 || (cfg.Rate > 0 && cfg.Rate < githubSlowestRate):
		return nil, fmt.Errorf("collect: the GitHub rate %v is no number of requests a second from one an hour up, nor 0 for no pacing",
			cfg.Rate)
	}
	return &githubReader{
		api: api, graphql: graphqlEndpoint(api), tokens: maps.Clone(cfg.GitHubTokens), admin: maps.Clone(cfg.GitHubAdminTokens),
		client: &http.Client{Timeout: time.Minute}, wait: waitOf(cfg), stderr: stderrOf(cfg), now: cfg.Now,
		reserve: cfg.Reserve, rate: cfg.Rate, share: &githubShare{}, budget: newBudget(cfg.GitHubTokens, cfg.GitHubAdminTokens),
	}, nil
}

// graphqlEndpoint is GitHub's GraphQL endpoint beside its REST API api: /graphql on GitHub's own
// host, and /api/graphql beside a GitHub Enterprise server's /api/v3.
func graphqlEndpoint(api *url.URL) *url.URL {
	endpoint := *api
	if base, enterprise := strings.CutSuffix(api.Path, "/api/v3"); enterprise {
		endpoint.Path = base + "/api/graphql"
		return &endpoint
	}
	return api.JoinPath("graphql")
}

// grant is the token a request carries: the read token of an owner's repositories, or, where
// admin is set, that owner's admin read token.
type grant struct {
	owner string
	admin bool
}

// String names the grant as a refusal names it.
func (g grant) String() string {
	if g.admin {
		return "the admin read token of " + g.owner
	}
	return "the GitHub token of " + g.owner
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

// tokenOf is the token a request of the grant carries, and whether the collection holds one: an
// admin read token is the owner's own, never one given for every owner.
func (r *githubReader) tokenOf(g grant) (string, bool) {
	if g.admin {
		token, held := r.admin[g.owner]
		return token, held
	}
	return r.tokenFor(g.owner)
}

// clock is the reader's time now.
func (r *githubReader) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

// githubCall is one request of GitHub: the grant whose token it carries, its method, its page,
// the body a POST sends, and the kind of rate limit it spends (SpendREST, SpendAuditLog or
// SpendGraphQL).
type githubCall struct {
	grant  grant
	method string
	page   *url.URL
	body   []byte
	kind   string
	bound  int
}

// restKind is the kind of limit a REST read of page spends: an organization's audit log has a
// limit of its own, and every other REST read spends GitHub's core limit.
func restKind(page *url.URL) string {
	if strings.HasSuffix(page.Path, "/audit-log") {
		return SpendAuditLog
	}
	return SpendREST
}

// hold waits, before the call is sent, while the reserve holds the next request, telling each
// such wait on stderr, then until the pace lets the request go. The lock is never held across a
// wait.
func (r *githubReader) hold(ctx context.Context, call githubCall) error {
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
			"leaves the daemon and the other roles that share it; waiting %s, until %s, before %s %s\n",
			remaining, cmp.Or(limit, "?"), r.reserve, wait.Round(time.Second), stamp(until), call.method, call.page.Redacted())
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
	return r.pagesAs(ctx, grant{owner: owner}, first, nil)
}

// pagesAs is pages carrying the grant's token. Where more is given it is handed each page as it
// is read in place of the pages answered, which hold none of them, and no page is read after one
// more says holds the last item the caller reads: a listing in an order whose rest the caller
// reads nothing of.
func (r *githubReader) pagesAs(ctx context.Context, g grant, first *url.URL, more func(page []byte) (bool, error)) (
	[]json.RawMessage, error,
) {
	var pages []json.RawMessage
	for read, next := 0, first; next != nil; read++ {
		if read == pageLimit {
			return nil, fmt.Errorf("collect: the listing %s runs past %d pages", first.Path, pageLimit)
		}
		if next.Scheme != r.api.Scheme || next.Host != r.api.Host {
			return nil, fmt.Errorf("collect: the next page is at %s://%s, not at the API's %s://%s",
				next.Scheme, next.Host, r.api.Scheme, r.api.Host)
		}
		body, link, err := r.readAs(ctx, g, next)
		if err != nil {
			return nil, err
		}
		if more == nil {
			pages = append(pages, body)
		} else if goOn, err := more(body); err != nil || !goOn {
			return nil, err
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
	return r.readAs(ctx, grant{owner: owner}, page)
}

// readAs is read carrying the grant's token: the page's body and its Link header.
func (r *githubReader) readAs(ctx context.Context, g grant, page *url.URL) (json.RawMessage, string, error) {
	body, header, err := r.send(ctx, githubCall{grant: g, method: http.MethodGet, page: page, kind: restKind(page)})
	if err != nil {
		return nil, "", err
	}
	return body, header.Get("Link"), nil
}

// send sends the call until GitHub answers it: a refusal for now (a 5xx, no answer) is sent again
// with a growing wait, and one GitHub's rate limit refuses is sent again after the wait GitHub
// names, each wait told on stderr, at most rateLimitWaits times.
func (r *githubReader) send(ctx context.Context, call githubCall) ([]byte, http.Header, error) {
	for waited := 0; ; waited++ {
		var body []byte
		var header http.Header
		err := retry(ctx, r.wait, retryableGitHub, func() (err error) {
			body, header, err = r.get(ctx, call)
			return err
		})
		var refusal *serverRefusal
		if !errors.As(err, &refusal) || !rateLimited(refusal) {
			return body, header, err
		}
		if err := r.waitOut(ctx, call, refusal, err, waited); err != nil {
			return nil, nil, err
		}
	}
}

// waitOut waits, before the call is sent again, the time GitHub's rate limit names of a refusal
// it gave the call after waited waits, telling the wait on stderr; it answers an error where the
// read has waited rateLimitWaits times already, or where the wait would pass rateLimitLongestWait.
func (r *githubReader) waitOut(ctx context.Context, call githubCall, refusal *serverRefusal, err error, waited int) error {
	now := r.clock()
	at, wait := rateLimitWait(refusal, now, waited)
	switch {
	case waited == rateLimitWaits:
		return fmt.Errorf("collect: GitHub's rate limit refuses the read again after %d waits, the most one read makes, "+
			"and names %s to try again: %w", rateLimitWaits, stamp(at), err)
	case wait > rateLimitLongestWait:
		return fmt.Errorf("collect: GitHub's rate limit refuses the read until %s, %s from now, past the %s one wait "+
			"lasts at most: %w", stamp(at), at.Sub(now).Round(time.Second), rateLimitLongestWait, err)
	}
	fmt.Fprintf(r.stderr, "collect: GitHub's rate limit refused %s %s (%v); waiting %s, until %s, wait %d of at most %d "+
		"for this read\n", call.method, call.page.Redacted(), err, wait.Round(time.Second), stamp(now.Add(wait)), waited+1,
		rateLimitWaits)
	if err := r.wait(ctx, wait); err != nil {
		return err
	}
	// The wait for the rate limit's reset is the reserve's wait too, which is not made twice.
	r.release(now.Add(wait))
	return nil
}

// get sends the call once, carrying the token of its grant: its body and its headers. It sends
// the request once the reader's share of the quota lets it (hold) and the collection's budget
// holds it within half of its limit (BudgetStop), reads the quota the answer leaves (spent), and
// counts the answer against its limit: a REST answer by its rate limit headers, and a GraphQL
// query that GitHub answered by the cost its answer reports, which query counts.
func (r *githubReader) get(ctx context.Context, call githubCall) ([]byte, http.Header, error) {
	token, held := r.tokenOf(call.grant)
	if !held {
		return nil, nil, fmt.Errorf("collect: %s %s: no %s is given", call.method, call.page.Path, call.grant)
	}
	if call.method != http.MethodGet {
		if call.method != http.MethodPost || call.page.String() != r.graphql.String() {
			return nil, nil, &RefusedQuery{Query: string(call.body), Reason: "only GET or POST of a query to /graphql is allowed"}
		}
		var posted struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		if err := json.Unmarshal(call.body, &posted); err != nil {
			return nil, nil, &RefusedQuery{Query: string(call.body), Reason: "the body is not {query, variables}"}
		}
		if err := queryOnly(posted.Query); err != nil {
			return nil, nil, err
		}
	}
	if err := r.budget.checkCost(token, call.kind, r.clock(), call.bound); err != nil {
		return nil, nil, err
	}
	if err := r.hold(ctx, call); err != nil {
		return nil, nil, err
	}
	if err := r.budget.checkCost(token, call.kind, r.clock(), call.bound); err != nil {
		return nil, nil, err
	}
	var content io.Reader
	if call.body != nil {
		content = bytes.NewReader(call.body)
	}
	request, err := http.NewRequestWithContext(ctx, call.method, call.page.String(), content)
	if err != nil {
		return nil, nil, err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	request.Header.Set("Authorization", "Bearer "+token)
	if call.body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := r.client.Do(request)
	if err != nil {
		return nil, nil, fmt.Errorf("collect: %s %s: %w: %w", call.method, call.page.Path, errUnanswered, err)
	}
	defer response.Body.Close()
	if call.kind == SpendREST {
		r.spent(response.Header)
	}
	if call.kind != SpendGraphQL || response.StatusCode/100 != 2 {
		if err := r.budget.spendREST(token, call.kind, response.Header, r.clock()); err != nil {
			return nil, nil, err
		}
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, nil, fmt.Errorf("collect: %s %s: %w: %w", call.method, call.page.Path, errUnanswered, err)
	}
	if response.StatusCode == http.StatusNotFound {
		return nil, nil, &notFound{method: call.method, path: call.page.Path, body: string(trimBody(body))}
	}
	if response.StatusCode/100 != 2 {
		return nil, nil, &serverRefusal{what: "GitHub", target: call.page.Path, status: response.StatusCode,
			body: string(trimBody(body)), header: response.Header.Clone()}
	}
	return body, response.Header, nil
}

// notFound is GitHub's 404 of a read, with the start of what GitHub said, which a read that tells
// a branch GitHub holds no protection of from a branch it does not have reads; it is errNotFound.
type notFound struct {
	method, path, body string
}

func (e *notFound) Error() string {
	return fmt.Sprintf("collect: %s %s: %v", e.method, e.path, errNotFound)
}

// Is says that the 404 is errNotFound, which every read of GitHub tells an answer of none by.
func (e *notFound) Is(target error) bool { return target == errNotFound }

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
// (replayWalk), which this collection asks GitHub for no more. week is each pull request of the
// week beside numbers (readWeek), whose recorded facts alone are read. id and defaultBranch are
// what GitHub answered of the repository itself, facts the GraphQL facts of each pull request read
// whole, and rules and grants the reads of its admin snapshots, held for its owner's audit read.
type repoReads struct {
	name          string
	owner         string
	id            int64
	defaultBranch string
	numbers       []int
	week          []int
	pulls         map[int]raw.PullRequest
	unread        map[int]bool
	timelines     map[int][]raw.TimelineEvent
	commitPulls   map[string]commitPullsRead
	walks         map[string][]raw.Merge
	branches      []string
	merges        []raw.RawMerge
	runs          []raw.Run
	reads         []mergeStateRead
	facts         map[int]raw.RawPullFacts
	rules         *raw.RulesFacts
	grants        *raw.GrantsFacts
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
// lists among the inputs it lacks.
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
	byName := map[string]*repoReads{}
	for _, repo := range sortedKeys(naming) {
		if c.skips(repo) {
			c.skipped = append(c.skipped, raw.RawSkipped{Repo: repo, Issues: sortedKeys(naming[repo])})
			continue
		}
		if _, held := c.github.tokenFor(ownerOf(repo)); !held {
			c.cannotRead("repository", repo, ReasonNoToken, fmt.Sprintf("no GitHub token of %s was given", ownerOf(repo)))
			continue
		}
		canonical, read, err := c.resolveName(ctx, repo)
		if err != nil {
			return err
		}
		if !read {
			continue
		}
		if canonical != repo {
			c.renames[repo] = canonical
			c.renamed = append(c.renamed, raw.RawRenamed{From: repo, To: canonical})
		}
		reads, held := byName[canonical]
		if !held {
			reads = &repoReads{name: canonical, owner: ownerOf(canonical), pulls: map[int]raw.PullRequest{},
				unread: map[int]bool{}, timelines: map[int][]raw.TimelineEvent{},
				commitPulls: map[string]commitPullsRead{}, walks: map[string][]raw.Merge{}, facts: map[int]raw.RawPullFacts{}}
			reads.id, reads.defaultBranch = c.repositories[canonical].id, c.repositories[canonical].defaultBranch
			byName[canonical] = reads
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

// resolveName is the repository's canonical name, which the collection reads it under: the
// full_name of GET /repos/<owner>/<name>, the name GitHub gives the repository whichever of its
// names the read took, since GitHub answers a read of a name it has renamed with a redirect to
// the repository under the name it has now. read is false for a repository GitHub does not
// have, which the collection reads nothing more of and the window lists among the inputs it
// lacks.
func (c *collection) resolveName(ctx context.Context, repo string) (canonical string, read bool, err error) {
	c.tried("repository", repo)
	body, _, err := c.github.read(ctx, ownerOf(repo), c.repository(repo))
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
	if _, held := c.github.tokenFor(ownerOf(canonical)); !held {
		c.cannotRead("repository", canonical, ReasonNoToken, fmt.Sprintf("no GitHub token of %s was given", ownerOf(canonical)))
		return "", false, nil
	}
	// The rules snapshot names the repository's id and default branch, which a ruleset's
	// conditions are read by; the answer that names the repository holds both.
	var fields struct {
		ID            int64  `json:"id"`
		DefaultBranch string `json:"default_branch"`
	}
	if json.Unmarshal(body, &fields) == nil {
		c.repositories[canonical] = repositoryRead{id: fields.ID, defaultBranch: fields.DefaultBranch}
	}
	return canonical, true, nil
}

// repositoryRead is what GitHub answered of a repository itself beside its name.
type repositoryRead struct {
	id            int64
	defaultBranch string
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
// of the window's issues and of the queue's other entries, with its timeline, each base branch's
// commits with the pull request GitHub records as merged as each, and each queue's settings;
// then, for the recorded facts, each other pull request of the week with its timeline, each pull
// request's GraphQL facts, each head's check runs and statuses and, with the owner's admin read
// token, the repository's rules and grants; and last each such owner's audit log. A command that
// writes no raw directory (GitWants) reads none of the recorded facts: no reading of git rests on
// them.
func (c *collection) readGitHub(ctx context.Context) error {
	if err := c.chooseRepositories(ctx); err != nil {
		return err
	}
	for _, repo := range c.repos {
		if err := c.readRuns(ctx, repo); err != nil {
			return err
		}
		if err := c.readPullRequests(ctx, repo); err != nil {
			return err
		}
		if err := c.readMerges(ctx, repo); err != nil {
			return err
		}
		if err := c.readSettings(ctx, repo); err != nil {
			return err
		}
		if err := c.readRecorded(ctx, repo); err != nil {
			return err
		}
	}
	return c.readAudits(ctx)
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
	body, link, err := c.github.read(ctx, r.owner, first)
	if err != nil {
		return fmt.Errorf("collect: the %s runs of %s in [%s, %s): %w", event, r.name, stamp(from), stamp(to), err)
	}
	total, runs, err := raw.ParseRuns(body)
	if err != nil {
		return fmt.Errorf("collect: the %s runs of %s: %w", event, r.name, err)
	}
	if total >= runsBound && to.Sub(from) > time.Minute {
		middle := from.Add(to.Sub(from) / 2).Truncate(time.Second)
		if err := c.readRunRange(ctx, r, event, from, middle, pages); err != nil {
			return err
		}
		return c.readRunRange(ctx, r, event, middle, to, pages)
	}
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
		_, more, err := raw.ParseRuns(body)
		if err != nil {
			return fmt.Errorf("collect: the %s runs of %s: %w", event, r.name, err)
		}
		*pages = append(*pages, body)
		r.runs = append(r.runs, more...)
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
		if err := c.readPullAndTimeline(ctx, r, number, nil); err != nil {
			return err
		}
	}
	r.numbers = slices.DeleteFunc(r.numbers, func(number int) bool { _, held := r.pulls[number]; return !held })
	return nil
}

// readWeek reads each pull request of the week that the window's own pull requests (numbers)
// leave out, taken from GitHub's listing (readWeekPulls), with its timeline, and keeps their
// numbers apart (week): only the recorded facts are read of them, after every read the git phase
// and git-wants rest on, so neither the walks of the base branches nor the merges of git name
// them, and a resume sends the reads before the walk it carries on as an uninterrupted
// collection sent them. It says whether GitHub listed the week's pull requests (listed): a
// refused listing names the repository unread (cannotRead) and returns false with no error, and
// the caller then reads no recorded fact of that repository.
func (c *collection) readWeek(ctx context.Context, r *repoReads) (listed bool, err error) {
	pulls, err := c.readWeekPulls(ctx, r)
	if err != nil {
		if reason, detail, failed := readFailure(err); failed {
			c.cannotRead("repository", r.name, reason, "the pull requests of "+r.name+": "+detail)
			return false, nil
		}
		return false, err
	}
	for _, number := range slices.Sorted(maps.Keys(pulls)) {
		if slices.Contains(r.numbers, number) {
			continue
		}
		if err := c.readPullAndTimeline(ctx, r, number, pulls[number]); err != nil {
			return false, err
		}
		r.week = append(r.week, number)
	}
	return true, nil
}

// factPulls is each pull request whose recorded facts the collection reads, in order: the
// window's own and the week's beside them.
func (r *repoReads) factPulls() []int {
	return slices.Sorted(slices.Values(slices.Concat(r.numbers, r.week)))
}

// readPullAndTimeline reads one pull request whole, or takes the item GitHub's listing gave of
// it where listed is set, and its timeline, writing each as an input of the raw directory.
func (c *collection) readPullAndTimeline(ctx context.Context, r *repoReads, number int, listed json.RawMessage) error {
	var body json.RawMessage
	var held bool
	var err error
	if listed != nil {
		body, held, err = c.takeListed(r, number, listed)
	} else {
		body, held, err = c.readPull(ctx, r, number)
	}
	if err != nil || !held {
		return err
	}
	if body != nil {
		if err := c.put(rawPath(raw.RawPullsDir, raw.RepoDir(r.name), strconv.Itoa(number)+".json"), body); err != nil {
			return err
		}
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
			return nil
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
		return nil
	}
	return c.putLines(timeline, pages, true)
}

// readWeekPulls is each pull request of the week, by its number, with the item GitHub's listing
// gave of it: GitHub's listing of every pull request of the repository, the most lately updated
// first, read a page at a time until a page holds one last updated before the window's start,
// each updated at or after that start and created at or before the window's end. An item of the
// listing holds every member of a pull request the reader takes (raw.ParsePullRequest), so the
// collection sends no read of its own for one of them.
func (c *collection) readWeekPulls(ctx context.Context, r *repoReads) (map[int]json.RawMessage, error) {
	first := c.repository(r.name).JoinPath("pulls")
	first.RawQuery = url.Values{
		"state": {"all"}, "sort": {"updated"}, "direction": {"desc"}, "per_page": {strconv.Itoa(pageSize)},
	}.Encode()
	week := map[int]json.RawMessage{}
	_, err := c.github.pagesAs(ctx, grant{owner: r.owner}, first, func(page []byte) (bool, error) {
		var items []json.RawMessage
		if err := json.Unmarshal(page, &items); err != nil {
			return false, fmt.Errorf("a page of the listing is no JSON array: %w", err)
		}
		goOn := len(items) > 0
		for _, item := range items {
			var fields struct {
				Number  int       `json:"number"`
				Created time.Time `json:"created_at"`
				Updated time.Time `json:"updated_at"`
			}
			if err := json.Unmarshal(item, &fields); err != nil || fields.Number < 1 || fields.Created.IsZero() || fields.Updated.IsZero() {
				return false, errors.New("an item of the listing names no number, created_at or updated_at")
			}
			if fields.Updated.Before(c.cfg.From) {
				goOn = false
				continue
			}
			if !fields.Created.After(c.cfg.To) {
				week[fields.Number] = item
			}
		}
		return goOn, nil
	})
	if err != nil {
		return nil, fmt.Errorf("collect: the pull requests of %s: %w", r.name, err)
	}
	return week, nil
}

// takeListed takes the item GitHub's listing gave of a pull request as its read, unless a file
// the collection before this one wrote whole holds it, which it takes instead. A pull request the
// walk of a base branch read keeps that read, and its file is the item, since the walk writes
// none. The body is the caller's to write, and is nil where a file holds it.
func (c *collection) takeListed(r *repoReads, number int, item json.RawMessage) (json.RawMessage, bool, error) {
	subject := fmt.Sprintf("%s#%d", r.name, number)
	body, reused, err := c.reuse(rawPath(raw.RawPullsDir, raw.RepoDir(r.name), strconv.Itoa(number)+".json"))
	if err != nil {
		return nil, false, err
	}
	if !reused {
		body = item
	}
	pull, err := raw.ParsePullRequest(body)
	if err != nil {
		return nil, false, fmt.Errorf("collect: the pull request %s: %w", subject, err)
	}
	if _, held := r.pulls[number]; !held {
		r.pulls[number] = pull
	}
	if reused {
		return nil, true, nil
	}
	return body, true, nil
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
