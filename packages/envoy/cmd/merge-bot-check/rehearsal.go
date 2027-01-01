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
	"strings"
	"time"
)

const rehearsalDescription = `Checks rehearsal (1) of R17 in a proof repository (c-rehearsal-proof) from the bot's journal, GitHub and the bot's log.
Evidence: Dispatch's merge-bot staging, journal and groups routes, GitHub's pull requests, commits,
comments and Actions runs, and the bot's log (Cloud Logging) with its alert policies (Cloud Monitoring).
Each step prints FAIL or UNKNOWN lines that start with its name:
  land        one group merged whole in land mode, each member from its staging
  tree        after each merge, main's tree is the tree of the member's staging commit
  planted     the member with fail-on-test-branch left with its reason, and the others ran again and merged
  second-run  the failed run ran once more at the same staging commit, and the bot recorded both attempts before the split
  merge-405   a merge call refused with 405 was made once more, 1 minute or more later, and merged
  silent      the member whose read GitHub left unanswered left after 10 minutes with the layers above it,
              with a WARN line and a page, and the others merged from the same staging
  restart     the bot restarted during a landing, and each remaining member then merged once, at its tested head
A live run reads what the steps ask for until they ask for nothing new: --record writes each read,
answer or error, and --from-file judges that record again. A live run needs DISPATCH_URL and
DISPATCH_TOKEN, GH_TOKEN, and a Google token for the log and the alert policies.`

// rehearsalRounds bounds the live reads: each round reads the keys the steps asked for and did not
// find, and a staging chain takes one round for each commit it walks.
const rehearsalRounds = 64

// googlePageLimit bounds a Cloud Logging or Cloud Monitoring list walk.
const googlePageLimit = 1000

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
	Reads map[string]rehearsalRead `json:"reads"`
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
		fs.StringVar(&o.googleTokenCommand, "google-token-command", "gcloud auth print-access-token", "a shell command that prints a Google access token for the log and alert policy reads")
		fs.StringVar(&o.loggingAPI, "logging-api", "https://logging.googleapis.com", "Cloud Logging API base URL")
		fs.StringVar(&o.monitoringAPI, "monitoring-api", "https://monitoring.googleapis.com", "Cloud Monitoring API base URL")
		fs.StringVar(&o.logProject, "log-project", "theorem-agent-infra", "the Google Cloud project that holds the bot's log and its alert policies")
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
	*r = rehearsalRecord{Repo: o.repo, Since: since, Until: until, Reads: map[string]rehearsalRead{}}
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
func rehearsalDispatchKey(route, day string) string { return "dispatch " + route + " " + day }
func rehearsalPullKey(n int) string                 { return fmt.Sprintf("github pull %d", n) }
func rehearsalFilesKey(n int) string                { return fmt.Sprintf("github pull %d files", n) }
func rehearsalCommentsKey(n int) string             { return fmt.Sprintf("github issue %d comments", n) }
func rehearsalCommitKey(sha string) string          { return "github commit " + sha }
func rehearsalCompareKey(base, head string) string  { return "github compare " + base + "..." + head }
func rehearsalRunKey(id int64) string               { return fmt.Sprintf("github run %d", id) }
func rehearsalAttemptKey(id int64, attempt int) string {
	return fmt.Sprintf("github run %d attempt %d", id, attempt)
}

const (
	rehearsalLogKey      = "log"
	rehearsalPoliciesKey = "alert policies"
)

// The Dispatch routes a key names: "staging attempts" is the staging route with attempts=true,
// which serves each push's run attempts (t-second-run).
var rehearsalDispatchKeys = regexp.MustCompile(`^dispatch (groups|staging|staging attempts|journal) (\d{4}-\d{2}-\d{2})$`)

type rehearsalGitHubRoute struct {
	key  *regexp.Regexp
	path string
	list bool
}

var rehearsalGitHubRoutes = []rehearsalGitHubRoute{
	{key: regexp.MustCompile(`^github pull (\d+)$`), path: "/repos/%s/pulls/%s"},
	{key: regexp.MustCompile(`^github pull (\d+) files$`), path: "/repos/%s/pulls/%s/files", list: true},
	{key: regexp.MustCompile(`^github issue (\d+) comments$`), path: "/repos/%s/issues/%s/comments", list: true},
	{key: regexp.MustCompile(`^github commit ([0-9a-f]{40,64})$`), path: "/repos/%s/git/commits/%s"},
	{key: regexp.MustCompile(`^github compare ([0-9a-f]{40,64}\.\.\.[0-9a-f]{40,64})$`), path: "/repos/%s/compare/%s"},
	{key: regexp.MustCompile(`^github run (\d+)$`), path: "/repos/%s/actions/runs/%s"},
	{key: regexp.MustCompile(`^github run (\d+) attempt (\d+)$`), path: "/repos/%s/actions/runs/%s/attempts/%s"},
}

func readRehearsalKey(ctx context.Context, c *apiClient, g *googleClient, r *rehearsalRecord, key string) (json.RawMessage, error) {
	switch key {
	case rehearsalLogKey:
		return g.logEntries(ctx, rehearsalLogFilter(g.project, r.Since, r.Until))
	case rehearsalPoliciesKey:
		return g.alertPolicies(ctx)
	}
	if m := rehearsalDispatchKeys.FindStringSubmatch(key); m != nil {
		route, query := m[1], url.Values{"repo": {r.Repo}, "day": {m[2]}}
		if route == "staging attempts" {
			route = "staging"
			query.Set("attempts", "true")
		}
		return c.dispatchRaw(ctx, "merge-bot/"+route, query)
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
			read, err := c.readListPages(ctx, listRead{source: path}, path)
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
		if strings.Contains(path, "/compare/") {
			return compareFiles(path, b)
		}
		return b, nil
	}
	return nil, fmt.Errorf("no read answers the key %q", key)
}

// compareFiles keeps the files of a compare answer: its commits and patches are not read, and a
// large range would fill the record with them.
func compareFiles(path string, b []byte) (json.RawMessage, error) {
	var answer struct {
		Files json.RawMessage `json:"files"`
	}
	if err := json.Unmarshal(b, &answer); err != nil {
		return nil, fmt.Errorf("GitHub %s: invalid JSON", path)
	}
	var files []map[string]json.RawMessage
	if err := json.Unmarshal(answer.Files, &files); err != nil || files == nil {
		return json.Marshal(map[string]json.RawMessage{"files": answer.Files})
	}
	kept := make([]map[string]json.RawMessage, 0, len(files))
	for _, file := range files {
		row := map[string]json.RawMessage{}
		for _, field := range []string{"filename", "status", "sha", "previous_filename"} {
			if value, ok := file[field]; ok {
				row[field] = value
			}
		}
		kept = append(kept, row)
	}
	return json.Marshal(map[string]any{"files": kept})
}

// The bot's log lines the steps read: the start of a Dispatch process and the two lines that page.
const (
	rehearsalStarting   = "dispatch: starting"
	rehearsalStandstill = "dispatch: merge bot: landing stands still"
	rehearsalUntested   = "dispatch: merge bot: a merge gave an untested tree"
)

// rehearsalLogFilter selects the bot's lines in the window from the Dispatch container, in its JSON
// form and in slog's text form.
func rehearsalLogFilter(project string, since, until time.Time) string {
	var messages []string
	for _, message := range []string{rehearsalStarting, rehearsalStandstill, rehearsalUntested} {
		messages = append(messages, fmt.Sprintf("jsonPayload.message=%q", message), fmt.Sprintf("textPayload:%q", `msg="`+message+`"`))
	}
	return fmt.Sprintf(`resource.type="k8s_container" AND resource.labels.project_id=%q AND resource.labels.cluster_name="dispatch" AND `+
		`resource.labels.namespace_name="dispatch" AND resource.labels.container_name="envoy-dispatch" AND `+
		`timestamp>=%q AND timestamp<=%q AND (%s)`, project, since.Format(time.RFC3339), until.Format(time.RFC3339), strings.Join(messages, " OR "))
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
// name a next page, as Cloud Logging's does while it searches a long range.
func googlePages(name, key string, page func(token string) ([]byte, error)) (json.RawMessage, error) {
	rows := []json.RawMessage{}
	seen := map[string]bool{}
	token := ""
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
			if err := json.Unmarshal(raw, &more); err != nil {
				return nil, fmt.Errorf("%s: %s is not a list", name, key)
			}
			rows = append(rows, more...)
		}
		var next string
		if raw, named := answer["nextPageToken"]; named {
			if err := json.Unmarshal(raw, &next); err != nil {
				return nil, fmt.Errorf("%s: nextPageToken is not a string", name)
			}
		}
		if next == "" {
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

func (g *googleClient) alertPolicies(ctx context.Context) (json.RawMessage, error) {
	const name = "Cloud Monitoring alertPolicies.list"
	return googlePages(name, "alertPolicies", func(token string) ([]byte, error) {
		query := url.Values{"pageSize": {"1000"}}
		if token != "" {
			query.Set("pageToken", token)
		}
		return g.call(ctx, name, http.MethodGet, g.monitoring+"/v3/projects/"+url.PathEscape(g.project)+"/alertPolicies?"+query.Encode(), nil)
	})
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
