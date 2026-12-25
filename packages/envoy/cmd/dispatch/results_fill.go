package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// resultsFillCaller is the caller kind of every GitHub read the history fill makes
// (githubrate.WithCaller), which Dispatch's github_rate messages list beside every other kind.
const resultsFillCaller = "results_history_fill"

const resultsFillHold = "results-fill"

const resultsFillLabel = "results-fill"

// resultsFillPhases is the phases the fill walks: the issues a reader asks for now, then the
// issues closed in the last 30 days that hold a merged pull request. Phase 3 is the run done.
const resultsFillPhases = 2

const resultsFillRecentlyClosed = 30 * 24 * time.Hour

func resultsFill(ctx context.Context, args []string, env settingValues, out, errOut io.Writer) int {
	return runResultsFill(ctx, args, env, out, errOut, clock.Real())
}

func runResultsFill(ctx context.Context, args []string, env settingValues, out, errOut io.Writer, clk clock.Clock) int {
	flags := flag.NewFlagSet(resultsFillLabel, flag.ContinueOnError)
	flags.SetOutput(errOut)
	flags.Usage = func() {
		fmt.Fprintln(errOut, "usage: envoy-dispatch results-fill [--restart] [--hours HH-HH]")
		fmt.Fprintln(errOut, "Stores, for the issues a results read answers for, every fact its answer rests on, once.")
		fmt.Fprintln(errOut, "Opens DATABASE_URL and signs as the App DISPATCH_APP_CLIENT_ID and DISPATCH_APP_PEM_B64 name.")
		fmt.Fprintln(errOut, "A run paces itself on the results_repair share of 240 GitHub sends an hour, which the delivery")
		fmt.Fprintln(errOut, "reconcile's repair of unread facts comes before. A rerun starts at the issue the last one left.")
		flags.PrintDefaults()
	}
	restart := flags.Bool("restart", false, "start again at the first issue of the first phase, rather than at the issue the last run left")
	hours := flags.String("hours", "", "send only in these UTC hours of each day, HH-HH; every hour where it is not given")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(errOut, resultsFillLabel+": the command takes no argument")
		return 2
	}
	window, err := parseBackfillWindow(*hours)
	if err != nil {
		fmt.Fprintf(errOut, "%s: %v\n", resultsFillLabel, err)
		return 2
	}
	gitHubAPIBase := strings.TrimSpace(env.get("DISPATCH_GITHUB_API_BASE"))
	if gitHubAPIBase != "" {
		if err := gitHubAPIBaseRefusal(gitHubAPIBase); err != nil {
			fmt.Fprintf(errOut, "%s: %v\n", resultsFillLabel, err)
			return 2
		}
	}
	dataDir, err := defaultDataDir()
	if err != nil {
		fmt.Fprintf(errOut, "%s: resolve data dir: %v\n", resultsFillLabel, err)
		return 1
	}
	app, _, err := loadAppCredentials(env, dataDir)
	if err != nil {
		fmt.Fprintf(errOut, "%s: load app credentials: %v\n", resultsFillLabel, err)
		return 1
	}
	if app == nil || app.PEM == "" {
		fmt.Fprintln(errOut, resultsFillLabel+": no GitHub App private key (DISPATCH_APP_PEM_B64) to sign with")
		return 1
	}
	database, ok := openMigrated(ctx, resultsFillLabel, strings.TrimSpace(env.get("DATABASE_URL")), errOut)
	if !ok {
		return 1
	}
	defer database.Pool.Close()
	serverURL := loadServerURL(env)
	documents, ok := gatedDocumentService(database, specRootsSetting(env), text.ServerOrigins(serverURL, nil, nil),
		false, resultsFillLabel, errOut)
	if !ok {
		return 1
	}
	defer func() { _ = documents.Shutdown(context.Background()) }()
	counter := githubrate.NewCounter()
	sends := map[string]int{}
	var sendsMu sync.Mutex
	counter.SetRecorder(func(call githubrate.Call) {
		if call.Caller != resultsFillCaller {
			return
		}
		sendsMu.Lock()
		defer sendsMu.Unlock()
		sends[call.Installation]++
	})
	deps, err := api.NewDeps(api.DepsInput{
		Store: database, Docs: documents, Events: events.NewBroker(), App: app,
		GitHubAPIBase: gitHubAPIBase, GitHubRate: counter, ServerURL: serverURL, Clock: clk,
	})
	if err != nil {
		fmt.Fprintf(errOut, "%s: %v\n", resultsFillLabel, err)
		return 1
	}
	run := &resultsFillRun{
		pool: database.Pool, settler: api.NewResultsFacts(deps), clock: clk, window: window, restart: *restart,
		share: &delivery.SendAllowance{
			Pool: database.Pool, Name: delivery.ResultsRepairAllowance, PerHour: delivery.ResultsRepairSendsPerHour,
		},
		sends: func() map[string]int {
			sendsMu.Lock()
			defer sendsMu.Unlock()
			read := make(map[string]int, len(sends))
			for installation, count := range sends {
				read[installation] = count
			}
			return read
		},
		out: out, errOut: errOut,
	}
	return run.run(ctx)
}

type resultsFillRun struct {
	pool    *store.Pool
	settler delivery.ResultsSettler
	share   *delivery.SendAllowance
	clock   clock.Clock
	window  backfillWindow
	restart bool
	sends   func() map[string]int
	out     io.Writer
	errOut  io.Writer

	started    time.Time
	complete   int
	incomplete int
	resolved   int
	refused    int
	pauses     int
	failed     bool
}

// run settles every issue of each phase, from the issue the last run left where one did not
// finish, and prints a line for each and a last line of its counts.
func (r *resultsFillRun) run(ctx context.Context) int {
	ctx = githubrate.WithCaller(ctx, resultsFillCaller)
	hold, err := duty.TryHold(ctx, r.pool, resultsFillHold, uuid.New(), duty.HoldOptions{
		TTL: time.Minute, Renew: 20 * time.Second, Margin: 10 * time.Second,
	})
	if err != nil {
		fmt.Fprintf(r.errOut, "%s: take the run's hold: %v\n", resultsFillLabel, err)
		return 1
	}
	if hold == nil {
		fmt.Fprintf(r.errOut, "%s: another run holds %s; one run goes at a time\n", resultsFillLabel, resultsFillHold)
		return 1
	}
	defer func() { _ = hold.Release(context.WithoutCancel(ctx)) }()
	phase, from, err := r.cursor(ctx)
	if err != nil {
		fmt.Fprintf(r.errOut, "%s: %v\n", resultsFillLabel, err)
		return 1
	}
	settled := map[string]bool{}
	for ; phase <= resultsFillPhases; phase++ {
		keys, err := r.issuesOf(ctx, phase, from)
		if err != nil {
			fmt.Fprintf(r.errOut, "%s: %v\n", resultsFillLabel, err)
			return 1
		}
		for _, key := range keys {
			if settled[key] {
				continue
			}
			settled[key] = true
			if err := r.settleIssue(ctx, phase, key); err != nil {
				fmt.Fprintf(r.errOut, "%s: %v\n", resultsFillLabel, err)
				return 1
			}
		}
		from = ""
	}
	if err := r.finish(ctx); err != nil {
		fmt.Fprintf(r.errOut, "%s: %v\n", resultsFillLabel, err)
		return 1
	}
	if err := r.writeLastLine(ctx); err != nil {
		fmt.Fprintf(r.errOut, "%s: %v\n", resultsFillLabel, err)
		return 1
	}
	if r.failed {
		return 1
	}
	return 0
}

// settleIssue settles one issue, pausing and settling it again while the share refuses its sends:
// the facts already stored are no longer missing, so the settle resumes where it stopped. The
// cursor names the issue the run is settling before it starts, and the next issue moves it, so a
// rerun after a crash starts at the same issue.
func (r *resultsFillRun) settleIssue(ctx context.Context, phase int, key string) error {
	if err := r.markCursor(ctx, phase, key); err != nil {
		return err
	}
	for {
		if err := r.waitForWindow(ctx); err != nil {
			return err
		}
		outcome, err := r.settler.Settle(ctx, key, delivery.SettlePolicy{
			FailedBy: r.failedBy(key), Writer: "fill", Permit: r.share.PermitLast,
		}, delivery.NewReadCap(0))
		r.resolved += outcome.Resolved
		r.refused += outcome.Refused
		var spent *delivery.AllowanceSpentError
		if errors.As(err, &spent) {
			r.pauses++
			fmt.Fprintf(r.out, "%s: %s paused until %s\n", resultsFillLabel, key, spent.FreeAt.UTC().Format(time.RFC3339))
			if err := r.sleepUntil(ctx, spent.FreeAt); err != nil {
				return err
			}
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			r.failed = true
			fmt.Fprintf(r.errOut, "%s: %s: %v\n", resultsFillLabel, key, err)
		}
		switch {
		case err == nil && outcome.Complete:
			r.complete++
			fmt.Fprintf(r.out, "%s: %s complete, %d facts read\n", resultsFillLabel, key, outcome.Resolved)
		default:
			r.incomplete++
			fmt.Fprintf(r.out, "%s: %s incomplete, %d facts read, %d unread\n", resultsFillLabel, key, outcome.Resolved, outcome.Unread)
		}
		return nil
	}
}

func (r *resultsFillRun) failedBy(key string) string {
	return fmt.Sprintf("%s:%s:%s", resultsFillLabel, r.started.UTC().Format(time.RFC3339), key)
}

func (r *resultsFillRun) waitForWindow(ctx context.Context) error {
	for !r.window.open(r.clock.Now()) {
		next := r.window.next(r.clock.Now())
		fmt.Fprintf(r.out, "%s: outside the window %s, waiting until %s\n", resultsFillLabel, r.window, next.UTC().Format(time.RFC3339))
		if err := r.sleepUntil(ctx, next); err != nil {
			return err
		}
	}
	return nil
}

func (r *resultsFillRun) sleepUntil(ctx context.Context, until time.Time) error {
	if wait := until.Sub(r.clock.Now()); wait > 0 {
		return r.clock.Sleep(ctx, wait)
	}
	return nil
}

// cursor is the phase and issue the run starts at: the row the last run left where it did not
// finish and --restart was not given, and the first phase otherwise. It writes the row it answers.
func (r *resultsFillRun) cursor(ctx context.Context) (phase int, from string, err error) {
	r.started = r.clock.Now().UTC()
	if !r.restart {
		err = r.pool.QueryRow(ctx, `
			select phase, issue_key, started_at from results_fill_runs where singleton and finished_at is null
		`).Scan(&phase, &from, &r.started)
		if err == nil {
			return phase, from, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return 0, "", fmt.Errorf("read the run's cursor: %w", err)
		}
	}
	if _, err := r.pool.Exec(ctx, `
		insert into results_fill_runs (singleton, phase, issue_key, started_at, finished_at)
		values (true, 1, '', $1, null)
		on conflict (singleton) do update set phase = 1, issue_key = '', started_at = excluded.started_at, finished_at = null
	`, r.started); err != nil {
		return 0, "", fmt.Errorf("start the run: %w", err)
	}
	return 1, "", nil
}

func (r *resultsFillRun) markCursor(ctx context.Context, phase int, key string) error {
	if _, err := r.pool.Exec(ctx, `
		update results_fill_runs set phase = $1, issue_key = $2 where singleton
	`, phase, key); err != nil {
		return fmt.Errorf("mark %s as the issue the run is settling: %w", key, err)
	}
	return nil
}

func (r *resultsFillRun) finish(ctx context.Context) error {
	if _, err := r.pool.Exec(ctx, `
		update results_fill_runs set phase = 3, finished_at = $1 where singleton
	`, r.clock.Now().UTC()); err != nil {
		return fmt.Errorf("record the run finished: %w", err)
	}
	return nil
}

// issuesOf is the keys of one phase, in key order, past the issue the cursor names: phase 1 the
// issues a reader asks for now, which are the open issues and the issues that hold an explicit
// link; phase 2 the issues closed in the last 30 days that hold a merged pull request.
func (r *resultsFillRun) issuesOf(ctx context.Context, phase int, from string) ([]string, error) {
	statements := map[int]string{
		1: `
			select key from issues where closed_at is null
			union
			select distinct link.issue_key from issue_external_links link
			order by 1`,
		2: `
			select distinct issue.key from issues issue
			join pull_request_heads head on head.issue_key = issue.key and head.state = 'merged'
			where issue.closed_at is not null and issue.closed_at >= $1
			order by 1`,
	}
	statement, named := statements[phase]
	if !named {
		return nil, fmt.Errorf("the fill has no phase %d", phase)
	}
	var args []any
	if phase == 2 {
		args = append(args, r.started.Add(-resultsFillRecentlyClosed))
	}
	rows, err := r.pool.Query(ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("list the issues of phase %d: %w", phase, err)
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, fmt.Errorf("list the issues of phase %d: %w", phase, err)
		}
		if key >= from {
			keys = append(keys, key)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the issues of phase %d: %w", phase, err)
	}
	return keys, nil
}

// writeLastLine prints the run's counts: the issues it settled whole and left incomplete, the
// facts it read, the facts it left unread by reason and kind, the facts GitHub refused, the times
// it paused on the share, and its sends by installation.
func (r *resultsFillRun) writeLastLine(ctx context.Context) error {
	unread, err := r.unreadCounts(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(r.out, "%s: started %s, %d issues complete, %d incomplete, %d facts read, %d facts refused, %d pauses; unread %s; sends %s\n",
		resultsFillLabel, r.started.UTC().Format(time.RFC3339), r.complete, r.incomplete, r.resolved, r.refused, r.pauses,
		countsText(unread), countsText(r.sends()))
	return nil
}

func countsText(counts map[string]int) string {
	if len(counts) == 0 {
		return "none"
	}
	keys := make([]string, 0, len(counts))
	for key := range counts {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", key, counts[key]))
	}
	return strings.Join(parts, " ")
}

// unreadCounts is the rows this run left unread, by kind and reason, read from the five homes by
// the id the run stamps on each (failedBy).
func (r *resultsFillRun) unreadCounts(ctx context.Context) (map[string]int, error) {
	prefix := fmt.Sprintf("%s:%s:%%", resultsFillLabel, r.started.UTC().Format(time.RFC3339))
	rows, err := r.pool.Query(ctx, `
		select kind, unread_reason, count(*) from (
			select 'default_branch' as kind, unread_reason, failed_by from repository_default_branches where unread_reason is not null
			union all
			select 'commit_pulls', unread_reason, failed_by from commit_pull_coverage where unread_reason is not null
			union all
			select 'on_branch', unread_reason, failed_by from branch_commit_reads where unread_reason is not null
			union all
			select 'holds', unread_reason, failed_by from commit_holds_unread
			union all
			select 'pull_request', unread_reason, failed_by from pull_request_merge_unread
		) unread
		where failed_by like $1
		group by kind, unread_reason
	`, prefix)
	if err != nil {
		return nil, fmt.Errorf("count the facts the run left unread: %w", err)
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var kind, reason string
		var count int
		if err := rows.Scan(&kind, &reason, &count); err != nil {
			return nil, fmt.Errorf("count the facts the run left unread: %w", err)
		}
		counts[kind+"/"+reason] = count
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("count the facts the run left unread: %w", err)
	}
	return counts, nil
}
