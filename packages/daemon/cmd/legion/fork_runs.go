package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

// `legion fork-runs` is the fork route's read of the workflow runs at one head, which the
// controller runs: `GET repos/<owner>/<repo>/actions/runs?head_sha=<sha>&per_page=100`, every
// page it reaches before --until. GitHub lists at most 1,000 results of a run search filtered by
// head_sha or created ("List workflow runs for a repository", GitHub's REST reference), so a
// search that reports 1,000 or more is split by created time, each slice that still does is
// halved down to one second, and the runs are deduplicated by id. It answers complete, time or
// ceiling (forkRunsResult). Every request goes through the `legion gh` relay of this process
// (ghRelays), as `legion gh api`'s do: it is budgeted, cached, counted on the call's line and,
// under LEGION_GH_JOURNAL_UNIT, journaled (ghJournal) exactly as gh's own requests are; the result
// itself is the output's, and no journal record. docs/deployment.md names the output.

const (
	// forkRunsPerPage is the most GitHub lists on one page of a run search.
	forkRunsPerPage = 100
	// forkRunsCeiling is the most GitHub lists of one run search, every page included.
	forkRunsCeiling = 1000
	// forkRunsAnswerBound bounds one page's answer: 100 runs of about 6 KiB each, with room.
	forkRunsAnswerBound = 8 << 20
	// forkRunsRequestBound bounds one request, its answer's whole body included; --until bounds it
	// instead where it comes first (forkRunsRead.fetch).
	forkRunsRequestBound = 60 * time.Second
)

// forkRunsFloor is the oldest time a slice reaches: GitHub Actions created no workflow run
// before 2019.
var forkRunsFloor = time.Date(2019, time.January, 1, 0, 0, 0, 0, time.UTC).Unix()

var forkRunsHead = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// forkRunsStub is nil in every build but one tagged e2e_forkruns_stub (fork_runs_stub_e2e.go),
// which no release build sets: there it answers the client of the live proof's stub server, and
// ok false where the proof names none. It changes `legion fork-runs` alone.
var forkRunsStub func(call *ghCallRecord, repo ghrepo.Repository, head string) (client forkRunsClient, ok bool, err error)

// forkRun is one run as the output lists it.
type forkRun struct {
	ID         int64   `json:"id"`
	Name       string  `json:"name"`
	Path       string  `json:"path"`
	Event      string  `json:"event"`
	Status     string  `json:"status"`
	Conclusion *string `json:"conclusion"`
	CreatedAt  string  `json:"created_at"`
	HTMLURL    string  `json:"html_url"`
	HeadSHA    string  `json:"head_sha"`
}

// forkRunsPage is one page of a run search: the count GitHub reports for the whole search, and
// the page's runs.
type forkRunsPage struct {
	TotalCount int       `json:"total_count"`
	Runs       []forkRun `json:"workflow_runs"`
}

// forkRunsSlice is a search's created range, inclusive at both ends, in whole seconds since the
// epoch, as GitHub's created qualifier reads `<from>..<to>`.
type forkRunsSlice struct{ from, to int64 }

func forkRunsSecond(seconds int64) string {
	return time.Unix(seconds, 0).UTC().Format(time.RFC3339)
}

func (s forkRunsSlice) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]string{"from": forkRunsSecond(s.from), "to": forkRunsSecond(s.to)})
}

// The read's three results (forkRunsResult.Result).
const (
	// forkRunsComplete is a read that listed every run of the head.
	forkRunsComplete = "complete"
	// forkRunsTime is a read that --until stopped before a request it still had to make, or
	// during one, or one whose search listed fewer runs than it counted (forkRunsRead.rest): a
	// later read can make that request, or read that search again.
	forkRunsTime = "time"
	// forkRunsCeilingResult is a read that made every request it could, and found a one-second
	// slice that still reports 1,000 or more, whose runs past GitHub's first 1,000 no slicing can
	// reach.
	forkRunsCeilingResult = "ceiling"
)

// forkRunsResult is the output, one JSON object. Result is time where the deadline stopped a
// request the read still had to make, or a search listed fewer runs than it counted, whatever
// else it found, since a later read can make it; otherwise ceiling where a one-second slice still
// reported the ceiling; and complete only where every run of the head was listed. Requests counts
// local page attempts, including one canceled before journal admission or upstream transmission.
// Incomplete holds each slice left unread, each slice a search left short and each one-second
// slice at the ceiling, and is empty only when complete.
type forkRunsResult struct {
	Repository string          `json:"repository"`
	HeadSHA    string          `json:"head_sha"`
	Result     string          `json:"result"`
	Requests   int             `json:"requests"`
	Runs       []forkRun       `json:"runs"`
	Incomplete []forkRunsSlice `json:"incomplete"`
}

// forkRunsClient makes one request of a run search. base is the API's origin: the relay's, over
// its Unix socket, in the command, and a test server's in this package's tests.
type forkRunsClient struct {
	http        *http.Client
	base, token string
	repo        ghrepo.Repository
	head        string
}

// page reads page n of the search at the head, within slice where it is not nil, for as long as
// ctx lasts (forkRunsRead.fetch). A status other than 200 refuses the read, with GitHub's
// message, and so does a 200 whose answer holds no total_count or no workflow_runs list, absent
// or null: a page that names no count or no list cannot say which runs the search holds.
func (c forkRunsClient) page(ctx context.Context, slice *forkRunsSlice, n int) (forkRunsPage, error) {
	query := url.Values{"head_sha": {c.head}, "per_page": {strconv.Itoa(forkRunsPerPage)}, "page": {strconv.Itoa(n)}}
	if slice != nil {
		query.Set("created", forkRunsSecond(slice.from)+".."+forkRunsSecond(slice.to))
	}
	path := "/repos/" + c.repo.String() + "/actions/runs"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path+"?"+query.Encode(), nil)
	if err != nil {
		return forkRunsPage{}, err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if c.token != "" {
		request.Header.Set("Authorization", "token "+c.token)
	}
	response, err := c.http.Do(request)
	if err != nil {
		return forkRunsPage{}, fmt.Errorf("GET %s: %w", path, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, forkRunsAnswerBound+1))
	if err != nil {
		return forkRunsPage{}, fmt.Errorf("GET %s: %w", path, err)
	}
	if len(body) > forkRunsAnswerBound {
		return forkRunsPage{}, fmt.Errorf("GET %s: the answer is longer than %d bytes", path, forkRunsAnswerBound)
	}
	if response.StatusCode != http.StatusOK {
		var refusal struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(body, &refusal)
		return forkRunsPage{}, fmt.Errorf("GET %s: HTTP %d: %s", path, response.StatusCode, ghLineValue(refusal.Message))
	}
	var answer struct {
		TotalCount *int       `json:"total_count"`
		Runs       *[]forkRun `json:"workflow_runs"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return forkRunsPage{}, fmt.Errorf("GET %s: the answer is no run list: %w", path, err)
	}
	switch {
	case answer.TotalCount == nil:
		return forkRunsPage{}, fmt.Errorf("GET %s: the answer holds no total_count", path)
	case answer.Runs == nil:
		return forkRunsPage{}, fmt.Errorf("GET %s: the answer holds no workflow_runs list", path)
	}
	return forkRunsPage{TotalCount: *answer.TotalCount, Runs: *answer.Runs}, nil
}

// forkRunsRead is one enumeration of the runs at a head. now is the clock the deadline until is
// read against, and a zero until is no deadline; left is the time to until at the last reading
// (passed). stopped is whether the deadline stopped a request the read still had to make or
// ended one it had made, short whether a search listed fewer runs than it counted (rest), and
// ceiling whether a one-second slice still reported the ceiling.
type forkRunsRead struct {
	client forkRunsClient
	now    func() time.Time
	until  time.Time

	result                  forkRunsResult
	seen                    map[int64]bool
	left                    time.Duration
	stopped, short, ceiling bool
}

// errForkRunsUntil is the cause of a request's context that the read's deadline ended (fetch).
var errForkRunsUntil = errors.New("the read's --until passed")

// passed reads the clock before a request: the read makes no request at or after until, the first
// search's own pages included. It keeps the time left, which bounds the request (fetch).
func (r *forkRunsRead) passed() bool {
	if !r.until.IsZero() {
		if r.left = r.until.Sub(r.now()); r.left <= 0 {
			r.stopped = true
		}
	}
	return r.stopped
}

// fetch makes one request, page n of the search within slice, and lists each run it holds that
// no earlier page listed; ok is whether it took the page. The request's context ends at the
// earlier of forkRunsRequestBound and until, the latter the time left at passed's reading of the
// read's own clock. The relay's journal bounds both lock waits by its request context:
// an expired admission is neither journaled nor sent, and a lost response stays unacknowledged.
// A request the deadline ends sets stopped, and answers ok false and no error.
func (r *forkRunsRead) fetch(parent context.Context, slice *forkRunsSlice, n int) (page forkRunsPage, ok bool, err error) {
	bound, cause := forkRunsRequestBound, error(nil)
	if !r.until.IsZero() && r.left < bound {
		bound, cause = r.left, errForkRunsUntil
	}
	ctx, cancel := context.WithTimeoutCause(parent, bound, cause)
	defer cancel()
	r.result.Requests++
	if page, err = r.client.page(ctx, slice, n); err != nil {
		// The relay can abort before cancellation reaches this child. Its shared root records
		// the explicit cause first; elapsed wall time alone never classifies an error as time.
		if errors.Is(context.Cause(ctx), errForkRunsUntil) || errors.Is(context.Cause(parent), errForkRunsUntil) {
			r.stopped = true
			return forkRunsPage{}, false, nil
		}
		return forkRunsPage{}, false, err
	}
	for _, run := range page.Runs {
		if !r.seen[run.ID] {
			r.seen[run.ID] = true
			r.result.Runs = append(r.result.Runs, run)
		}
	}
	return page, true, nil
}

// rest reads a search's pages after first, its first, up to the ceiling's, and says whether it
// listed them all. It did not where the deadline passed before a page or ended one, or where the
// search is short: the distinct runs its pages listed are fewer than its total_count, up to the
// ceiling. An empty page, a page with fewer runs than its place needs and a page that lists runs
// again each leave a search short: GitHub listed fewer runs than it counted, and the read cannot
// tell which it left out. An empty page ends the search at once. The runs a short search listed
// stay listed (fetch). A search counts the runs its own pages listed, a run another search
// listed too included, so the runs the head's own search and its created slices share leave no
// slice short.
func (r *forkRunsRead) rest(ctx context.Context, slice *forkRunsSlice, first forkRunsPage) (bool, error) {
	counted := min(first.TotalCount, forkRunsCeiling)
	pages := (counted + forkRunsPerPage - 1) / forkRunsPerPage
	listed := map[int64]bool{}
	page := first
	for n := 1; n <= pages; n++ {
		if n > 1 {
			if r.passed() {
				return false, nil
			}
			var ok bool
			var err error
			if page, ok, err = r.fetch(ctx, slice, n); err != nil || !ok {
				return false, err
			}
		}
		if len(page.Runs) == 0 {
			r.short = true
			return false, nil
		}
		for _, run := range page.Runs {
			listed[run.ID] = true
		}
	}
	if len(listed) < counted {
		r.short = true
		return false, nil
	}
	return true, nil
}

// run enumerates the head's runs: the head's own search first, and where it reports the ceiling
// or more, its created slices, from forkRunsFloor to the newest run its first page lists, each
// halved while it still reports the ceiling, down to one second. The halves are read depth first,
// older half first, so the slices waiting are at most two for each halving, about 60. A one-second
// slice at the ceiling lists what GitHub shows of it and stays incomplete, and so does a slice
// whose search is short (rest), after which the read goes on to the next slice. The clock is read
// before every request, the head search's own first and later pages included, and the deadline
// ends a request it passes during: once the deadline passes, the read starts no request, and the
// slice being read and every slice not yet read stay incomplete; a deadline already past reads
// nothing, and the whole range stays incomplete.
func (r *forkRunsRead) run(ctx context.Context) (forkRunsResult, error) {
	r.seen = map[int64]bool{}
	r.result.Runs, r.result.Incomplete = []forkRun{}, []forkRunsSlice{}
	whole := forkRunsSlice{forkRunsFloor, r.now().UTC().Unix()}
	if r.passed() {
		r.result.Incomplete = append(r.result.Incomplete, whole)
		return r.finish(), nil
	}
	first, ok, err := r.fetch(ctx, nil, 1)
	if err != nil {
		return forkRunsResult{}, err
	}
	if !ok {
		r.result.Incomplete = append(r.result.Incomplete, whole)
		return r.finish(), nil
	}
	if first.TotalCount < forkRunsCeiling {
		done, err := r.rest(ctx, nil, first)
		if err != nil {
			return forkRunsResult{}, err
		}
		if !done {
			r.result.Incomplete = append(r.result.Incomplete, whole)
		}
		return r.finish(), nil
	}
	newest := whole.to
	if len(first.Runs) > 0 {
		newest = forkRunsFloor
		for _, run := range first.Runs {
			if created, err := time.Parse(time.RFC3339, run.CreatedAt); err == nil && created.Unix() > newest {
				newest = created.Unix()
			}
		}
	}
	pending := []forkRunsSlice{{forkRunsFloor, max(newest, forkRunsFloor)}}
	for len(pending) > 0 {
		if r.passed() {
			r.result.Incomplete = append(r.result.Incomplete, pending...)
			break
		}
		slice := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		page, ok, err := r.fetch(ctx, &slice, 1)
		if err != nil {
			return forkRunsResult{}, err
		}
		if !ok {
			r.result.Incomplete = append(append(r.result.Incomplete, slice), pending...)
			break
		}
		if page.TotalCount >= forkRunsCeiling && slice.from < slice.to {
			mid := slice.from + (slice.to-slice.from)/2
			pending = append(pending, forkRunsSlice{mid + 1, slice.to}, forkRunsSlice{slice.from, mid})
			continue
		}
		done, err := r.rest(ctx, &slice, page)
		if err != nil {
			return forkRunsResult{}, err
		}
		if !done {
			r.result.Incomplete = append(r.result.Incomplete, slice)
			if r.stopped {
				r.result.Incomplete = append(r.result.Incomplete, pending...)
				break
			}
			continue
		}
		if page.TotalCount >= forkRunsCeiling {
			r.ceiling = true
			r.result.Incomplete = append(r.result.Incomplete, slice)
		}
	}
	return r.finish(), nil
}

// finish orders the runs newest first and the slices left oldest first, and names the result.
func (r *forkRunsRead) finish() forkRunsResult {
	slices.SortFunc(r.result.Runs, func(a, b forkRun) int {
		return cmp.Or(strings.Compare(b.CreatedAt, a.CreatedAt), cmp.Compare(b.ID, a.ID))
	})
	slices.SortFunc(r.result.Incomplete, func(a, b forkRunsSlice) int { return cmp.Compare(a.from, b.from) })
	switch {
	case r.stopped || r.short:
		r.result.Result = forkRunsTime
	case r.ceiling:
		r.result.Result = forkRunsCeilingResult
	default:
		r.result.Result = forkRunsComplete
	}
	return r.result
}

// forkRunsCall is the `legion gh` call the read's requests go through: its record (ghCallRecord),
// whose relays budget, cache, count and journal each request, and the client that sends them to
// the relay's Unix socket with the routed gh directory's token, as gh sends them. The directory
// is routed as `gh api repos/<owner>/<repo>/…` routes it (ghroute.TargetOf): the bundle's
// directory for the repository (ghroute.DirFor), or GH_CONFIG_DIR's for a read of an owner the
// bundle holds no directory for.
func forkRunsCall(env map[string]string, environ []string, repo ghrepo.Repository, head string, call *ghCallRecord) (forkRunsClient, error) {
	if host := env["GH_HOST"]; host != "" && !strings.EqualFold(host, "github.com") {
		return forkRunsClient{}, fmt.Errorf("GH_HOST names %s, so it sends no token; unset GH_HOST", ghroute.Shown(host, "another host than github.com"))
	}
	if name := ghroute.CallerToken(env); name != "" {
		return forkRunsClient{}, fmt.Errorf("%s is set, and the read sends only the token of the owner the repository routes to; unset %s", name, name)
	}
	for _, name := range []string{"GH_CONFIG_DIR", "LEGION_GH_OWNERS_DIR"} {
		if env[name] == "" {
			return forkRunsClient{}, fmt.Errorf("%s is unset: a Legion pane or pod sets it", name)
		}
	}
	dir, err := ghroute.DirFor(env["LEGION_GH_OWNERS_DIR"], strings.ToLower(repo.Owner()), ghconfig.RepositoryName(repo.Name()))
	if _, unserved := err.(*leakguard.OwnerNotServedError); unserved {
		dir, err = env["GH_CONFIG_DIR"], nil
	}
	if err != nil {
		return forkRunsClient{}, err
	}
	if err := ghConfigShape(dir); err != nil {
		return forkRunsClient{}, err
	}
	token, err := ghconfig.DirToken(dir)
	if err != nil {
		return forkRunsClient{}, err
	}
	childEnv, err := withGitHubUseHTTPPath(ghChildEnviron(environ, map[string]string{"GH_CONFIG_DIR": dir}))
	if err != nil {
		return forkRunsClient{}, err
	}
	relayEnv, err := call.relays.child(childEnv, ghKindRun)
	if err != nil {
		return forkRunsClient{}, err
	}
	socket := call.relays.socketOf(relayEnv)
	if socket == "" {
		return forkRunsClient{}, errors.New("the gh relay opened no socket")
	}
	call.repository, call.owner = repo.String(), ghCallOwner(env, dir, repo.Owner())
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
		DisableCompression: true,
	}
	return forkRunsClient{http: &http.Client{Transport: transport}, base: "http://api.github.com", token: token, repo: repo, head: head}, nil
}

// socketOf is the Unix socket of the relay whose environment environ is (ghRelays.child).
func (r *ghRelays) socketOf(environ []string) string {
	dir := envValue(environ, "GH_CONFIG_DIR")
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, child := range r.children {
		if child.configDir == dir {
			return child.socket
		}
	}
	return ""
}

func newForkRunsCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:    "fork-runs --repo <owner>/<repo> --head <sha> [--until <RFC 3339 time>]",
		Short:  "list every workflow run at one head through the `legion gh` relay, as one JSON object (the controller runs it, never a person)",
		Hidden: true,
		Args:   noArguments,
	}
	flags := cmd.Flags()
	repoFlag := flags.String("repo", "", "the repository, <owner>/<repo>")
	head := flags.String("head", "", "the head commit's full SHA")
	until := flags.String("until", "", "the deadline, an RFC 3339 time: the read starts no request at or after it, and prints what it read, result time")
	cmd.RunE = runs(func(ctx context.Context, _ []string) (status int) {
		repo, err := ghrepo.Parse("--repo", *repoFlag)
		if err != nil {
			return refuse(cmd, "%v", err)
		}
		if !forkRunsHead.MatchString(*head) {
			return refuse(cmd, "--head %q is no full commit SHA in lowercase hexadecimal", *head)
		}
		var deadline time.Time
		if *until != "" {
			if deadline, err = time.Parse(time.RFC3339, *until); err != nil {
				return refuse(cmd, "--until %q is no RFC 3339 time", *until)
			}
		}
		environ := ghRoutedEnviron(os.Environ())
		env := environmentOf(environ)
		call, err := newGhCall(env, stderr)
		call.command = "fork-runs"
		defer func() { call.end(status) }()
		if err != nil {
			ghroute.PrintRefusal(stderr, err)
			return 2
		}
		if !deadline.IsZero() {
			var cancel context.CancelFunc
			ctx, cancel = context.WithDeadlineCause(ctx, deadline, errForkRunsUntil)
			defer cancel()
			// HTTP carries no client context. Both ends belong to this native call, so share
			// its explicit cutoff and cause before the relay starts.
			call.relays.base = ctx
		}
		var client forkRunsClient
		stubbed := false
		if forkRunsStub != nil {
			client, stubbed, err = forkRunsStub(call, repo, *head)
		}
		if err == nil && !stubbed {
			client, err = forkRunsCall(env, environ, repo, *head, call)
		}
		if err != nil {
			fmt.Fprintf(stderr, "legion fork-runs: %v\n", err)
			return 2
		}
		call.startReporting()
		read := forkRunsRead{client: client, now: time.Now, until: deadline}
		result, err := read.run(ctx)
		call.relays.close()
		if err != nil {
			call.relays.reportFailures()
			fmt.Fprintf(stderr, "legion fork-runs: %v\n", err)
			return 1
		}
		result.Repository, result.HeadSHA = repo.String(), *head
		data, err := json.Marshal(result)
		if err != nil {
			fmt.Fprintf(stderr, "legion fork-runs: %v\n", err)
			return 1
		}
		if _, err := fmt.Fprintln(stdout, string(data)); err != nil {
			return 1
		}
		return 0
	})
	return cmd
}
