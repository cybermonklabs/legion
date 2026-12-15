package main

// cistatuses.go is the commit status recovery pass. The listener drops GitHub's `status` event,
// which names no pull request, and the GitHub App is not subscribed to `status` events, so a
// commit status reaches a head's CI record through this pass alone. It reads the open heads'
// commit statuses from GitHub and writes each through the CI store's writer
// (cistore.Writer.RecordStatus), and reads and writes nothing else of GitHub or of the store: it
// reads a head's record (Writer.ReadHead) to know whether to read the head at all. Dispatch's NATS
// grant admits any write of a pull request's record in envoy_ci_state, a check run's as well as a
// status's (natsgrant.RecordStatusCalls); only this code keeps those writes to commit statuses.
//
// It takes heads up as the CI reconcile's head pass of a build before this one does: an open
// head, once its event is ciStatusesGrace old, that no pass stamped at its commit. A head whose
// record carries it on by itself is stamped with no GitHub read; any other is read from GitHub,
// written, and read again on ciStatusesReadBackoff while its pull request is open at that commit
// and its record carries nothing.
//
// The pass goes at the first of two exits, each read from seven days of its lines:
//
//   - Statuses unchanged: with the GitHub App subscribed to `status` events, a 7-day window passes
//     in which every pass logs failed_reads=0 and recovered_statuses_new=0, the window's
//     heads_compared and statuses_compared are above zero, and the heads whose only CI evidence is
//     commit statuses answer from delivered `status` events.
//   - No status: a 7-day window passes in which every pass logs failed_reads=0 and
//     statuses_compared=0 and every day holds a pass that logs heads_compared above zero, which
//     with the other two is a pass that logs clean_no_status=true. No head the pass read in it holds
//     a settled commit status in GitHub's answer, so nothing is left for it to recover; the webhook
//     redelivery sweep stays the recovery of a `status` delivery that fails after it goes.
//
// statuses_compared counts the statuses of GitHub's combined status of each head the pass reads,
// each one it writes, never a status the head's record held already: while the listener drops
// `status` events a record holds a status only once this pass wrote it, so a count of the record
// would read zero for every status GitHub holds that the pass has not yet written. A status still
// pending is not counted, since the record takes none, and is counted at the read that finds it
// settled, while the pull request is open at that commit. A head given up for a failure no later
// read mends counts in heads_given_up and in no compared count, never in failed_reads, so a window
// whose heads were all given up has heads_compared=0 and meets neither exit.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logging"
)

const (
	// ciStatusesInterval is how often one process runs the pass, and the pass's own bound, so the
	// lease is free when the next pass is due.
	ciStatusesInterval = 5 * time.Minute
	// ciStatusesLease is the lease a build before this one runs its CI reconcile under, which
	// reads the same statuses: while a release rolls, the two builds then share one period, and
	// never both read GitHub in it.
	ciStatusesLease = "ci-reconcile"
	// ciStatusesGrace is how old a head's event is before the pass first takes the head up, so the
	// statuses the push's first minutes post are there at the first read.
	ciStatusesGrace = 10 * time.Minute
	// ciStatusesPerPass is the most heads one pass takes up: a status page each, at
	// ciStatusesPace, fills about the pass's bound.
	ciStatusesPerPass = 500
	// ciStatusesPace is the pause the pass leaves between two status pages, so its requests come
	// one at a time, two a second at most.
	ciStatusesPace = 500 * time.Millisecond
	// ciStatusesMaxPages bounds one head's listing: GitHub's combined status lists the newest
	// status of each context, a hundred to a page, and an answer still full past this many pages
	// is read as a failed listing.
	ciStatusesMaxPages = 100
	// ciStatusesForget is how long past its due time the pass remembers a head it has not taken up
	// again: one whose pull request closed or moved to another commit.
	ciStatusesForget = 6 * time.Hour
	// ciStatusesCaller is the caller kind the rate reading counts the pass's GitHub calls under.
	ciStatusesCaller = "ci_statuses"
	// statusPassLine is the message of the one INFO line each pass logs.
	statusPassLine = "dispatch ci statuses: recovered the commit statuses no event delivered"
)

var (
	// ciStatusesReadBackoff is when the pass reads a head again after the reads-th read in a row
	// that took every status it could: ten minutes, doubled at each read, up to six hours. A status
	// GitHub takes after a read reaches the record at the next one, for as long as the pull request
	// is open at that commit, and a head open for days costs four reads a day.
	ciStatusesReadBackoff = retry.Backoff{Base: 10 * time.Minute, Cap: 6 * time.Hour}
	// ciStatusesFailBackoff is when the pass reads a head again after the failures-th failed read
	// in a row: one minute, doubled, up to eight, which rides out a GitHub error or a NATS
	// reconnect without spending the App's budget on a head that fails again at once.
	ciStatusesFailBackoff = retry.Backoff{Base: time.Minute, Cap: 8 * time.Minute}
	// errTooManyStatusPages ends a listing GitHub keeps answering full.
	errTooManyStatusPages = fmt.Errorf("the combined status did not end within %d pages", ciStatusesMaxPages)
)

// statusRecorder is what the pass reads and writes through: the CI store's writer, of which it
// reads a head's record (ReadHead), to know whether the record carries the head, and writes its
// commit statuses (RecordStatus), each a call on a pull request's record key alone.
type statusRecorder interface {
	ReadHead(owner, repo, number, sha string) (cistore.HeadRecord, error)
	RecordStatus(context.Context, contracts.StatusObservation) (bool, error)
}

// statusHead is one open pull request's head as pull_request_heads stores it: the repository
// under the row's name, the pull request's number and the head commit.
type statusHead struct {
	repo   string
	number int
	sha    string
}

// statusPlan is what the pass's read of the heads is told: the grace and the most heads it takes
// up; waiting, the heads the pass read that are not due yet, which it leaves out; and due, the
// heads it read that are due again, each with when it read it (readAt), which it takes after every
// head the pass has not read, the one read longest ago first.
type statusPlan struct {
	grace   time.Duration
	limit   int
	waiting []statusHead
	due     []statusHead
	readAt  []time.Time
}

// statusHeads reads the heads one pass takes up, by plan.
type statusHeads func(ctx context.Context, plan statusPlan) ([]statusHead, error)

// statusWait is what the pass remembers of a head it took up: how many reads in a row compared
// its statuses, how many failed, when it last read the head and when it reads it again.
type statusWait struct {
	reads, failures int
	readAt, dueAt   time.Time
}

// statusLimit is the rate limit that ended a pass: the scope it was found or answered under, and
// when GitHub takes a request under it again.
type statusLimit struct {
	scope string
	until time.Time
}

// statusCounts is what one pass did, as its line reports it.
type statusCounts struct {
	// heads is the heads the pass took up; headsCompared those whose statuses it read to the last
	// page and wrote every one of without an error; statusesCompared the statuses it wrote without
	// an error, a write that found the status there already among them; recovered those of them
	// that added a status to the head's record or changed one it held.
	heads, headsCompared, statusesCompared, recovered int
	// failed is the heads whose read or write failed, a rate limit that ended the pass at a head
	// among them; givenUp those whose read failed for a reason no later read mends;
	// withoutStatuses those whose token holds no Commit statuses, which the pass did not read.
	failed, givenUp, withoutStatuses int
	// carried is the heads whose record carried them on by itself, which the pass stamped with no
	// GitHub read.
	carried int
	// pages is the status pages the pass asked GitHub for, which it paces.
	pages int
	// limit is the rate limit that ended the pass, nil for none; deadline says its own bound
	// ended it.
	limit    *statusLimit
	deadline bool
}

// clean reports whether the pass counts toward the first exit of the pass's removal, statuses
// unchanged: it compared at least one head and one status, no read or write failed and nothing it
// compared was new.
func (c *statusCounts) clean() bool {
	return c.headsCompared > 0 && c.statusesCompared > 0 && c.failed == 0 && c.recovered == 0
}

// cleanNoStatus reports whether the pass counts toward the second exit, no status: it compared at
// least one head, found no settled status to write on any head it read, and no read or write
// failed.
func (c *statusCounts) cleanNoStatus() bool {
	return c.headsCompared > 0 && c.statusesCompared == 0 && c.failed == 0
}

// statusRecovery is the commit status recovery pass. One process runs it at a time, under
// ciStatusesLease every ciStatusesInterval (startGitHubLoops); its waits are this process's own,
// so a deployment of two processes reads a head at most once a wait for each.
type statusRecovery struct {
	// github reads each head's statuses with the head's own installation token.
	github *githubapp.Client
	// limits is the GitHub rate limits every Dispatch process shares; nil shares none.
	limits *ratelimit.Store
	// open binds the CI store's writer afresh for each pass, so a pass after a reconnect writes
	// through the connection the client holds then.
	open func() (statusRecorder, error)
	// heads reads the heads a pass takes up (pullRequestHeads).
	heads statusHeads
	// stamp marks a head's row taken up at its commit (stampStatusHead).
	stamp func(ctx context.Context, head statusHead) error
	// logger takes the pass's line and its WARN lines.
	logger *slog.Logger
	// pace is the pause between two status pages; zero waits for nothing.
	pace time.Duration
	// bound is how long one pass may run; zero is unbounded.
	bound time.Duration
	// now is the pass's clock for its waits, time.Now where nil.
	now func() time.Time

	waits map[statusHead]statusWait
}

// newStatusRecovery builds the pass for the App whose key Dispatch holds, on an App client of its
// own that obeys the rate limits every process shares and counts its calls on counted for the rate
// reading. It answers nil where the pass cannot run: no NATS to write the records to, or no App
// key to sign the reads with. Each pass binds the CI store's writer through the client's own
// connection and JetStream context, which it reads under the client's lock, and a pass while NATS
// is down binds none and reads nothing. The writer is given no watch of the verify requests, which
// the pass never lists.
func newStatusRecovery(natsClient *bus.Client, database *store.Store, app *auth.AppConfig, apiBase string, counted *githubrate.Counter) (*statusRecovery, error) {
	if natsClient == nil {
		return nil, nil
	}
	limits := ratelimit.New(database.Pool)
	github, err := githubapp.New(app, apiBase, githubapp.WithLimits(limits), githubapp.WithRateCounter(counted))
	if err != nil || github == nil {
		return nil, err
	}
	writerLog := logging.New("ci-statuses")
	return &statusRecovery{
		github: github,
		limits: limits,
		open: func() (statusRecorder, error) {
			if !natsClient.Connected() {
				return nil, errors.New("NATS is not connected, so the CI record writer cannot be bound yet")
			}
			writer, err := cistore.OpenWriter(natsClient.Connection(), natsClient.JS(), writerLog, nil)
			if err != nil {
				return nil, err
			}
			return writer, nil
		},
		heads:  pullRequestHeads(database.Pool),
		stamp:  stampStatusHead(database.Pool),
		logger: slog.Default(),
		pace:   ciStatusesPace,
		bound:  ciStatusesInterval,
	}, nil
}

// statusHeadsQuery reads the heads a pass takes up: every open pull request's head Dispatch
// stores, the rows the `pull_request` events write, that no pass stamped at its commit
// (ci_read_sha, which pull_request_heads_ci_unread indexes) and whose event is at least $1 seconds
// old, less the heads the pass waits on ($3, $4, $5); those the pass has not read first, the newest
// event first, then those due again ($6, $7, $8 with each read time $9), the one read longest ago
// first; at most $2 of them.
const statusHeadsQuery = `
	select h.repo, h.number, h.head_sha from pull_request_heads h
	left join unnest($6::text[], $7::bigint[], $8::text[], $9::timestamptz[]) as r(repo, number, sha, read_at)
	  on r.repo = h.repo and r.number = h.number and r.sha = h.head_sha
	where h.state = 'open' and h.head_sha <> '' and h.ci_read_sha is distinct from h.head_sha
	  and (h.event_at is null or h.event_at <= now() - make_interval(secs => $1))
	  and not exists (
		select 1 from unnest($3::text[], $4::bigint[], $5::text[]) as w(repo, number, sha)
		where w.repo = h.repo and w.number = h.number and w.sha = h.head_sha)
	order by r.read_at nulls first, h.event_at desc nulls last, h.repo, h.number
	limit $2`

// pullRequestHeads is the pass's read of the heads on pool (statusHeadsQuery).
func pullRequestHeads(pool *store.Pool) statusHeads {
	return func(ctx context.Context, plan statusPlan) ([]statusHead, error) {
		waitRepos, waitNumbers, waitSHAs := headColumns(plan.waiting)
		dueRepos, dueNumbers, dueSHAs := headColumns(plan.due)
		rows, err := pool.Query(ctx, statusHeadsQuery, plan.grace.Seconds(), plan.limit,
			waitRepos, waitNumbers, waitSHAs, dueRepos, dueNumbers, dueSHAs, plan.readAt)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var heads []statusHead
		for rows.Next() {
			var head statusHead
			if err := rows.Scan(&head.repo, &head.number, &head.sha); err != nil {
				return nil, err
			}
			heads = append(heads, head)
		}
		return heads, rows.Err()
	}
}

// headColumns is heads as the three arrays statusHeadsQuery joins them by.
func headColumns(heads []statusHead) (repos []string, numbers []int64, shas []string) {
	repos, numbers, shas = make([]string, len(heads)), make([]int64, len(heads)), make([]string, len(heads))
	for i, head := range heads {
		repos[i], numbers[i], shas[i] = head.repo, int64(head.number), head.sha
	}
	return repos, numbers, shas
}

// pass runs one pass within ctx and logs its one INFO line (report), whatever ends it. It takes up
// the heads statusHeads answers by the pass's plan, and for each reads every page of the commit's
// combined status (githubapp.Client.CommitStatuses) with the head's own installation token where
// that token holds Commit statuses, and writes each status in success, failure or error
// (contracts.GithubStatusObservation) through the CI store's writer, under the name GitHub gives
// the repository. A rate limit in force on the App, or on the head's installation, or one GitHub
// answers, ends the pass where it stands, and the next pass takes the head up again; its own bound
// does too. Every GitHub request the pass sends is counted, the installation lookups and token
// mints among them.
func (r *statusRecovery) pass(ctx context.Context) {
	started := time.Now()
	var c statusCounts
	var calls atomic.Int64
	ctx = githubapp.WithRequestObserver(githubrate.WithCaller(ctx, ciStatusesCaller), func(githubapp.RequestAnswer) { calls.Add(1) })
	if r.bound > 0 {
		bounded, cancel := context.WithTimeout(ctx, r.bound)
		defer cancel()
		ctx = bounded
	}
	defer func() { r.report(&c, calls.Load(), time.Since(started)) }()
	if r.limited(ctx, &c, githubapp.AppScope) {
		return
	}
	writer, err := r.open()
	if err != nil {
		r.logger.Warn("dispatch ci statuses: bound no CI record writer", "error", err)
		return
	}
	heads, err := r.heads(ctx, r.plan(r.clock()))
	if err != nil {
		if !r.cutShort(ctx, &c) {
			r.logger.Warn("dispatch ci statuses: read no open head", "error", err)
		}
		return
	}
	for _, head := range heads {
		if r.cutShort(ctx, &c) {
			return
		}
		c.heads++
		if r.takeUp(ctx, writer, head, &c) {
			return
		}
	}
}

// takeUp reads and records one head, and answers whether the pass ends here: a rate limit, or
// the pass's own end.
func (r *statusRecovery) takeUp(ctx context.Context, writer statusRecorder, head statusHead, c *statusCounts) (end bool) {
	owner, name, err := refs.SplitGitHubRepo(head.repo)
	if err != nil {
		r.gaveUp(ctx, head, c, err)
		return false
	}
	if carried, ok := r.carries(ctx, writer, head, owner, name, c); !ok || carried {
		return false
	}
	if r.limited(ctx, c, githubapp.AppScope) {
		c.failed++
		return true
	}
	token, statuses, err := r.github.RepositoryTokenWithStatuses(ctx, owner, name)
	if err != nil {
		return r.readFailed(ctx, head, c, err, githubapp.AppScope)
	}
	if !statuses {
		c.withoutStatuses++
		r.readLater(head)
		return false
	}
	scope := r.github.TokenScope(token)
	if r.limited(ctx, c, statusScopes(scope)...) {
		c.failed++
		return true
	}
	objects, repository, err := r.readStatuses(ctx, token, owner, name, head.sha, c)
	if err != nil {
		return r.readFailed(ctx, head, c, err, scope)
	}
	// The record is keyed by the name GitHub gives the repository, the name the listener keys the
	// webhook's records by, which the row may spell in another case.
	if gitHubOwner, gitHubName, err := refs.SplitGitHubRepo(repository); err == nil {
		owner, name = gitHubOwner, gitHubName
	}
	number := strconv.Itoa(head.number)
	written := true
	for _, raw := range objects {
		observation, mapped := contracts.GithubStatusObservation(raw, owner, name, number, head.sha)
		if !mapped {
			continue
		}
		changed, err := writer.RecordStatus(ctx, observation)
		if err != nil {
			if r.cutShort(ctx, c) {
				return true
			}
			written = false
			r.logger.Warn("dispatch ci statuses: did not record a commit status",
				"context", observation.Context, "repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
			continue
		}
		c.statusesCompared++
		if changed {
			c.recovered++
		}
	}
	if !written {
		c.failed++
		r.failedAgain(head)
		return false
	}
	c.headsCompared++
	if carried, ok := r.carries(ctx, writer, head, owner, name, c); ok && !carried {
		r.readLater(head)
	}
	return false
}

// readStatuses reads every page of the combined status of owner/name at sha, a page short of a
// hundred ending it, and answers the statuses and the repository's name as GitHub spells it.
func (r *statusRecovery) readStatuses(ctx context.Context, token, owner, name, sha string, c *statusCounts) ([]map[string]any, string, error) {
	var objects []map[string]any
	var repository string
	for page := 1; page <= ciStatusesMaxPages; page++ {
		r.wait(ctx, c)
		c.pages++
		answer, err := r.github.CommitStatuses(ctx, token, owner, name, sha, page, "")
		if err != nil {
			return nil, "", err
		}
		objects = append(objects, answer.Objects...)
		repository = cmp.Or(repository, answer.Repository)
		if !answer.Full {
			return objects, repository, nil
		}
	}
	return nil, "", errTooManyStatusPages
}

// wait leaves the pass's pace before each status page but its first.
func (r *statusRecovery) wait(ctx context.Context, c *statusCounts) {
	if r.pace <= 0 || c.pages == 0 {
		return
	}
	timer := time.NewTimer(r.pace)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

// readFailed takes a failed read of head: a rate limit ends the pass, as does the pass's own end;
// a failure no later read mends gives the head up for ciStatusesReadBackoff's cap; any other is a
// failed read, read again after ciStatusesFailBackoff. It answers whether the pass ends here.
func (r *statusRecovery) readFailed(ctx context.Context, head statusHead, c *statusCounts, err error, scope string) bool {
	if limited, ok := githubapp.AsRateLimit(err); ok {
		c.failed++
		c.limit = &statusLimit{scope: cmp.Or(limited.Scope, scope), until: r.clock().Add(limited.Wait)}
		return true
	}
	if r.cutShort(ctx, c) {
		return true
	}
	if lastingFailure(err) {
		r.gaveUp(ctx, head, c, err)
		return false
	}
	c.failed++
	retry := r.failedAgain(head)
	r.logger.Warn("dispatch ci statuses: did not read a head's commit statuses",
		"repository", head.repo, "pr", head.number, "sha", head.sha, "retry_in", retry.String(), "error", err)
	return false
}

// lastingFailure reports whether err is one every later read of the head meets again: the App not
// installed on the repository, GitHub's 403 with no rate limit behind it or 404
// (githubapp.ErrRepositoryUnreadable), 410, an answer past the client's limit, or a listing that
// does not end.
func lastingFailure(err error) bool {
	var tooLarge *githubapp.ResponseTooLargeError
	var status *githubapp.StatusError
	switch {
	case errors.Is(err, githubapp.ErrNoInstallation), errors.Is(err, githubapp.ErrRepositoryUnreadable),
		errors.Is(err, errTooManyStatusPages), errors.As(err, &tooLarge):
		return true
	case errors.As(err, &status):
		return status.Status == http.StatusNotFound || status.Status == http.StatusGone
	}
	return false
}

// gaveUp counts head given up for a failure no later read mends, names it at WARN, and stamps it,
// so no pass takes it up again at that commit.
func (r *statusRecovery) gaveUp(ctx context.Context, head statusHead, c *statusCounts, err error) {
	c.givenUp++
	r.logger.Warn("dispatch ci statuses: gave up a head's commit statuses: no later read mends its failure",
		"repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
	r.stampRead(ctx, head)
}

// carries reads the record of head under owner/name and answers whether it carries the head on
// by itself (cistore.Carriage.Carried): a record a listener's webhook marked that holds a check run
// or a suite that holds the head, whose own settlement or the listener's read requests take it on,
// or one that overflowed. A record that carries its head is stamped and counted carried. A read
// that fails is a failed read, read again after ciStatusesFailBackoff, and answers ok false.
func (r *statusRecovery) carries(ctx context.Context, writer statusRecorder, head statusHead, owner, name string, c *statusCounts) (carried, ok bool) {
	record, err := writer.ReadHead(owner, name, strconv.Itoa(head.number), head.sha)
	if err != nil {
		c.failed++
		retry := r.failedAgain(head)
		r.logger.Warn("dispatch ci statuses: did not read whether a head's CI record carries it",
			"repository", head.repo, "pr", head.number, "sha", head.sha, "retry_in", retry.String(), "error", err)
		return false, false
	}
	if !record.Carried {
		return false, true
	}
	c.carried++
	r.stampRead(ctx, head)
	return true, true
}

// stampRead marks head taken up at its commit and forgets its wait. A stamp that fails is named at
// WARN, and a later pass takes the head up again.
func (r *statusRecovery) stampRead(ctx context.Context, head statusHead) {
	delete(r.waits, head)
	if err := r.stamp(ctx, head); err != nil {
		r.logger.Warn("dispatch ci statuses: did not stamp a head it took up",
			"repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
	}
}

// stampStatusHead stamps a head on pool: its row's ci_read_sha becomes the head it was taken up
// at, only where the row still holds that head and not that stamp already, so a head an event
// moved since stays unread for the next pass.
func stampStatusHead(pool *store.Pool) func(context.Context, statusHead) error {
	return func(ctx context.Context, head statusHead) error {
		_, err := pool.Exec(ctx, `
			update pull_request_heads set ci_read_sha = $3
			where repo = $1 and number = $2 and head_sha = $3 and ci_read_sha is distinct from $3`,
			head.repo, head.number, head.sha)
		return err
	}
}

// readLater remembers a read of head that took every status it could, and when it is due again.
func (r *statusRecovery) readLater(head statusHead) {
	now := r.clock()
	wait := r.waits[head]
	wait.reads++
	wait.failures = 0
	wait.readAt, wait.dueAt = now, now.Add(ciStatusesReadBackoff.Ceiling(wait.reads))
	r.remember(head, wait)
}

// failedAgain remembers a failed read of head, and answers how long the pass waits before it
// reads the head again.
func (r *statusRecovery) failedAgain(head statusHead) time.Duration {
	now := r.clock()
	wait := r.waits[head]
	wait.failures++
	retry := ciStatusesFailBackoff.Ceiling(wait.failures)
	wait.readAt, wait.dueAt = now, now.Add(retry)
	r.remember(head, wait)
	return retry
}

func (r *statusRecovery) remember(head statusHead, wait statusWait) {
	if r.waits == nil {
		r.waits = map[statusHead]statusWait{}
	}
	r.waits[head] = wait
}

// plan is what the pass's read of the heads is told at now (statusPlan). It forgets a head
// ciStatusesForget past its due time.
func (r *statusRecovery) plan(now time.Time) statusPlan {
	plan := statusPlan{grace: ciStatusesGrace, limit: ciStatusesPerPass}
	for head, wait := range r.waits {
		switch {
		case now.Sub(wait.dueAt) > ciStatusesForget:
			delete(r.waits, head)
		case now.Before(wait.dueAt):
			plan.waiting = append(plan.waiting, head)
		default:
			plan.due = append(plan.due, head)
			plan.readAt = append(plan.readAt, wait.readAt)
		}
	}
	return plan
}

// limited reads the shared rate limits and reports whether one is in force on scopes, which ends
// the pass. A read that fails leaves the pass to GitHub's own answers.
func (r *statusRecovery) limited(ctx context.Context, c *statusCounts, scopes ...string) bool {
	if r.limits == nil {
		return false
	}
	limit, found, err := r.limits.InForce(ctx, scopes...)
	if err != nil {
		r.logger.Warn("dispatch ci statuses: did not read the shared GitHub rate limits", "scopes", scopes, "error", err)
		return false
	}
	if !found {
		return false
	}
	c.limit = &statusLimit{scope: limit.Scope, until: limit.Until}
	return true
}

// statusScopes is the shared limits a read with an installation token is held by: the App's, and
// the installation's where this client minted the token.
func statusScopes(tokenScope string) []string {
	if tokenScope == "" {
		return []string{githubapp.AppScope}
	}
	return []string{githubapp.AppScope, tokenScope}
}

// cutShort reports whether the pass's time is up, by its own bound or its caller's end, and notes
// the bound on the line.
func (r *statusRecovery) cutShort(ctx context.Context, c *statusCounts) bool {
	if ctx.Err() == nil {
		return false
	}
	c.deadline = c.deadline || errors.Is(ctx.Err(), context.DeadlineExceeded)
	return true
}

func (r *statusRecovery) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

// report writes the pass's one INFO line: the heads it took up (heads), read whole and written
// (heads_compared), the statuses it wrote (statuses_compared) and those of them new to the record
// (recovered_statuses_new), the heads whose read or write failed (failed_reads), it gave up
// (heads_given_up) or whose token holds no Commit statuses (heads_without_statuses), the GitHub
// requests it sent (github_calls), the rate limit that ended it, whether its bound ended it,
// whether it counts toward either exit of the pass's removal (clean, statusCounts.clean;
// clean_no_status, statusCounts.cleanNoStatus) and how long it took.
func (r *statusRecovery) report(c *statusCounts, calls int64, took time.Duration) {
	attrs := []any{
		"heads", c.heads,
		"heads_carried", c.carried,
		"heads_compared", c.headsCompared,
		"statuses_compared", c.statusesCompared,
		"recovered_statuses_new", c.recovered,
		"failed_reads", c.failed,
		"heads_given_up", c.givenUp,
		"heads_without_statuses", c.withoutStatuses,
		"github_calls", calls,
		"rate_limited", c.limit != nil,
	}
	if c.limit != nil {
		attrs = append(attrs, "rate_limit_scope", c.limit.scope, "rate_limit_until", c.limit.until.UTC().Format(time.RFC3339))
	}
	attrs = append(attrs, "deadline_reached", c.deadline, "clean", c.clean(), "clean_no_status", c.cleanNoStatus(), "duration", took.String())
	r.logger.Info(statusPassLine, attrs...)
}
