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
  land        one group merged whole in land mode, each member of the group from its staging by a call of
              the bot's, after the staging's run passed at the staging's commit (its jobs ended before
              the first merge); a member whose only receipt is a found_done row, which found the merge
              done and made no call, reads UNKNOWN
  tree        after each merge in the window, main's tree is the tree of the member's staging commit, and
              the merge is on main; a file main and the staging both changed, a file both removed while
              each added others (two renames), a path that is a file on one side and a directory on the
              other, and a path one side added in a directory the other removed whole read UNKNOWN; so
              does a path that the merge holds as the staging tested it, where main did not hold it and
              the staging did not change it below the member (the member's own head may hold it); the
              step judges each merge whose staging and journal rows it read, where other reads failed
  planted     the member whose staging commit adds fail-on-test-branch at the root left with its reason
              in one comment of the bot's on its Dispatch issue (the issue its staging names for it, and
              a comment on another issue FAIL), in the bot's words for the reason its
              staging records (the words of another reason FAIL, and words the bot writes for no reason
              read UNKNOWN), and the others ran again at their heads
              and merged after their run at its staging commit passed, where a found_done row reads
              UNKNOWN; a comment in the window on the pull request that tells the departure with a reason
              reads UNKNOWN, as no merge bot code writes one
  second-run  the failed job ran once more at the same staging commit and its rerun ended before the split,
              and no later attempt of the run started before the split; GitHub gives whole seconds, so a
              time in the second of the split reads UNKNOWN; where Dispatch lists no half of the group,
              the failed staging's end bounds the split for attempt 2; each attempt read is judged where
              others are unread; the bot's record of both runs is t-second-run's, so that part reads UNKNOWN
  merge-405   a merge call refused with 405 was made once more, 1 minute or more later, and merged, and
              the bot made no third call; a call is in the window where its status post is, and a call
              posted in the window and answered after it reads UNKNOWN; a refused call whose row names no
              refusal time was answered by its failure post, and one that names neither reads UNKNOWN;
              where a journal day of the staging is unread, only a third call is judged
  silent      the member whose read GitHub left unanswered left after 10 minutes with the layers above it,
              with a WARN line for which Cloud Monitoring opened an alert of the production policy from
              the line's pod in 5 minutes, and the others merged from the same staging after it left, where
              a found_done row reads UNKNOWN; an alert later than 5 minutes after the line, up to the
              read, one that does not name the bot's container, the line's pod, the repository and the
              resource type, and an alert of the policy that was open at the line (Cloud Monitoring can
              notify again for it) read UNKNOWN; so does an alert that names the repository from a policy
              whose condition does not match the line now (it can have changed)
  restart     the bot restarted during a landing: each process that ran the merge window when the
              landing began stopped, and a process that started after it logged the merge window on for
              the repository by the journal's first merge intent of a member that remained; a process
              whose lines carry a pod label app other than --log-app (an API pod's) is not the bot's, and
              one whose lines carry no app is; a process runs the merge window only after it logs the
              merge window on, so one that started before the landing began and logged that line after
              it began counts as started after it, and one whose start the log holds and that never
              logged the line for the repository ran no landing; each try of a worker at the merge
              window's lease logs a line when it ends, a failed try too, but a try that finds the
              process's own pass running, a long pass, and a process killed before it logs can leave a
              process with no line; a rollout replaces each pod, so where more pods start during the
              landing (up to the window's end, where a process stopped) than the log shows pods that ran
              when it began, a pod may be missing from the log, and the restart reads UNKNOWN; so does a
              landing where a process stopped and the log shows fewer pods that ran when it began than
              --log-replicas gives (a pod with no line in the window is not in the log), or a record
              that holds no such count; a process
              that ran when the landing began and logged after
              the staging ended, with no line that it stopped, shows no restart; an intent written before
              one of those processes could last write the journal (its last line, and 30 seconds after its
              shutdown line, as a merge unit it began before then runs on), or a process whose start the
              log does not hold and whose first line is after the landing began, reads UNKNOWN, as does a
              process that may have run the landing and whose stop the log does not show, where no other
              staging shows the restart; a staging whose journal days are all read is judged where other
              reads failed; in each staging where a process stopped or may have, also where the stagings
              or the journal are partly unread, no member merged twice or had a merge call
              after it merged (a call comes after its journal row's status post; GitHub gives merge times
              in whole seconds, so a post or a refusal in the second of the merge, a post before the merge
              that GitHub refused after it, and a row GitHub did not answer read UNKNOWN); and each member
              that remained then merged once, at its tested head, where a found_done row, which found the
              merge done and made no call, reads UNKNOWN
A step that lacks its part of the rehearsal reads UNKNOWN where the journal or the bot's log names a
staging in the window that Dispatch's staging routes do not list. A journal row that two days give
differently, or a staging that two of its lists give differently (two start days, two end days, or
its start day and its end day), is left out, and the steps read UNKNOWN for it. A staging's receipts
and calls are judged where the journal of each day from its start to its end was read and no journal
row of the staging is left out; a staging that started before the window's first day reads UNKNOWN,
as the check does not read the journal of that day. GitHub gives merge times in whole seconds: a
merge in the second where the window starts or ends reads UNKNOWN. The repository is read without
case, as GitHub and Dispatch read it.
Four facts read UNKNOWN in a good rehearsal, as the check text does not name their source:
t-second-run's record of the runs; GitHub's unknown answer before the 405, and how long GitHub left
the silent member unanswered while it answered the others (the fault proxy's log); and whether a
page reached Slack past the channel's Pub/Sub topic (the alert sink's log).
A live run reads what the steps ask for until they ask for nothing new: --record writes each read,
answer or error, and --from-file judges that record again. A replay reads only the lines of the
bot's log that the live read returns: the bot's container in its project, cluster and namespace, in
the window, with the messages the steps read; an entry that names no resource type, project,
cluster, namespace or container, where the fields it names are the bot's, makes the log unread.
A live run needs --repo, --since, --until and the six --log-* flags, none of which has a default. Beside --from-file, each of them that is
given must name the record's value, or the replay reads UNKNOWN and names the flag; an empty value,
or a time that is not RFC 3339, exits 2; a record that holds no app takes --log-app, which --record
does not write into the record. Where a live run stops before the steps ask for nothing new (its
context ended, or after 64 rounds), the record holds the error (read_error), and the steps still
judge the reads made: a FAIL exits 1, and otherwise the run exits 3. A live run needs DISPATCH_URL and DISPATCH_TOKEN, GH_TOKEN, and a
Google token for the logs, the alert policies and the alerts.
Build the command and run the binary: "go run" does not pass on its exit status 3.`

const rehearsalRounds = 64

const googlePageLimit = 1000

const dispatchCommentPages = 100

const rehearsalWindowLimit = 7 * 24 * time.Hour

type rehearsalRecord struct {
	closedObject
	Note  string                   `json:"note,omitempty"`
	Repo  string                   `json:"repo"`
	Since time.Time                `json:"since"`
	Until time.Time                `json:"until"`
	Log   rehearsalLogSource       `json:"log"`
	Reads map[string]rehearsalRead `json:"reads"`
}

type rehearsalLogSource struct {
	closedObject
	Project   string `json:"project"`
	Cluster   string `json:"cluster"`
	Namespace string `json:"namespace"`
	Container string `json:"container"`
	App       string `json:"app,omitempty"`
	Replicas  int    `json:"replicas,omitempty"`
}

type rehearsalRead struct {
	closedObject
	Answer json.RawMessage `json:"answer,omitempty"`
	Error  string          `json:"error,omitempty"`
}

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
		fs.StringVar(&o.logProject, "log-project", "", "the Google Cloud project that holds the bot's log, its alert policies and their alerts; required for a live run")
		fs.StringVar(&o.logCluster, "log-cluster", "", "the cluster of the bot's Dispatch container; required for a live run")
		fs.StringVar(&o.logNamespace, "log-namespace", "", "the namespace of the bot's Dispatch container; required for a live run")
		fs.StringVar(&o.logContainer, "log-container", "", "the bot's Dispatch container, whose lines the log read keeps; required for a live run")
		fs.StringVar(&o.logApp, "log-app", "", "the pod label app of the bot's worker pods, where a process whose lines carry another app (an API pod) is not the bot's; required for a live run")
		fs.IntVar(&o.logReplicas, "log-replicas", 0, "the number of the bot's worker pods (the replicas of its worker Deployment), so the restart step knows each pod that can run a landing; required for a live run")
	}
	command.args = func(o *options) error {
		if o.fromFile != "" {
			return nil
		}
		if o.logProject == "" || o.logCluster == "" || o.logNamespace == "" || o.logContainer == "" || o.logApp == "" {
			return errors.New("--log-project, --log-cluster, --log-namespace, --log-container and --log-app must name the bot's log and its worker pods")
		}
		if o.logReplicas < 1 {
			return errors.New("--log-replicas must give the number of the bot's worker pods, 1 or more")
		}
		_, _, err := rehearsalWindow(o.since, o.until)
		return err
	}
	command.replayArgs = func(_ *options, fs *flag.FlagSet) error {
		for _, name := range rehearsalReplayFlags {
			if !suppliedFlag(fs, name) {
				continue
			}
			value := fs.Lookup(name).Value.String()
			if value == "" {
				return fmt.Errorf("--%s is empty: name a value, or leave the flag out to take the record's", name)
			}
			if n, err := strconv.Atoi(value); name == "log-replicas" && (err != nil || n < 1) {
				return errors.New("--log-replicas must be 1 or more")
			}
			if name == "since" || name == "until" {
				if _, err := time.Parse(time.RFC3339, value); err != nil {
					return fmt.Errorf("--%s must be an RFC 3339 time", name)
				}
			}
		}
		return nil
	}
	command.decodeReplay = func(b []byte, data any) (string, error) {
		file, g := decodeStrict[rehearsalFile]("the rehearsal record", b, true)
		if len(g) > 0 {
			return "", gapError(g)
		}
		*data.(*rehearsalRecord) = file.rehearsalRecord
		return file.ReadError, nil
	}
	command.judgePartial = true
	return failingFirst(command)
}

var rehearsalReplayFlags = []string{"since", "until", "log-project", "log-cluster", "log-namespace", "log-container", "log-app", "log-replicas"}

type rehearsalSetting struct {
	flag, supplied string
	recorded       *string
}

func (r *rehearsalRecord) logSettings(o options) []rehearsalSetting {
	return []rehearsalSetting{
		{"log-project", o.logProject, &r.Log.Project},
		{"log-cluster", o.logCluster, &r.Log.Cluster},
		{"log-namespace", o.logNamespace, &r.Log.Namespace},
		{"log-container", o.logContainer, &r.Log.Container},
		{"log-app", o.logApp, &r.Log.App},
	}
}

func (r *rehearsalRecord) withLogFlags(o options) *rehearsalRecord {
	out := *r
	if o.fromFile != "" {
		for _, setting := range out.logSettings(o) {
			if *setting.recorded == "" {
				*setting.recorded = setting.supplied
			}
		}
		if out.Log.Replicas == 0 {
			out.Log.Replicas = o.logReplicas
		}
	}
	return &out
}

func (r *rehearsalRecord) replayDiffers(o options) error {
	if o.fromFile == "" {
		return nil
	}
	if err := replayRepo(r.Repo, o); err != nil {
		return err
	}
	for _, window := range []struct {
		flag, supplied string
		recorded       time.Time
	}{{"--since", o.since, r.Since}, {"--until", o.until, r.Until}} {
		if window.supplied == "" {
			continue
		}
		if err := matchReplayTime(window.flag, window.supplied, window.recorded); err != nil {
			return err
		}
	}
	for _, setting := range r.logSettings(o) {
		if setting.supplied != "" && *setting.recorded != "" && setting.supplied != *setting.recorded {
			return fmt.Errorf("--%s=%q differs from recorded %q", setting.flag, setting.supplied, *setting.recorded)
		}
	}
	if o.logReplicas != 0 && r.Log.Replicas != 0 && o.logReplicas != r.Log.Replicas {
		return fmt.Errorf("--log-replicas=%d differs from recorded %d", o.logReplicas, r.Log.Replicas)
	}
	if r.Log.App == "" && o.logApp == "" {
		return errors.New("the record holds no app label of the bot's worker pods, so its replay needs --log-app")
	}
	return nil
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

func collectRehearsal(ctx context.Context, c *apiClient, o options, r *rehearsalRecord) error {
	since, until, err := rehearsalWindow(o.since, o.until)
	if err != nil {
		return err
	}
	*r = rehearsalRecord{Repo: o.repo, Since: since, Until: until, Reads: map[string]rehearsalRead{},
		Log: rehearsalLogSource{Project: o.logProject, Cluster: o.logCluster, Namespace: o.logNamespace, Container: o.logContainer, App: o.logApp, Replicas: o.logReplicas}}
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

const rehearsalStagingEnded = "staging-ended"

var (
	rehearsalDispatchKeys = regexp.MustCompile(`^dispatch (groups|staging|staging-ended|journal) (\d{4}-\d{2}-\d{2})$`)
	rehearsalCommentsKeys = regexp.MustCompile(`^dispatch comments ([A-Za-z][A-Za-z0-9]*-\d+)$`)
)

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
		answer, err := g.alerts(ctx, r.Since.Add(-(landingWaitLimit + landingWaitSlack)), asked)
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

func compareStatus(path string, b []byte) (json.RawMessage, error) {
	kept, err := keepFields(path, b, "status", "ahead_by", "behind_by")
	if err != nil {
		return nil, err
	}
	return json.Marshal(kept)
}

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

const (
	rehearsalStarting     = "dispatch: starting"
	rehearsalWindowOn     = "dispatch: merge window on"
	rehearsalShuttingDown = "dispatch: shutting down"
	rehearsalStandstill   = "dispatch: merge bot: landing stands still"
	rehearsalUntested     = "dispatch: merge bot: a merge gave an untested tree"
	rehearsalLeaves       = "dispatch: merge bot: a member leaves its landing"
)

const (
	rehearsalWindowLease = "merge-window"
	rehearsalPassSkipped = "dispatch duty: leased pass skipped"
)

var rehearsalLogMessages = []string{rehearsalStarting, rehearsalWindowOn, rehearsalShuttingDown, rehearsalStandstill, rehearsalUntested, rehearsalLeaves}

var rehearsalPassLines = []string{
	"dispatch duty: leased pass ran",
	rehearsalPassSkipped,
	"dispatch duty: leased pass cut short by shutdown; its period is left unserved",
	"dispatch duty: leased pass ended by a later holder of its lease; its period is left unserved",
	"dispatch duty: take the lease",
	"dispatch duty: read the loop's last pass",
	"dispatch duty: advance the lease's generation",
	"dispatch duty: free the lease",
	"dispatch duty: close the detached lease session",
}

func rehearsalLogKept(l rehearsalLine) bool {
	return slices.Contains(rehearsalLogMessages, l.message) || (slices.Contains(rehearsalPassLines, l.message) && l.fields["lease"] == rehearsalWindowLease)
}

const deliveryLogWait = time.Hour

func rehearsalLogFilter(source rehearsalLogSource, since, until time.Time) string {
	var messages []string
	for _, message := range rehearsalLogMessages {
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
		held := 0
		if raw, listed := answer[key]; listed {
			var more []json.RawMessage
			if err := json.Unmarshal(raw, &more); err != nil || more == nil {
				return nil, fmt.Errorf("%s: %s is not a list", name, key)
			}
			rows = append(rows, more...)
			held = len(more)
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
			if held > 0 && len(rows) < estimate {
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

func (g *googleClient) alerts(ctx context.Context, since, until time.Time) (json.RawMessage, error) {
	const name = "Cloud Monitoring alerts.list"
	from, to := since.UTC().Format(time.RFC3339Nano), until.UTC().Format(time.RFC3339Nano)
	alerts := []json.RawMessage{}
	at := map[string]int{}
	for _, filter := range []string{
		fmt.Sprintf(`open_time >= %q AND open_time <= %q`, from, to),
		fmt.Sprintf(`open_time < %q AND state=open`, from),
		fmt.Sprintf(`open_time < %q AND close_time >= %q`, from, from),
	} {
		answer, err := g.monitoringList(ctx, name, "alerts", "alerts", filter)
		if err != nil {
			return nil, err
		}
		var list struct {
			Alerts []json.RawMessage `json:"alerts"`
		}
		if err := json.Unmarshal(answer, &list); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		for _, raw := range list.Alerts {
			var alert struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal(raw, &alert); err != nil || alert.Name == "" {
				return nil, fmt.Errorf("%s: an alert has no name", name)
			}
			if i, seen := at[alert.Name]; seen {
				alerts[i] = raw
				continue
			}
			at[alert.Name] = len(alerts)
			alerts = append(alerts, raw)
		}
	}
	return json.Marshal(map[string][]json.RawMessage{"alerts": alerts})
}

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

func rehearsalDays(since, until time.Time) []string {
	var days []string
	for day := since.UTC().Truncate(24 * time.Hour); !day.After(until.UTC()); day = day.AddDate(0, 0, 1) {
		days = append(days, day.Format(time.DateOnly))
	}
	return slices.Compact(days)
}
