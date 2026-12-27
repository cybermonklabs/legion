// Command dispatch-relay-check compares the CI lane's completed PR-checks attempts with
// Dispatch's stored rows across a rollout, and with Dispatch's accepted-completion lines after
// both rollouts drain. A bounded GitHub listing can expose a completion missing from the CI
// lane. The raw copy, when available, decides whether the listener's rule relays that run.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

const (
	exitPass    = 0
	exitFail    = 1
	exitUnknown = 2
	exitSkip    = 3
	exitUsage   = 64
)

const storeMargin = time.Hour

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr, os.Getenv, nil))
}

type stringsFlag []string

func (values *stringsFlag) String() string { return strings.Join(*values, ",") }

func (values *stringsFlag) Set(value string) error {
	*values = append(*values, value)
	return nil
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, getenv func(string) string, httpClient *http.Client) int {
	flags := flag.NewFlagSet("dispatch-relay-check", flag.ContinueOnError)
	flags.SetOutput(stderr)
	settingsPath := flags.String("settings", "", "the answer of GET /api/v1/settings/delivery, saved to a file: deploy_repo, deploy_workflow_path and pr_checks_workflow_path")
	sinceText := flags.String("since", "", "start of the row comparison, RFC 3339, before the first listener pod of the new release started")
	listenerStartText := flags.String("first-listener-start", "", "start of the first listener pod of the new release, RFC 3339")
	drainText := flags.String("after-drain", "", "time both rollouts finished and both pod inventory checks passed, RFC 3339")
	window := flags.Duration("window", 24*time.Hour, "observation time after both drains")
	rowsPath := flags.String("dispatch-rows", "", "CSV export of completed PR-checks rows from Dispatch covering the full window")
	logSlack := flags.Duration("log-slack", 30*time.Minute, "how long after the window the logs must reach, for a completion handled late")
	maxLogGap := flags.Duration("max-log-gap", 15*time.Minute, "the longest silence in the logs that still counts as covered; Dispatch's reconcile logs every five minutes")
	var logPaths stringsFlag
	flags.Var(&logPaths, "logs", "Dispatch logs from both drains through the end plus slack (slog text or JSON lines, or a Cloud Logging JSON export); repeat for more files")
	clickhouseURL := flags.String("clickhouse-url", "", "the base URL of the event store's ClickHouse HTTP interface")
	clickhouseUser := flags.String("clickhouse-user", "", "a ClickHouse login granted legion_dispatch_reader, which reads events.ci_runs, events.bus and events.ci_markers; that role caps each statement at 200 MB read and 5 s, so the check reads the raw copies in events.bus one hour of writes a statement; its password is $CLICKHOUSE_PASSWORD")
	githubAPI := flags.String("github-api", "https://api.github.com", "GitHub's REST API; the token is $GITHUB_TOKEN")
	listingLead := flags.Duration("listing-lead", 24*time.Hour, "how long before the window the GitHub listing's creation range starts, for a run created before the window that completed in it")
	maxPages := flags.Int("max-pages", 10, "the most listing pages of 100 runs the check reads; GitHub answers at most 1,000 runs of a filtered listing")
	controlRun := flags.Int64("control-run", 0, "a run id whose records the check drops from what it read, to show the check reports it (the negative controls)")
	if err := flags.Parse(args); err != nil {
		return exitUsage
	}
	usage := func(format string, args ...any) int {
		_, _ = fmt.Fprintf(stderr, "dispatch-relay-check: "+format+"\n", args...)
		return exitUsage
	}
	if *settingsPath == "" {
		return usage("-settings is required")
	}
	raw, err := os.ReadFile(*settingsPath)
	if err != nil {
		return usage("read -settings: %v", err)
	}
	var settings deliverySettings
	if err := json.Unmarshal(raw, &settings); err != nil {
		return usage("read -settings: %v", err)
	}
	if settings.DeployRepo == "" || settings.PRChecksWorkflowPath == "" || settings.DeployWorkflowPath == "" {
		return usage("-settings names no deploy_repo, deploy_workflow_path or pr_checks_workflow_path: production has no delivery settings, so the gate has no repository to check")
	}
	if sameWorkflow(settings.PRChecksWorkflowPath, settings.DeployWorkflowPath) {
		_, _ = fmt.Fprintf(stdout, "dispatch-relay-check: %s names %s as both its deploy and its PR-checks workflow: the deploy workflow wins, Dispatch logs no PR-checks completion and runs no catch-up, so gate checks 3 (this check) and 4 do not apply; gate checks 1, 2 and 5 still do\nVERDICT: %s\n",
			settings.DeployRepo, settings.PRChecksWorkflowPath, verdictSkip)
		return exitSkip
	}
	since, err := time.Parse(time.RFC3339, *sinceText)
	if err != nil {
		return usage("-since: %v", err)
	}
	listenerStart, err := time.Parse(time.RFC3339, *listenerStartText)
	if err != nil {
		return usage("-first-listener-start: %v", err)
	}
	afterDrain, err := time.Parse(time.RFC3339, *drainText)
	if err != nil {
		return usage("-after-drain: %v", err)
	}
	until := afterDrain.Add(*window)
	logsUntil := until.Add(*logSlack)
	switch {
	case *window <= 0 || *maxPages <= 0 || *listingLead < 0 || *logSlack < 0 || *maxLogGap <= 0:
		return usage("-window, -max-pages and -max-log-gap must be positive, -listing-lead and -log-slack not negative")
	case !since.Before(listenerStart) || afterDrain.Before(listenerStart):
		return usage("-since must precede -first-listener-start, and -after-drain must be at or after -first-listener-start")
	case *rowsPath == "":
		return usage("-dispatch-rows is required")
	case len(logPaths) == 0:
		return usage("-logs is required")
	case *clickhouseURL == "" || *clickhouseUser == "":
		return usage("-clickhouse-url and -clickhouse-user are required")
	case time.Now().Before(logsUntil):
		return usage("the window and its log slack end at %s, which has not passed", stamp(logsUntil))
	}

	in := checkInput{settings: settings, since: since, until: until, afterDrain: afterDrain, logsUntil: logsUntil, maxLogGap: *maxLogGap}
	rows, err := os.Open(*rowsPath)
	if err != nil {
		return failedRead(stdout, fmt.Errorf("open -dispatch-rows: %w", err))
	}
	in.dispatchRows, err = readDispatchRows(rows, settings.DeployRepo)
	_ = rows.Close()
	if err != nil {
		return failedRead(stdout, err)
	}
	for _, logPath := range logPaths {
		file, err := os.Open(logPath)
		if err != nil {
			return usage("read -logs: %v", err)
		}
		err = readLogs(&in.logs, file)
		_ = file.Close()
		if err != nil {
			return usage("read -logs %s: %v", logPath, err)
		}
	}

	if httpClient == nil {
		httpClient = &http.Client{Timeout: time.Minute}
	}
	github := &githubReader{base: *githubAPI, token: getenv("GITHUB_TOKEN"), client: httpClient}
	repository, err := github.repository(ctx, settings.DeployRepo)
	if err != nil {
		in.listing.problems = append(in.listing.problems, fmt.Sprintf("read the deploy repository from GitHub: %v", err))
	} else {
		in.listing = github.completedRuns(ctx, repository, settings.PRChecksWorkflowPath, since.Add(-*listingLead), until, *maxPages)
	}

	store := telemetry.NewClient(*clickhouseURL, telemetry.Login{User: *clickhouseUser, Password: getenv("CLICKHOUSE_PASSWORD")})
	stored, earliest, latest, err := readStoredRuns(ctx, store, settings.DeployRepo, settings.PRChecksWorkflowPath, since.Add(-storeMargin), until.Add(storeMargin))
	if err != nil {
		return failedRead(stdout, err)
	}
	in.stored = stored
	if repository.FullName == "" {
		repository.FullName = settings.DeployRepo
	}
	if in.copies, err = readCopies(ctx, store, repository, stored, earliest.Add(-storeMargin), latest.Add(storeMargin)); err != nil {
		return failedRead(stdout, err)
	}
	if in.markers, err = readMarkers(ctx, store, settings.DeployRepo, since.Add(-storeMargin), until.Add(storeMargin)); err != nil {
		return failedRead(stdout, err)
	}

	result := check(in)
	printReport(stdout, in, result, github)
	if *controlRun != 0 {
		outcome := control(in, *controlRun)
		printControl(stdout, *controlRun, outcome)
		if outcome.caught {
			return exitPass
		}
		return exitFail
	}
	switch result.verdict {
	case verdictPass:
		return exitPass
	case verdictFail:
		return exitFail
	default:
		return exitUnknown
	}
}

func failedRead(stdout io.Writer, err error) int {
	_, _ = fmt.Fprintf(stdout, "UNKNOWN: %v\nVERDICT: %s\n", err, verdictUnknown)
	return exitUnknown
}

func printReport(stdout io.Writer, in checkInput, result report, github *githubReader) {
	w := func(format string, args ...any) { _, _ = fmt.Fprintf(stdout, format+"\n", args...) }
	w("dispatch-relay-check: %s, PR-checks workflow %s, window %s to %s", in.settings.DeployRepo, in.settings.PRChecksWorkflowPath, stamp(in.since), stamp(in.until))
	w("events.ci_runs: %d completed run attempts in the window, %d of them relayed by the listener's rule", result.storedRead, result.storedKept)
	w("Dispatch rows: %d exported completed attempts, %d matched the CI lane; %d CI-lane completions owed a line after both drains at %s",
		len(in.dispatchRows), result.dispatchMatched, result.postDrainKept, stamp(in.afterDrain))
	w("GitHub listing: %d requests, %d listing pages, %d completed runs in the window, %d of them relayed by the listener's rule; X-RateLimit-Remaining %s",
		github.requests, result.listingSeen, result.listedRead, result.listedKept, github.remaining)
	lines, keys := 0, 0
	for _, accepted := range in.logs.accepted {
		inWindow := 0
		for _, at := range accepted {
			if !at.Before(in.linesSince()) && !at.After(in.logsUntil) {
				inWindow++
			}
		}
		if inWindow > 0 {
			lines, keys = lines+inWindow, keys+1
		}
	}
	w("logs: %d records from %s to %s, longest silence %s; %d accepted-completion lines naming %d run attempts",
		result.linesRead, stamp(result.logsFirst), stamp(result.logsLast), result.logsMaxGap, lines, keys)
	for _, m := range result.misses {
		w("MISS %s: %s", m.key, m.reason)
	}
	for _, reason := range result.unknown {
		w("UNKNOWN: %s", reason)
	}
	w("VERDICT: %s", result.verdict)
}

func printControl(stdout io.Writer, runID int64, outcome controlResult) {
	w := func(format string, args ...any) { _, _ = fmt.Fprintf(stdout, format+"\n", args...) }
	w("CONTROL run %d, its accepted-completion lines suppressed: verdict %s, %d misses", runID, outcome.lineDropped.verdict, len(outcome.lineDropped.misses))
	w("CONTROL run %d, its raw copy, CI-lane row and lines dropped: verdict %s, %d misses", runID, outcome.bothDropped.verdict, len(outcome.bothDropped.misses))
	w("CONTROL run %d, its Dispatch row dropped: verdict %s, %d misses", runID, outcome.rowDropped.verdict, len(outcome.rowDropped.misses))
	for _, reason := range outcome.reasons {
		w("CONTROL FAILED: %s", reason)
	}
	if outcome.caught {
		w("CONTROL: CAUGHT (all controls report run %d)", runID)
		return
	}
	w("CONTROL: NOT CAUGHT")
}
