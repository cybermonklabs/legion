package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const ciCompareCaller = "ci_compare"

const compareHeadsPerQuery = 20

var comparePageSizes = [...]int{100, 20}

const compareReadAgainAfter = time.Minute

const compareGraphQLTimePerMinute = 10 * time.Second

const compareReceiptDue = 10 * time.Minute

type compareLimits struct{ *ratelimit.Store }

func (compareLimits) Record(_ context.Context, scope string, wait time.Duration, cause ratelimit.Cause) (ratelimit.Limit, error) {
	return ratelimit.Limit{Scope: scope, Until: time.Now().Add(wait), Wait: wait, Cause: cause}, nil
}

func (l compareLimits) RecordRESTPrimary(ctx context.Context, scope string, wait time.Duration, cause ratelimit.Cause) (ratelimit.Limit, error) {
	return l.Record(ctx, scope, wait, cause)
}

func (l compareLimits) Strike(ctx context.Context, scope string, wait time.Duration, cause ratelimit.Cause) (ratelimit.Limit, error) {
	return l.Record(ctx, scope, wait, cause)
}

type compareHead struct {
	repo, sha, numbers string
}

func (h compareHead) String() string { return h.repo + " " + h.numbers + " " + h.sha }

const compareHeadsQuery = `select min(repo), head_sha, string_agg('#' || number, ' ' order by number) from pull_request_heads
	where state = 'open' group by lower(repo), head_sha order by lower(repo), min(number)`

type ciCompareRun struct {
	pool     *store.Pool
	github   *githubapp.Client
	clock    clock.Clock
	calls    func() int64
	out, err io.Writer

	took time.Duration
}

type comparedHead struct {
	head        compareHead
	differences []string
	running     bool
	byHand      int
	unread      error
}

// runCICompare compares the record of every open pull request's head with GitHub. With no
// natsClient, as where NATS is not configured or does not connect, its App holds cannot watch the
// hold, so its App calls go out blind: one at a time, and the first refusal holds the process.
func runCICompare(ctx context.Context, databaseURL string, app *auth.AppConfig, gitHubAPIBase string, natsClient *bus.Client, hook string,
	out, errOut io.Writer, clk clock.Clock, network http.RoundTripper) int {
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(errOut, "ci-backfill: open database: %v\n", err)
		return 1
	}
	defer database.Pool.Close()
	var calls atomic.Int64
	counter := githubrate.NewCounter()
	counter.SetRecorder(func(githubrate.Call) { calls.Add(1) })
	limits := ratelimit.New(database.Pool)
	holds := newCompareAppHolds(natsClient, limits, hook)
	holds.watchFirst(ctx)
	github, err := newCompareClient(app, gitHubAPIBase, limits, holds.read, counter, network)
	if err != nil {
		fmt.Fprintf(errOut, "ci-backfill: %v\n", err)
		return 1
	}
	if github == nil {
		fmt.Fprintln(errOut, "ci-backfill: no GitHub App private key (DISPATCH_APP_PEM_B64) to sign with")
		return 1
	}
	run := &ciCompareRun{pool: database.Pool, github: github, clock: clk, calls: calls.Load, out: out, err: errOut}
	return run.run(ctx)
}

// newCompareAppHolds is the App holds of the listener's sweep of hook for the comparison
// (newListenerAppHolds), before they watch the hold: they hold each App limit the sweep still owes
// Dispatch, as Dispatch's other App calls hold, and record and clear none (keepOnly), since the
// comparison writes no record. Main's sweep wrote such a limit to the rate limits at the refusal,
// which the comparison read before each App call. A carry that measures a limit's age writes the
// bucket's probe of the NATS server's clock, as every carry does (redeliver.CarryAppHolds).
func newCompareAppHolds(natsClient *bus.Client, limits *ratelimit.Store, hook string) *listenerAppHolds {
	holds := newProcessAppHolds(natsClient, limits, hook, nil)
	holds.keepOnly = true
	return holds
}

// newCompareClient is the comparison's App client: it reads limits before each call and records
// nothing there (compareLimits), and holds each App call for holds first (githubapp.WithAppHolds).
func newCompareClient(app *auth.AppConfig, gitHubAPIBase string, limits *ratelimit.Store, holds githubapp.AppHolds,
	counter *githubrate.Counter, network http.RoundTripper) (*githubapp.Client, error) {
	return githubapp.New(app, gitHubAPIBase, githubapp.WithLimits(compareLimits{limits}), githubapp.WithRateCounter(counter),
		githubapp.WithUserAgent(ciBackfillUserAgent), githubapp.WithHTTPClient(&http.Client{Transport: network}), githubapp.WithAppHolds(holds))
}

func (r *ciCompareRun) run(ctx context.Context) int {
	ctx = githubrate.WithCaller(ctx, ciCompareCaller)
	rows, err := r.pool.Query(ctx, compareHeadsQuery)
	if err != nil {
		fmt.Fprintf(r.err, "ci-backfill: list the open heads: %v\n", err)
		return 1
	}
	heads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (compareHead, error) {
		var h compareHead
		return h, row.Scan(&h.repo, &h.sha, &h.numbers)
	})
	if err != nil {
		fmt.Fprintf(r.err, "ci-backfill: list the open heads: %v\n", err)
		return 1
	}
	if len(heads) == 0 {
		fmt.Fprintln(r.err, "ci-backfill: Dispatch stores no open pull request, so there is nothing to compare")
		return 1
	}
	compared, err := r.compare(ctx, heads)
	if err != nil {
		fmt.Fprintf(r.err, "ci-backfill: %v\n", err)
		return 1
	}
	var again []int
	var differing []compareHead
	for i, c := range compared {
		if len(c.differences) > 0 {
			again, differing = append(again, i), append(differing, c.head)
		}
	}
	if len(differing) > 0 {
		fmt.Fprintf(r.out, "ci-backfill: %d of %d heads differ; the run reads them again in %s\n", len(differing), len(heads), compareReadAgainAfter)
		if err := r.clock.Sleep(ctx, compareReadAgainAfter); err != nil {
			fmt.Fprintf(r.err, "ci-backfill: %v\n", err)
			return 1
		}
		second, err := r.compare(ctx, differing)
		if err != nil {
			fmt.Fprintf(r.err, "ci-backfill: %v\n", err)
			return 1
		}
		for n, i := range again {
			compared[i] = second[n]
		}
	}
	var equal, running, different, unread, byHand int
	for _, c := range compared {
		if c.byHand > 0 {
			byHand += c.byHand
			fmt.Fprintf(r.out, "ci-backfill: not compared: %s: %d checks of runs started by hand\n", c.head, c.byHand)
		}
		switch {
		case c.unread != nil:
			unread++
			fmt.Fprintf(r.out, "ci-backfill: head not read: %s: %v\n", c.head, c.unread)
		case len(c.differences) > 0:
			different++
			for _, difference := range c.differences {
				fmt.Fprintf(r.out, "ci-backfill: difference: %s %s\n", c.head, difference)
			}
		default:
			equal++
			if c.running {
				running++
			}
		}
	}
	lost, err := r.writeLosses(ctx)
	if err != nil {
		fmt.Fprintf(r.err, "ci-backfill: read what the receipts say was lost: %v\n", err)
	}
	fmt.Fprintf(r.out, "ci-backfill: compared: %d heads read, %d heads equal, %d of them with a suite running now, %d heads different, %d heads GitHub did not answer, %d checks of runs started by hand not compared, %d GitHub calls\n",
		equal+different, equal, running, different, unread, byHand, r.calls())
	if different > 0 || unread > 0 || lost || err != nil {
		return 1
	}
	return 0
}

func (r *ciCompareRun) compare(ctx context.Context, heads []compareHead) ([]comparedHead, error) {
	compared := make([]comparedHead, len(heads))
	refused, scopes := map[string]error{}, map[string]string{}
	byInstallation := map[string][]int{}
	for i, h := range heads {
		compared[i].head = h
		repo := strings.ToLower(h.repo)
		if _, asked := refused[repo]; !asked {
			token, err := r.token(ctx, h)
			refused[repo], scopes[repo] = err, r.github.TokenScope(token)
		}
		if compared[i].unread = refused[repo]; compared[i].unread == nil {
			byInstallation[scopes[repo]] = append(byInstallation[scopes[repo]], i)
		}
	}
	for _, scope := range slices.Sorted(maps.Keys(byInstallation)) {
		var limited error
		for batch := range slices.Chunk(byInstallation[scope], compareHeadsPerQuery) {
			if limited != nil {
				for _, i := range batch {
					compared[i].unread = limited
				}
				continue
			}
			asked := make([]compareHead, len(batch))
			for n, i := range batch {
				asked[n] = heads[i]
			}
			for n, answer := range r.read(ctx, asked) {
				c := &compared[batch[n]]
				if c.unread = answer.err; c.unread != nil {
					if rateLimited(c.unread) {
						limited = c.unread
					}
					continue
				}
				record, err := cievents.Read(ctx, r.pool, c.head.repo, c.head.sha)
				if err != nil {
					return nil, fmt.Errorf("read the record of %s: %w", c.head, err)
				}
				events, err := record.SuiteEvents(ctx, r.pool)
				if err != nil {
					return nil, fmt.Errorf("read the record of %s: %w", c.head, err)
				}
				c.differences, c.running, c.byHand = compareRecord(answer, record, events)
			}
		}
	}
	return compared, nil
}

func (r *ciCompareRun) token(ctx context.Context, h compareHead) (string, error) {
	owner, name, _ := strings.Cut(h.repo, "/")
	token, err := r.github.RepositoryToken(ctx, owner, name)
	if err != nil {
		return "", fmt.Errorf("mint the installation's token: %w", err)
	}
	return token, nil
}

func rateLimited(err error) bool {
	_, limited := errors.AsType[*githubapp.RateLimitError](err)
	return limited
}

var errListNotWhole = errors.New("GitHub's list is not whole")

type headResults struct {
	results []gitHubResult
	counted int
	suites  []gitHubSuite
	next    string
	err     error
}

func (h headResults) notWhole() error {
	if len(h.results) != h.counted {
		return fmt.Errorf("%w: %d results listed, %d counted", errListNotWhole, len(h.results), h.counted)
	}
	listed := map[string]bool{}
	for _, result := range h.results {
		if listed[result.ID] {
			return fmt.Errorf("%w: one of its %d results is listed twice", errListNotWhole, h.counted)
		}
		listed[result.ID] = true
	}
	return nil
}

func (r *ciCompareRun) read(ctx context.Context, heads []compareHead) []headResults {
	answers := r.query(ctx, heads, "", comparePageSizes[0])
	for i, answer := range answers {
		if answer.err != nil && !rateLimited(answer.err) {
			answer = r.page(ctx, heads[i], "")
		}
		if answer = r.furtherPages(ctx, heads[i], answer); errors.Is(answer.err, errListNotWhole) {
			answer = r.furtherPages(ctx, heads[i], r.page(ctx, heads[i], ""))
		}
		answers[i] = answer
	}
	return answers
}

func (r *ciCompareRun) page(ctx context.Context, h compareHead, after string) headResults {
	var page headResults
	for _, size := range comparePageSizes {
		if page = r.query(ctx, []compareHead{h}, after, size)[0]; page.err == nil || rateLimited(page.err) {
			break
		}
	}
	return page
}

func (r *ciCompareRun) furtherPages(ctx context.Context, h compareHead, read headResults) headResults {
	for read.err == nil && read.next != "" {
		page := r.page(ctx, h, read.next)
		if page.err == nil && page.next == read.next {
			page.err = errors.New("GitHub answered the same page twice")
		}
		page.results, page.counted = append(read.results, page.results...), max(read.counted, page.counted)
		read = page
	}
	if read.err == nil {
		read.err = read.notWhole()
	}
	return read
}

func (r *ciCompareRun) query(ctx context.Context, heads []compareHead, after string, size int) []headResults {
	answers := make([]headResults, len(heads))
	fail := func(err error) []headResults {
		for i := range answers {
			answers[i] = headResults{err: err}
		}
		return answers
	}
	query, variables := compareQuery(heads, after, size)
	body, err := r.send(ctx, heads[0], query, variables)
	if err != nil {
		return fail(err)
	}
	var answer struct {
		Data   map[string]*gitHubHead
		Errors []gitHubQueryError
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return fail(fmt.Errorf("decode GitHub's answer: %w", githubapp.ShownErr(err)))
	}
	for i, h := range heads {
		answers[i] = answer.Data["h"+strconv.Itoa(i)].page(h.sha)
	}
	for _, entry := range answer.Errors {
		i, named := entry.head(len(heads))
		if !named {
			return fail(entry.failure())
		}
		answers[i] = headResults{err: entry.failure()}
	}
	return answers
}

func (r *ciCompareRun) send(ctx context.Context, h compareHead, query string, variables map[string]any) ([]byte, error) {
	for waited := false; ; waited = true {
		if err := r.clock.Sleep(ctx, githubapp.GraphQLWait(r.took, compareGraphQLTimePerMinute)); err != nil {
			return nil, err
		}
		token, err := r.token(ctx, h)
		if err != nil {
			return nil, err
		}
		body, status, header, times, err := r.github.GraphQLTimed(ctx, token, query, variables, githubapp.GraphQLBulk)
		r.took = times.GitHub
		if err == nil {
			err = githubapp.CheckResponse(status, header, body)
		}
		limit, limited := errors.AsType[*githubapp.RateLimitError](err)
		if !limited || waited {
			return body, err
		}
		fmt.Fprintf(r.out, "ci-backfill: waiting %s: %v\n", limit.Wait.Round(time.Second), limit)
		if err := r.clock.Sleep(ctx, limit.Wait); err != nil {
			return nil, err
		}
	}
}

func compareQuery(heads []compareHead, after string, size int) (string, map[string]any) {
	var parameters, fields strings.Builder
	variables := map[string]any{"first": size}
	for i, h := range heads {
		index := strconv.Itoa(i)
		owner, name, _ := strings.Cut(h.repo, "/")
		variables["o"+index], variables["n"+index], variables["s"+index], variables["a"+index] = owner, name, h.sha, nil
		if after != "" {
			variables["a"+index] = after
		}
		fmt.Fprintf(&parameters, ", $o%[1]d: String!, $n%[1]d: String!, $s%[1]d: GitObjectID!, $a%[1]d: String", i)
		fmt.Fprintf(&fields, ` h%[1]d: repository(owner: $o%[1]d, name: $n%[1]d) { object(oid: $s%[1]d) { ... on Commit { oid checkSuites(first: 100) { nodes { databaseId status } }
			statusCheckRollup { contexts(first: $first, after: $a%[1]d) { totalCount pageInfo { hasNextPage endCursor } nodes { __typename
				... on CheckRun { id databaseId name status conclusion checkSuite { databaseId status } }
				... on StatusContext { id context state createdAt } } } } } } }`, i)
	}
	return "query($first: Int!" + parameters.String() + ") {" + fields.String() + " }", variables
}

type gitHubQueryError struct {
	Type, Message string
	Path          []any
}

func (entry gitHubQueryError) head(n int) (int, bool) {
	if len(entry.Path) == 0 {
		return 0, false
	}
	field, _ := entry.Path[0].(string)
	i, err := strconv.Atoi(strings.TrimPrefix(field, "h"))
	return i, err == nil && i >= 0 && i < n
}

func (entry gitHubQueryError) failure() error {
	return errors.New("GitHub answered " + githubapp.ShownBody(strings.TrimPrefix(entry.Type+": "+entry.Message, ": ")))
}

type gitHubHead struct {
	Object *struct {
		OID               string
		CheckSuites       struct{ Nodes []gitHubSuite }
		StatusCheckRollup *struct {
			Contexts struct {
				TotalCount int
				PageInfo   struct {
					HasNextPage bool
					EndCursor   string
				}
				Nodes []*gitHubResult
			}
		}
	}
}

type gitHubSuite struct {
	DatabaseID int64
	Status     string
}

type gitHubResult struct {
	Type                     string `json:"__typename"`
	ID                       string
	DatabaseID               int64
	Name, Status, Conclusion string
	CheckSuite               gitHubSuite
	Context, State           string
	CreatedAt                time.Time
}

func (head *gitHubHead) page(sha string) headResults {
	if head == nil || head.Object == nil || head.Object.OID != sha {
		return headResults{err: errors.New("GitHub answered no such commit")}
	}
	page := headResults{suites: head.Object.CheckSuites.Nodes}
	if head.Object.StatusCheckRollup == nil {
		return page
	}
	contexts := head.Object.StatusCheckRollup.Contexts
	page.counted = contexts.TotalCount
	for _, node := range contexts.Nodes {
		if node == nil || node.Type != "CheckRun" && node.Type != "StatusContext" {
			return headResults{err: errors.New("GitHub answered a result it does not show")}
		}
		page.results = append(page.results, *node)
	}
	if contexts.PageInfo.HasNextPage {
		if page.next = contexts.PageInfo.EndCursor; page.next == "" {
			return headResults{err: errors.New("GitHub answered a further page with no cursor")}
		}
	}
	return page
}

type resultScope int

const (
	everyResult resultScope = iota
	oneSuite
	oneCheck
	oneStatus
)

type resultKey struct {
	scope resultScope
	suite int64
	name  string
}

func (k resultKey) String() string {
	switch k.scope {
	case oneSuite:
		return fmt.Sprintf("check suite %d", k.suite)
	case oneCheck:
		return fmt.Sprintf("check %q of suite %d", k.name, k.suite)
	case oneStatus:
		return fmt.Sprintf("status %q", k.name)
	}
	return "every result"
}

func gapKey(gap cievents.Gap) (resultKey, string) {
	switch {
	case gap.Name != "" && gap.FromStatus:
		return resultKey{scope: oneStatus, name: gap.Name}, gap.Reason
	case gap.Name != "" && gap.SuiteID != 0:
		return resultKey{scope: oneCheck, suite: gap.SuiteID, name: gap.Name}, gap.Reason
	case gap.Name != "":
		return resultKey{}, fmt.Sprintf("%s of check %q", gap.Reason, gap.Name)
	case gap.SuiteID != 0:
		return resultKey{scope: oneSuite, suite: gap.SuiteID}, gap.Reason
	}
	return resultKey{}, gap.Reason
}

const startedByHand = "workflow_dispatch"

func compareRecord(answered headResults, record cievents.Head, events map[int64]string) (differences []string, running bool, byHand int) {
	github, checks := map[resultKey]string{}, 0
	for _, suite := range answered.suites {
		github[resultKey{scope: oneSuite, suite: suite.DatabaseID}] = strings.ToLower(suite.Status)
	}
	newest := map[resultKey]gitHubResult{}
	for _, result := range answered.results {
		key, value := resultKey{scope: oneStatus, name: result.Context}, result.State
		if result.Type == "CheckRun" {
			checks++
			key, value = resultKey{scope: oneCheck, suite: result.CheckSuite.DatabaseID, name: result.Name}, runValue(result.DatabaseID, result.Status, result.Conclusion)
			github[resultKey{scope: oneSuite, suite: result.CheckSuite.DatabaseID}] = strings.ToLower(result.CheckSuite.Status)
		}
		held, seen := newest[key]
		if !seen || result.DatabaseID > held.DatabaseID || result.CreatedAt.After(held.CreatedAt) {
			newest[key], github[key] = result, strings.ToLower(value)
		}
	}
	if len(newest) > 0 {
		github[resultKey{}] = fmt.Sprintf("%d results", len(newest))
	}
	stored, runs := map[resultKey][]string{}, map[resultKey]cievidence.CheckRun{}
	if record.Known {
		for _, run := range record.Runs {
			key := resultKey{scope: oneCheck, suite: run.CheckSuiteID, name: run.Name}
			if run.ID > runs[key].ID {
				runs[key], stored[key] = run, []string{runValue(run.ID, string(run.Status), string(run.Conclusion))}
			}
		}
		for _, status := range record.Statuses {
			stored[resultKey{scope: oneStatus, name: status.Context}] = []string{string(status.State)}
		}
	}
	differ := map[resultKey]bool{}
	if record.Known {
		for key := range newest {
			differ[key] = !slices.Equal(stored[key], []string{github[key]})
		}
		for key, value := range stored {
			_, listed := newest[key]
			stuck := runs[key].Status != cievidence.RunCompleted && github[resultKey{scope: oneSuite, suite: key.suite}] == "completed"
			if events[key.suite] == startedByHand && !listed && !stuck {
				byHand++
				continue
			}
			differ[key] = !slices.Equal(value, []string{github[key]})
		}
	}
	for _, gap := range record.Missing {
		key, reason := gapKey(gap)
		if suite := github[key]; reason == cievents.GapSuiteRunning && suite != "" && suite != "completed" {
			running = true
			continue
		}
		stored[key], differ[key] = append(stored[key], reason), true
	}
	if !record.Known || record.StatusOnly && checks == 0 {
		stored[resultKey{}], differ[resultKey{}] = append(stored[resultKey{}], "unread"), true
	}
	for _, key := range slices.SortedFunc(maps.Keys(differ), func(a, b resultKey) int {
		return cmp.Or(cmp.Compare(a.scope, b.scope), cmp.Compare(a.suite, b.suite), cmp.Compare(a.name, b.name))
	}) {
		if differ[key] {
			differences = append(differences, fmt.Sprintf("%s: GitHub %s, record %s", key,
				cmp.Or(github[key], "nothing"), cmp.Or(strings.Join(stored[key], ", "), "nothing")))
		}
	}
	return differences, running, byHand
}

func runValue(id int64, status, conclusion string) string {
	value := fmt.Sprintf("run %d %s", id, status)
	if conclusion == "" {
		return value
	}
	return value + "/" + conclusion
}

const sinceActivation = `coalesce((select max(recorded_at) from ci_lane_controls where op = 'activate'), '-infinity')`

const compareReceiptsQuery = `select r.repo, r.head_sha, r.kind || ' ' || coalesce(nullif(r.context, ''), r.object_id::text), r.delivery_guid, clock_timestamp() - r.received_at
	from ci_receipt_debts r
	where r.received_at >= ` + sinceActivation + ` and r.raw_seq > r.answered_through and exists (
		select 1 from ci_receipt_uncovered u
		where u.repo = r.repo and u.head_sha = r.head_sha and u.kind = r.kind and u.object_id = r.object_id and u.context = r.context
			and u.attempt = r.attempt and u.stream_epoch = r.stream_epoch and u.delivery_guid = r.delivery_guid offset 0)
	order by r.received_at`

const compareGapsQuery = `select stream_epoch, first_seq, last_seq, clock_timestamp() - gap_to from ci_event_gaps
	where closed_at is null and gap_to >= ` + sinceActivation + ` order by gap_to`

const compareReaderQuery = `select clock_timestamp() - greatest(behind_since, least(last_applied_published_at, oldest_open_published_at))
	from ci_event_positions where durable = $1 and worker = 0`

func (r *ciCompareRun) writeLosses(ctx context.Context) (bool, error) {
	rows, err := r.pool.Query(ctx, compareReceiptsQuery)
	if err != nil {
		return false, err
	}
	var due, young, gaps int
	var repo, sha, object, delivery string
	var age time.Duration
	if _, err := pgx.ForEachRow(rows, []any{&repo, &sha, &object, &delivery, &age}, func() error {
		if age <= compareReceiptDue {
			young++
			return nil
		}
		due++
		fmt.Fprintf(r.out, "ci-backfill: receipt without a result: %s %s %s, delivery %s, received %s ago\n", repo, sha, object, delivery, age.Truncate(time.Minute))
		return nil
	}); err != nil {
		return false, err
	}
	if rows, err = r.pool.Query(ctx, compareGapsQuery); err != nil {
		return false, err
	}
	var epoch, first, last int64
	if _, err := pgx.ForEachRow(rows, []any{&epoch, &first, &last, &age}, func() error {
		gaps++
		fmt.Fprintf(r.out, "ci-backfill: open gap: sequences %d to %d of stream epoch %d, last seen %s ago\n", first, last, epoch, age.Truncate(time.Minute))
		return nil
	}); err != nil {
		return false, err
	}
	err = r.pool.QueryRow(ctx, compareReaderQuery, cievidence.ReceiptsDurable).Scan(&age)
	late := err != nil || age > compareReceiptDue
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		fmt.Fprintf(r.out, "ci-backfill: %s has recorded no position, so it has read no receipt\n", cievidence.ReceiptsDurable)
	case err != nil:
		return false, err
	case late:
		fmt.Fprintf(r.out, "ci-backfill: %s has not read every receipt for %s\n", cievidence.ReceiptsDurable, age.Truncate(time.Minute))
	}
	fmt.Fprintf(r.out, "ci-backfill: %d receipts without a result for over %s, %d younger, %d open gaps\n", due, compareReceiptDue, young, gaps)
	return due > 0 || gaps > 0 || late, nil
}
