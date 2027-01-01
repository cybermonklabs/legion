package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const rehearsalDescription = `Checks rehearsal (1) of R17 in a proof repository (c-rehearsal-proof) from the bot's journal, GitHub and the bot's log.
Evidence: Dispatch's merge-bot staging (by start day, from the day before the window, and by end
day), journal and groups routes and the comments on the members' issues; GitHub's pull requests,
their issue events and comments, commits, trees, comparisons and Actions runs and jobs; the bot's
log (Cloud Logging); and the pages: Cloud Monitoring's alert policies and alerts, and its log of
failed notification deliveries.
Each step prints FAIL or UNKNOWN lines that start with its name:
  land        one group merged whole in land mode, each member of the group from its staging
  tree        after each merge in the window, main's tree is the tree of the member's staging commit, and
              the merge is on main; a file main and the staging both changed, a file both removed while
              each added others (two renames), a path that is a file on one side and a directory on the
              other, and a path one side added in a directory the other removed whole read UNKNOWN
  planted     the member whose staging commit adds fail-on-test-branch at the root left with its reason
              in one comment of the bot's on its Dispatch issue, and the others ran again at their heads
              and merged after their run at its staging commit passed; a comment on the pull request
              reads UNKNOWN, as no merge bot code writes one
  second-run  the failed job ran once more at the same staging commit and its rerun ended before the split;
              the bot's record of both runs is t-second-run's, so that part reads UNKNOWN
  merge-405   a merge call refused with 405 was made once more, 1 minute or more later, and merged, and
              the bot made no third call
  silent      the member whose read GitHub left unanswered left after 10 minutes with the layers above it,
              with a WARN line for which Cloud Monitoring opened an alert of the production policy from
              the line's pod, and the others merged from the same staging after it left
  restart     the bot restarted during a landing: each process that ran the merge window when the
              landing began stopped, and a process that started after it started the merge bot for the
              repository and held the merge window's lease after the next merge; no member had a merge
              call after it merged, no member merged twice, and each member that remained then merged
              once, at its tested head
A step that lacks its part of the rehearsal reads UNKNOWN where the journal or the bot's log names a
staging in the window that Dispatch's staging routes do not list.
Four facts read UNKNOWN in a good rehearsal, as the check text does not name their source:
t-second-run's record of the runs; GitHub's unknown answer before the 405, and how long GitHub left
the silent member unanswered while it answered the others (the fault proxy's log); and whether a
page reached Slack past the channel's Pub/Sub topic (the alert sink's log).
A live run reads what the steps ask for until they ask for nothing new: --record writes each read,
answer or error, and --from-file judges that record again; --repo, where given with --from-file,
must name the record's repository. A live run needs DISPATCH_URL and DISPATCH_TOKEN, GH_TOKEN, and a
Google token for the logs, the alert policies and the alerts.
Build the command and run the binary: "go run" does not pass on its exit status 3.`

// rehearsalRounds bounds the live reads: each round reads the keys the steps asked for and did not
// find, and a staging chain takes one round for each commit it walks.
const rehearsalRounds = 64

// googlePageLimit bounds a Cloud Logging or Cloud Monitoring list walk.
const googlePageLimit = 1000

// dispatchCommentPages bounds the walk of one issue's comments, 200 to a page.
const dispatchCommentPages = 100

// rehearsalWindowLimit bounds the window, so a live run reads a bounded number of Dispatch days.
const rehearsalWindowLimit = 7 * 24 * time.Hour

// A rehearsal record holds each read the check made, keyed as the rehearsalKey functions name it:
// the answer as the source gave it, or the error that stopped the read. A key the check needs that
// the record lacks reads UNKNOWN.
type rehearsalRecord struct {
	closedObject
	Note  string                   `json:"note,omitempty"`
	Repo  string                   `json:"repo"`
	Since time.Time                `json:"since"`
	Until time.Time                `json:"until"`
	Log   rehearsalLogSource       `json:"log"`
	Reads map[string]rehearsalRead `json:"reads"`
}

// rehearsalLogSource names the bot's log: its Google Cloud project, and the cluster, namespace and
// container of the Dispatch process whose lines count.
type rehearsalLogSource struct {
	closedObject
	Project   string `json:"project"`
	Cluster   string `json:"cluster"`
	Namespace string `json:"namespace"`
	Container string `json:"container"`
}

type rehearsalRead struct {
	closedObject
	Answer json.RawMessage `json:"answer,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// rehearsalFile is a record as --record writes it: a live run that stopped adds read_error.
type rehearsalFile struct {
	rehearsalRecord
	ReadError string `json:"read_error,omitempty"`
}

func rehearsalCommand() subcommand {
	command := newSubcommand("rehearsal", rehearsalDescription, collectRehearsal, checkRehearsal)
	command.flags = func(fs *flag.FlagSet, o *options) {
		fs.StringVar(&o.since, "since", "", "the start of the rehearsal, RFC 3339")
		fs.StringVar(&o.until, "until", "", "its end, RFC 3339, after --since")
		fs.StringVar(&o.googleTokenCommand, "google-token-command", "gcloud auth print-access-token", "a shell command that prints a Google access token for the log, alert policy, alert and delivery reads")
		fs.StringVar(&o.loggingAPI, "logging-api", "https://logging.googleapis.com", "Cloud Logging API base URL")
		fs.StringVar(&o.monitoringAPI, "monitoring-api", "https://monitoring.googleapis.com", "Cloud Monitoring API base URL")
		fs.StringVar(&o.logProject, "log-project", "theorem-agent-infra", "the Google Cloud project that holds the bot's log, its alert policies and their alerts")
		fs.StringVar(&o.logCluster, "log-cluster", "dispatch", "the cluster of the bot's Dispatch container")
		fs.StringVar(&o.logNamespace, "log-namespace", "dispatch", "the namespace of the bot's Dispatch container")
		fs.StringVar(&o.logContainer, "log-container", "envoy-dispatch", "the bot's Dispatch container, whose lines the log read keeps")
	}
	command.args = func(o *options) error {
		if o.fromFile != "" {
			if o.since != "" || o.until != "" {
				return errors.New("--since and --until name a live run's window: a record holds its own")
			}
			return nil
		}
		if strings.EqualFold(o.repo, productionRepo) {
			return fmt.Errorf("--repo names %s, the production repository: name the proof repository of the rehearsal", productionRepo)
		}
		if o.logProject == "" || o.logCluster == "" || o.logNamespace == "" || o.logContainer == "" {
			return errors.New("--log-project, --log-cluster, --log-namespace and --log-container must name the bot's log")
		}
		_, _, err := rehearsalWindow(o.since, o.until)
		return err
	}
	command.decodeReplay = func(b []byte, data any) (string, error) {
		file, g := decodeStrict[rehearsalFile]("the rehearsal record", b, true)
		if len(g) > 0 {
			return "", gapError(g)
		}
		*data.(*rehearsalRecord) = file.rehearsalRecord
		return file.ReadError, nil
	}
	return failingFirst(command)
}

func rehearsalWindow(since, until string) (time.Time, time.Time, error) {
	start, err := time.Parse(time.RFC3339, since)
	if err != nil {
		return time.Time{}, time.Time{}, errors.New("--since must be an RFC 3339 time")
	}
	end, err := time.Parse(time.RFC3339, until)
	if err != nil {
		return time.Time{}, time.Time{}, errors.New("--until must be an RFC 3339 time")
	}
	if !end.After(start) {
		return time.Time{}, time.Time{}, errors.New("--until must be after --since")
	}
	if end.Sub(start) > rehearsalWindowLimit {
		return time.Time{}, time.Time{}, fmt.Errorf("the window from --since to --until is longer than %s", rehearsalWindowLimit)
	}
	return start.UTC(), end.UTC(), nil
}

// collectRehearsal reads what the steps ask for. The steps are the one list of what to read: each
// round judges the record so far and reads each key a step asked for that the record lacks, until
// no step asks for a new key.
func collectRehearsal(ctx context.Context, c *apiClient, o options, r *rehearsalRecord) error {
	since, until, err := rehearsalWindow(o.since, o.until)
	if err != nil {
		return err
	}
	*r = rehearsalRecord{Repo: o.repo, Since: since, Until: until, Reads: map[string]rehearsalRead{},
		Log: rehearsalLogSource{Project: o.logProject, Cluster: o.logCluster, Namespace: o.logNamespace, Container: o.logContainer}}
	g := &googleClient{http: c.http, tokenCommand: o.googleTokenCommand, logging: strings.TrimRight(o.loggingAPI, "/"),
		monitoring: strings.TrimRight(o.monitoringAPI, "/"), project: o.logProject}
	for round := 0; ; round++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		_, wanted := judgeRehearsal(r)
		if len(wanted) == 0 {
			return nil
		}
		if round == rehearsalRounds {
			return fmt.Errorf("the steps still ask for %d reads after %d rounds, the first %s", len(wanted), rehearsalRounds, wanted[0])
		}
		for _, key := range wanted {
			answer, err := readRehearsalKey(ctx, c, g, r, key)
			if err != nil {
				r.Reads[key] = rehearsalRead{Error: err.Error()}
				continue
			}
			r.Reads[key] = rehearsalRead{Answer: answer}
		}
	}
}

// Read keys. Each names one read, and readRehearsalKey maps it to its request.
func rehearsalDispatchKey(route, day string) string    { return "dispatch " + route + " " + day }
func rehearsalDispatchCommentsKey(issue string) string { return "dispatch comments " + issue }
func rehearsalPullKey(n int) string                    { return fmt.Sprintf("github pull %d", n) }
func rehearsalIssueEventsKey(n int) string             { return fmt.Sprintf("github issue %d events", n) }
func rehearsalIssueCommentsKey(n int) string           { return fmt.Sprintf("github issue %d comments", n) }
func rehearsalCommitKey(sha string) string             { return "github commit " + sha }
func rehearsalTreeKey(sha string) string               { return "github tree " + sha }
func rehearsalCompareKey(commit, branch string) string {
	return "github compare " + commit + "..." + branch
}
func rehearsalRunKey(id int64) string { return fmt.Sprintf("github run %d", id) }
func rehearsalAttemptKey(id int64, attempt int) string {
	return fmt.Sprintf("github run %d attempt %d", id, attempt)
}
func rehearsalJobsKey(id int64, attempt int) string {
	return fmt.Sprintf("github run %d attempt %d jobs", id, attempt)
}

const (
	rehearsalRepoKey       = "github repo"
	rehearsalLogKey        = "log"
	rehearsalPoliciesKey   = "alert policies"
	rehearsalAlertsKey     = "alerts"
	rehearsalDeliveriesKey = "notification events"
)

// rehearsalStagingEnded names, in a read key, Dispatch's staging route by the day each staging
// ended (by=ended), where the staging key lists them by the day each started.
const rehearsalStagingEnded = "staging-ended"

var (
	rehearsalDispatchKeys = regexp.MustCompile(`^dispatch (groups|staging|staging-ended|journal) (\d{4}-\d{2}-\d{2})$`)
	rehearsalCommentsKeys = regexp.MustCompile(`^dispatch comments ([A-Za-z][A-Za-z0-9]*-\d+)$`)
)

// A GitHub route: the read a key names. A list route walks GitHub's pages; a trimmed route keeps
// only the fields the steps read, so a large answer does not fill the record.
type rehearsalGitHubRoute struct {
	key     *regexp.Regexp
	path    string
	list    bool
	listKey string
	trim    func(path string, b []byte) (json.RawMessage, error)
}

var rehearsalGitHubRoutes = []rehearsalGitHubRoute{
	{key: regexp.MustCompile(`^github repo$`), path: "/repos/%s"},
	{key: regexp.MustCompile(`^github pull (\d+)$`), path: "/repos/%s/pulls/%s"},
	{key: regexp.MustCompile(`^github issue (\d+) events$`), path: "/repos/%s/issues/%s/events", list: true},
	{key: regexp.MustCompile(`^github issue (\d+) comments$`), path: "/repos/%s/issues/%s/comments", list: true},
	{key: regexp.MustCompile(`^github commit ([0-9a-f]{40,64})$`), path: "/repos/%s/git/commits/%s"},
	{key: regexp.MustCompile(`^github tree ([0-9a-f]{40,64})$`), path: "/repos/%s/git/trees/%s?recursive=1", trim: treeEntries},
	{key: regexp.MustCompile(`^github compare ([0-9a-f]{40,64})\.\.\.([A-Za-z0-9._/-]+)$`), path: "/repos/%s/compare/%s...%s", trim: compareStatus},
	{key: regexp.MustCompile(`^github run (\d+)$`), path: "/repos/%s/actions/runs/%s"},
	{key: regexp.MustCompile(`^github run (\d+) attempt (\d+)$`), path: "/repos/%s/actions/runs/%s/attempts/%s"},
	{key: regexp.MustCompile(`^github run (\d+) attempt (\d+) jobs$`), path: "/repos/%s/actions/runs/%s/attempts/%s/jobs", list: true, listKey: "jobs"},
}

func readRehearsalKey(ctx context.Context, c *apiClient, g *googleClient, r *rehearsalRecord, key string) (json.RawMessage, error) {
	switch key {
	case rehearsalLogKey:
		return g.logEntries(ctx, rehearsalLogFilter(r.Log, r.Since, r.Until))
	case rehearsalPoliciesKey:
		return g.alertPolicies(ctx)
	case rehearsalAlertsKey:
		asked := time.Now().UTC()
		answer, err := g.alerts(ctx, r.Since.Add(-(landingWaitLimit + landingWaitSlack)), r.Until.Add(pageWait))
		return alertsReadAt(answer, err, asked)
	case rehearsalDeliveriesKey:
		return g.logEntries(ctx, rehearsalDeliveriesFilter(r.Log.Project, r.Since.Add(-(landingWaitLimit+landingWaitSlack)), r.Until.Add(deliveryLogWait)))
	}
	if m := rehearsalDispatchKeys.FindStringSubmatch(key); m != nil {
		query := url.Values{"repo": {r.Repo}, "day": {m[2]}}
		route := m[1]
		if route == rehearsalStagingEnded {
			route = "staging"
			query.Set("by", "ended")
		}
		return c.dispatchRaw(ctx, "merge-bot/"+route, query)
	}
	if m := rehearsalCommentsKeys.FindStringSubmatch(key); m != nil {
		return readDispatchComments(ctx, c, m[1])
	}
	for _, route := range rehearsalGitHubRoutes {
		m := route.key.FindStringSubmatch(key)
		if m == nil {
			continue
		}
		args := []any{r.Repo}
		for _, part := range m[1:] {
			args = append(args, part)
		}
		path := fmt.Sprintf(route.path, args...)
		if route.list {
			read, err := c.readListPages(ctx, listRead{source: path, key: route.listKey}, path)
			if err != nil {
				return nil, err
			}
			return json.Marshal(read)
		}
		b, _, err := c.request(ctx, http.MethodGet, path, nil)
		if err != nil {
			return nil, err
		}
		if !json.Valid(b) {
			return nil, fmt.Errorf("GitHub %s: invalid JSON", path)
		}
		if route.trim != nil {
			return route.trim(path, b)
		}
		return b, nil
	}
	return nil, fmt.Errorf("no read answers the key %q", key)
}

// keepFields keeps the named fields of a JSON object, each as GitHub gave it.
func keepFields(path string, b []byte, fields ...string) (map[string]json.RawMessage, error) {
	var answer map[string]json.RawMessage
	if err := json.Unmarshal(b, &answer); err != nil || answer == nil {
		return nil, fmt.Errorf("GitHub %s: not a JSON object", path)
	}
	kept := map[string]json.RawMessage{}
	for _, field := range fields {
		if value, ok := answer[field]; ok {
			kept[field] = value
		}
	}
	return kept, nil
}

// compareStatus keeps a comparison's status and counts: its commits and files are not read.
func compareStatus(path string, b []byte) (json.RawMessage, error) {
	kept, err := keepFields(path, b, "status", "ahead_by", "behind_by")
	if err != nil {
		return nil, err
	}
	return json.Marshal(kept)
}

// treeEntries keeps a recursive tree's SHA, whether GitHub truncated it, and each entry's path,
// mode, type and object.
func treeEntries(path string, b []byte) (json.RawMessage, error) {
	kept, err := keepFields(path, b, "sha", "truncated", "tree")
	if err != nil {
		return nil, err
	}
	var entries []map[string]json.RawMessage
	if err := json.Unmarshal(kept["tree"], &entries); err != nil || entries == nil {
		return json.Marshal(kept)
	}
	rows := make([]map[string]json.RawMessage, 0, len(entries))
	for _, entry := range entries {
		row := map[string]json.RawMessage{}
		for _, field := range []string{"path", "mode", "type", "sha"} {
			if value, ok := entry[field]; ok {
				row[field] = value
			}
		}
		rows = append(rows, row)
	}
	out := map[string]any{"tree": rows}
	for _, field := range []string{"sha", "truncated"} {
		if value, ok := kept[field]; ok {
			out[field] = value
		}
	}
	return json.Marshal(out)
}

// readDispatchComments reads all of an issue's comments, 200 to a page, and keeps them as one page:
// every item, and the total Dispatch gave. Each page must answer for the offset asked, and no
// comment may come on two pages, so the pages are one list.
func readDispatchComments(ctx context.Context, c *apiClient, issue string) (json.RawMessage, error) {
	source := "Dispatch issues/" + issue + "/comments"
	items := []json.RawMessage{}
	ids := map[string]bool{}
	total := -1
	for page := 0; ; page++ {
		if page == dispatchCommentPages {
			return nil, fmt.Errorf("%s: more than %d pages", source, dispatchCommentPages)
		}
		offset := len(items)
		raw, err := c.dispatchRaw(ctx, "issues/"+url.PathEscape(issue)+"/comments", url.Values{"limit": {"200"}, "offset": {strconv.Itoa(offset)}})
		if err != nil {
			return nil, err
		}
		var answer struct {
			Items  []json.RawMessage `json:"items"`
			Total  *int              `json:"total"`
			Offset *int              `json:"offset"`
		}
		if err := json.Unmarshal(raw, &answer); err != nil || answer.Total == nil {
			return nil, fmt.Errorf("%s: the page holds no total", source)
		}
		if answer.Offset == nil || *answer.Offset != offset {
			answered := "none"
			if answer.Offset != nil {
				answered = strconv.Itoa(*answer.Offset)
			}
			return nil, fmt.Errorf("%s: the page asked at offset %d answers for offset %s", source, offset, answered)
		}
		if total >= 0 && *answer.Total != total {
			return nil, fmt.Errorf("%s: the total changed from %d to %d while the list was read", source, total, *answer.Total)
		}
		total = *answer.Total
		for i, item := range answer.Items {
			var comment struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(item, &comment) != nil || comment.ID == "" {
				return nil, fmt.Errorf("%s: the comment at offset %d names no id", source, offset+i)
			}
			if ids[comment.ID] {
				return nil, fmt.Errorf("%s: the pages hold comment %s twice", source, comment.ID)
			}
			ids[comment.ID] = true
		}
		items = append(items, answer.Items...)
		if len(items) >= total {
			break
		}
		if len(answer.Items) == 0 {
			return nil, fmt.Errorf("%s: an empty page at offset %d, before the total of %d", source, len(items), total)
		}
	}
	return json.Marshal(map[string]any{"items": items, "total": total, "limit": 200, "offset": 0})
}

// The bot's log lines the steps read: the start of a Dispatch process, the start of its merge
// window with the merge bot (which a start logs once the bot's writer is open), the end of each of
// the merge window's passes, which the landing runs in, and a process's shutdown; the two lines that
// page; and a member's departure from its landing.
const (
	rehearsalStarting     = "dispatch: starting"
	rehearsalWindowOn     = "dispatch: merge window on"
	rehearsalShuttingDown = "dispatch: shutting down"
	rehearsalStandstill   = "dispatch: merge bot: landing stands still"
	rehearsalUntested     = "dispatch: merge bot: a merge gave an untested tree"
	rehearsalLeaves       = "dispatch: merge bot: a member leaves its landing"
)

// rehearsalWindowLease is the lease of the merge window's passes, and rehearsalPassLines are the
// lines that end each pass a process tries: each of the merge window's passes logs one of them. A
// process held the lease for each pass but one it skipped.
const (
	rehearsalWindowLease = "merge-window"
	rehearsalPassSkipped = "dispatch duty: leased pass skipped"
)

var rehearsalPassLines = []string{
	"dispatch duty: leased pass ran",
	rehearsalPassSkipped,
	"dispatch duty: leased pass cut short by shutdown; its period is left unserved",
	"dispatch duty: leased pass ended by a later holder of its lease; its period is left unserved",
}

// deliveryLogWait is how long after the window the read of Cloud Monitoring's failed deliveries
// reaches: a notification that fails is logged after its alert opens, and its retries later.
const deliveryLogWait = time.Hour

// rehearsalLogFilter selects the bot's lines in the window from its Dispatch container, in its JSON
// form and in slog's text form: the pass lines only of the merge window's lease.
func rehearsalLogFilter(source rehearsalLogSource, since, until time.Time) string {
	var messages []string
	for _, message := range []string{rehearsalStarting, rehearsalWindowOn, rehearsalShuttingDown, rehearsalStandstill, rehearsalUntested, rehearsalLeaves} {
		messages = append(messages, fmt.Sprintf("jsonPayload.message=%q", message), fmt.Sprintf("textPayload:%q", `msg="`+message+`"`))
	}
	for _, message := range rehearsalPassLines {
		messages = append(messages, fmt.Sprintf("(jsonPayload.message=%q AND jsonPayload.lease=%q)", message, rehearsalWindowLease),
			fmt.Sprintf("(textPayload:%q AND textPayload:%q)", `msg="`+message+`"`, "lease="+rehearsalWindowLease))
	}
	return fmt.Sprintf(`resource.type="k8s_container" AND resource.labels.project_id=%q AND resource.labels.cluster_name=%q AND `+
		`resource.labels.namespace_name=%q AND resource.labels.container_name=%q AND timestamp>=%q AND timestamp<=%q AND (%s)`,
		source.Project, source.Cluster, source.Namespace, source.Container, since.UTC().Format(time.RFC3339Nano), until.UTC().Format(time.RFC3339Nano),
		strings.Join(messages, " OR "))
}

// alertsReadAt adds to the alerts read the time the check asked for them: an alert may still open
// for a line until pageWait after it, so an absence counts only in a read asked after that.
func alertsReadAt(answer json.RawMessage, err error, asked time.Time) (json.RawMessage, error) {
	if err != nil {
		return nil, err
	}
	var alerts map[string]json.RawMessage
	if err := json.Unmarshal(answer, &alerts); err != nil || alerts == nil {
		return nil, fmt.Errorf("%s: the answer is no JSON object", rehearsalAlertsKey)
	}
	alerts["read_at"], _ = json.Marshal(asked)
	return json.Marshal(alerts)
}

// googleClient reads Cloud Logging and Cloud Monitoring with a token from tokenCommand.
type googleClient struct {
	http                                       *http.Client
	tokenCommand, logging, monitoring, project string
	token                                      string
	tokenErr                                   error
	tokenRead                                  bool
}

func (g *googleClient) bearer(ctx context.Context) (string, error) {
	if !g.tokenRead {
		g.tokenRead = true
		out, err := exec.CommandContext(ctx, "sh", "-c", g.tokenCommand).Output()
		g.token = strings.TrimSpace(string(out))
		switch {
		case err != nil:
			g.tokenErr = fmt.Errorf("--google-token-command %q: %v", g.tokenCommand, err)
		case g.token == "":
			g.tokenErr = fmt.Errorf("--google-token-command %q printed no token", g.tokenCommand)
		}
	}
	return g.token, g.tokenErr
}

func (g *googleClient) call(ctx context.Context, name, method, target string, body any) ([]byte, error) {
	token, err := g.bearer(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return nil, fmt.Errorf("%s: the URL is invalid", name)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: request failed", name)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %d", name, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, inputLimit+1))
	if err != nil || len(b) > inputLimit {
		return nil, fmt.Errorf("%s: response unreadable or exceeds %d bytes", name, inputLimit)
	}
	return b, nil
}

// googlePages walks a Google list: each page's list key and nextPageToken. An empty page may still
// name a next page, as Cloud Logging's does while it searches a long range; a page may omit the
// list key for no rows, and a list key that holds null is no list. Cloud Monitoring's pages name
// totalSize, which its API documents as an estimate that may change from page to page: a list whose
// pages hold fewer rows than a page estimated may be partial, and an absence read from it would be
// no evidence, so it is refused. More rows than the estimate is a whole list by its page tokens.
func googlePages(name, key string, page func(token string) ([]byte, error)) (json.RawMessage, error) {
	rows := []json.RawMessage{}
	seen := map[string]bool{}
	token := ""
	estimate := 0
	for n := 1; ; n++ {
		b, err := page(token)
		if err != nil {
			return nil, err
		}
		var answer map[string]json.RawMessage
		if err := json.Unmarshal(b, &answer); err != nil || answer == nil {
			return nil, fmt.Errorf("%s: invalid JSON", name)
		}
		if raw, listed := answer[key]; listed {
			var more []json.RawMessage
			if err := json.Unmarshal(raw, &more); err != nil || more == nil {
				return nil, fmt.Errorf("%s: %s is not a list", name, key)
			}
			rows = append(rows, more...)
		}
		if raw, named := answer["totalSize"]; named {
			var size int
			if err := json.Unmarshal(raw, &size); err != nil || size < 0 {
				return nil, fmt.Errorf("%s: totalSize is %s, not a count of rows", name, raw)
			}
			estimate = max(estimate, size)
		}
		var next string
		if raw, named := answer["nextPageToken"]; named {
			if err := json.Unmarshal(raw, &next); err != nil {
				return nil, fmt.Errorf("%s: nextPageToken is not a string", name)
			}
		}
		if next == "" {
			if len(rows) < estimate {
				return nil, fmt.Errorf("%s: a page estimates %d rows, and the pages hold %d, so the list may be partial", name, estimate, len(rows))
			}
			return json.Marshal(map[string][]json.RawMessage{key: rows})
		}
		if seen[next] {
			return nil, fmt.Errorf("%s: the list repeats a page token", name)
		}
		if n >= googlePageLimit {
			return nil, fmt.Errorf("%s: the list claims more than %d pages", name, googlePageLimit)
		}
		seen[next] = true
		token = next
	}
}

func (g *googleClient) logEntries(ctx context.Context, filter string) (json.RawMessage, error) {
	const name = "Cloud Logging entries:list"
	return googlePages(name, "entries", func(token string) ([]byte, error) {
		body := map[string]any{"resourceNames": []string{"projects/" + g.project}, "filter": filter, "orderBy": "timestamp asc", "pageSize": 1000}
		if token != "" {
			body["pageToken"] = token
		}
		return g.call(ctx, name, http.MethodPost, g.logging+"/v2/entries:list", body)
	})
}

// rehearsalDeliveriesFilter selects Cloud Monitoring's log of notification deliveries in a project,
// which holds a line for each delivery that failed and none for one that succeeded.
func rehearsalDeliveriesFilter(project string, since, until time.Time) string {
	return fmt.Sprintf(`logName=%q AND timestamp>=%q AND timestamp<=%q`, "projects/"+project+"/logs/monitoring.googleapis.com%2Fnotification_channel_events",
		since.UTC().Format(time.RFC3339Nano), until.UTC().Format(time.RFC3339Nano))
}

func (g *googleClient) monitoringList(ctx context.Context, name, resource, key, filter string) (json.RawMessage, error) {
	return googlePages(name, key, func(token string) ([]byte, error) {
		query := url.Values{"pageSize": {"1000"}}
		if filter != "" {
			query.Set("filter", filter)
		}
		if token != "" {
			query.Set("pageToken", token)
		}
		return g.call(ctx, name, http.MethodGet, g.monitoring+"/v3/projects/"+url.PathEscape(g.project)+"/"+resource+"?"+query.Encode(), nil)
	})
}

func (g *googleClient) alertPolicies(ctx context.Context) (json.RawMessage, error) {
	return g.monitoringList(ctx, "Cloud Monitoring alertPolicies.list", "alertPolicies", "alertPolicies", "")
}

// alerts lists the alerts Cloud Monitoring opened from since to until: each with its policy, the
// resource of the line that opened it, and the labels its policy extracted from that line.
func (g *googleClient) alerts(ctx context.Context, since, until time.Time) (json.RawMessage, error) {
	filter := fmt.Sprintf(`open_time >= %q AND open_time <= %q`, since.UTC().Format(time.RFC3339Nano), until.UTC().Format(time.RFC3339Nano))
	return g.monitoringList(ctx, "Cloud Monitoring alerts.list", "alerts", "alerts", filter)
}

// gapError names the first gap of a strict decode, and how many more there are.
func gapError(g gaps) error {
	x := g[0]
	more := ""
	if len(g) > 1 {
		more = fmt.Sprintf(" (and %d more gaps)", len(g)-1)
	}
	if x.path == "" {
		return fmt.Errorf("%s %s%s", x.source, x.reason, more)
	}
	return fmt.Errorf("%s: %s %s%s", x.source, x.path, x.reason, more)
}

// rehearsalDays lists the UTC days from since to until, the days Dispatch's merge-bot routes serve.
func rehearsalDays(since, until time.Time) []string {
	var days []string
	for day := since.UTC().Truncate(24 * time.Hour); !day.After(until.UTC()); day = day.AddDate(0, 0, 1) {
		days = append(days, day.Format(time.DateOnly))
	}
	return slices.Compact(days)
}
