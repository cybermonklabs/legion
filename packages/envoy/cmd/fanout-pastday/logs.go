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
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// logRead is one read the logs command makes: the listener's lines of its messages, and the file
// prefix it writes under.
type logRead struct {
	name string
	msgs []string
	// where is one more condition of the filter, or none.
	where string
	// day reads the measured day (-day-from, -day-to) in place of the whole log read.
	day bool
}

// logReads are the reads, each by whole messages, which a filter's `=` matches: a registration
// the listener answered 200 on its full path (an unchanged heartbeat's line is at DEBUG, below
// what the log keeps), a session's removal of topics, the reaper's delete of a session that
// reached the gone horizon without a clean stop and its keep of a record it could not delete, the
// two refusals answerRegistration logs after registerSession stored the session's record, the line
// a listener process writes once at its start, which dates each pod, and, over the day, the
// relay's stop of a session that has no record, and the lines that show a session holding or
// claiming a role: a role send forwarded to its holder, and every role-claim line that names the
// claimant (a claim or renewal answered 200 writes none).
var logReads = []logRead{
	{name: "subscribe", msgs: []string{"listener subscribe"}},
	{name: "unsubscribe", msgs: []string{"listener unsubscribe"}},
	{name: "reaped", msgs: []string{"session reaper deleted the record of a session that reached the gone horizon with no clean stop"}},
	{name: "kept", msgs: []string{"session reaper kept a record it could not delete"}},
	{name: "refused-principal", msgs: []string{"listener known-session record not written; the record may name another principal"}},
	{name: "refused-store", msgs: []string{"listener known-session record not written; the registration is refused with the store's answer"}},
	{name: "lifetime", msgs: []string{"session record lifetime resolved; a session record is dropped this long after its last write"}},
	{name: "relay-gone", day: true, msgs: []string{"session relay stopped; the session has no record, so nothing relays it; the messages it held stand on the session's consumer, which delivers them when the session registers again, and nobody is delivered them where a stop or a reap deleted that consumer with the record"}},
	{name: "role-send", day: true, msgs: []string{"listener publish role send"}, where: `jsonPayload.delivery_status="delivered"`},
	{name: "role-claims", day: true, msgs: []string{
		"listener role claim refused: the grant guard cannot vouch that the process holding the role under this session id stopped renewing it",
		"listener role taken from a live predecessor because one side carries no client instance id",
		"listener role claim refused: the role is held under this session id by another process",
		"listener role claim landed, but the handover of the session it replaces was not judged or its record did not store; the claim is answered 503 so its client claims again",
		"listener role claim refused: the takeover record of the claim did not store, so the role stays with its holder",
		"listener role claim hands over no message of the session it replaces: the rule that holds a handover to one principal refused it, for the reason logged",
	}},
}

// logRow is the whole of what the read keeps of one entry. Topics is kept for a subscribe line and
// an unsubscribe line, null where the line names none: an unsubscribe naming no topics removes
// every topic. A lifetime line names no session, and keeps the session record's settings the
// process started with, which the queries' windows are read from.
type logRow struct {
	Timestamp    time.Time       `json:"timestamp"`
	Namespace    string          `json:"namespace"`
	Pod          string          `json:"pod"`
	Container    string          `json:"container"`
	SessionID    string          `json:"session_id,omitempty"`
	Topics       json.RawMessage `json:"topics,omitempty"`
	LiveWindow   json.RawMessage `json:"live_window,omitempty"`
	GoneHorizon  json.RawMessage `json:"gone_horizon,omitempty"`
	ReapInterval json.RawMessage `json:"reap_interval,omitempty"`
}

// entryFields is the partial response entries.list is asked for: the entry's time, resource labels
// and payload. The API selects no single key of a map or a struct payload (it refuses
// resource/labels/pod_name), so the read keeps logRow's fields from these whole.
const entryFields = "nextPageToken,entries(timestamp,resource/labels,jsonPayload)"

// container is one listener workload's namespace and container, which the filters name: a
// container elsewhere can write the same lines.
type container struct{ namespace, name string }

type logCopy struct {
	gcloud         string
	project        string
	credentialFile string
	root           string
	client         *http.Client
	out            string
	containers     []container
	reads          []logRead
	from, to       time.Time
	dayFrom, dayTo time.Time
	split          time.Duration
	attempts       int
	retryPause     time.Duration
	// pagePace is the least time between two entries.list calls, so the read keeps under
	// Logging's 60 calls a minute for a project.
	pagePace   time.Duration
	tokenEvery time.Duration
	dryRun     bool
}

func runLogs(ctx context.Context, args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("fanout-pastday logs", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var cfg logCopy
	var containers, reads, from, to, dayFrom, dayTo string
	flags.StringVar(&cfg.project, "project", "", "the project whose logs hold the listener's lines (required)")
	flags.StringVar(&cfg.out, "out", "", "the directory the files go in (required)")
	flags.StringVar(&containers, "containers", "", "the listener workloads' containers, each <namespace>/<container>, comma-separated (required)")
	flags.StringVar(&reads, "reads", "subscribe,unsubscribe,reaped,kept,refused-principal,refused-store,lifetime,relay-gone,role-send,role-claims", "the reads to make, comma-separated")
	flags.StringVar(&cfg.credentialFile, "credential-file", "", "a credential file gcloud uses in place of its active account")
	flags.StringVar(&cfg.gcloud, "gcloud", "gcloud", "the gcloud program, which prints the access token")
	flags.StringVar(&cfg.root, "logging-url", "https://logging.googleapis.com", "the Cloud Logging API's root")
	flags.StringVar(&from, "from", "2026-11-24T00:00:00Z", "the start of the reads, RFC 3339")
	flags.StringVar(&to, "to", "2026-12-24T00:05:00Z", "the end of the reads, RFC 3339, not included")
	flags.StringVar(&dayFrom, "day-from", "2026-12-23T00:00:00Z", "the start of the reads of the day alone (relay-gone), RFC 3339")
	flags.StringVar(&dayTo, "day-to", "2026-12-24T00:00:00Z", "the end of the reads of the day alone, RFC 3339, not included")
	flags.DurationVar(&cfg.split, "split", time.Hour, "the span of one file")
	flags.IntVar(&cfg.attempts, "attempts", 6, "the calls made for one page before the read stops")
	flags.DurationVar(&cfg.retryPause, "retry-pause", 10*time.Second, "the pause after a failed call that names no Retry-After, doubled after each")
	flags.DurationVar(&cfg.pagePace, "page-pace", 1100*time.Millisecond, "the least time between two entries.list calls")
	flags.DurationVar(&cfg.tokenEvery, "token-every", 30*time.Minute, "the age at which gcloud is asked for a new access token")
	flags.BoolVar(&cfg.dryRun, "dry-run", false, "print each read's filter and first request, and read nothing")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	problem := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "fanout-pastday logs: "+format+"\n", a...)
		return 2
	}
	var err error
	if cfg.from, err = time.Parse(time.RFC3339, from); err != nil {
		return problem("-from: %v", err)
	}
	if cfg.to, err = time.Parse(time.RFC3339, to); err != nil {
		return problem("-to: %v", err)
	}
	if cfg.dayFrom, err = time.Parse(time.RFC3339, dayFrom); err != nil {
		return problem("-day-from: %v", err)
	}
	if cfg.dayTo, err = time.Parse(time.RFC3339, dayTo); err != nil {
		return problem("-day-to: %v", err)
	}
	for item := range strings.SplitSeq(containers, ",") {
		if item = strings.TrimSpace(item); item == "" {
			continue
		}
		namespace, name, ok := strings.Cut(item, "/")
		if !ok || namespace == "" || name == "" || strings.ContainsAny(item, `"\`) {
			return problem("-containers: %q is not <namespace>/<container>", item)
		}
		cfg.containers = append(cfg.containers, container{namespace, name})
	}
	for name := range strings.SplitSeq(reads, ",") {
		index := slices.IndexFunc(logReads, func(read logRead) bool { return read.name == strings.TrimSpace(name) })
		if index < 0 {
			return problem("-reads: no read %q", name)
		}
		cfg.reads = append(cfg.reads, logReads[index])
	}
	switch {
	case cfg.project == "" || cfg.out == "" || len(cfg.containers) == 0:
		flags.Usage()
		return problem("-project, -out and -containers are required")
	case !cfg.from.Before(cfg.to) || cfg.split <= 0 || cfg.attempts <= 0:
		return problem("-from must be before -to, and -split and -attempts positive")
	}
	cfg.client = &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment}, Timeout: 2 * time.Minute}
	if err := copyLogs(ctx, cfg, stderr); err != nil {
		fmt.Fprintf(stderr, "fanout-pastday logs: %v\n", err)
		return 1
	}
	return 0
}

// filter is the Logging filter of read over [from, to): standard error of the listener's
// containers, each named by its namespace and container, and the lines of read's messages.
func (cfg logCopy) filter(read logRead, from, to time.Time) string {
	workloads := make([]string, len(cfg.containers))
	for i, c := range cfg.containers {
		workloads[i] = fmt.Sprintf("(resource.labels.namespace_name=%q AND resource.labels.container_name=%q)", c.namespace, c.name)
	}
	msgs := make([]string, len(read.msgs))
	for i, msg := range read.msgs {
		msgs[i] = fmt.Sprintf("jsonPayload.msg=%q", msg)
	}
	parts := []string{
		`resource.type="k8s_container"`,
		fmt.Sprintf("logName=%q", "projects/"+cfg.project+"/logs/stderr"),
		"(" + strings.Join(workloads, " OR ") + ")",
		"(" + strings.Join(msgs, " OR ") + ")",
	}
	if read.where != "" {
		parts = append(parts, read.where)
	}
	return strings.Join(append(parts,
		fmt.Sprintf("timestamp>=%q", from.UTC().Format(time.RFC3339)),
		fmt.Sprintf("timestamp<%q", to.UTC().Format(time.RFC3339)),
	), " AND ")
}

// entriesRequest is the body of one entries.list call.
type entriesRequest struct {
	ResourceNames []string `json:"resourceNames"`
	Filter        string   `json:"filter"`
	OrderBy       string   `json:"orderBy"`
	PageSize      int      `json:"pageSize"`
	PageToken     string   `json:"pageToken,omitempty"`
}

func (cfg logCopy) request(read logRead, from, to time.Time, pageToken string) entriesRequest {
	return entriesRequest{
		ResourceNames: []string{"projects/" + cfg.project}, Filter: cfg.filter(read, from, to),
		OrderBy: "timestamp asc", PageSize: 1000, PageToken: pageToken,
	}
}

func (cfg logCopy) url() string {
	return strings.TrimSuffix(cfg.root, "/") + "/v2/entries:list?" + url.Values{"fields": {entryFields}}.Encode()
}

func (cfg logCopy) path(read logRead, from time.Time) string {
	return filepath.Join(cfg.out, fmt.Sprintf("%s-%s.jsonl", read.name, from.UTC().Format("2006-01-02T15-04-05Z")))
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// bounds is the span read covers: the measured day for a read of the day, the whole read else.
func (cfg logCopy) bounds(read logRead) (time.Time, time.Time) {
	if read.day {
		return cfg.dayFrom, cfg.dayTo
	}
	return cfg.from, cfg.to
}

// copyLogs makes each read, one span of cfg.split at a time, into one file a span; a span whose
// file exists is read already.
func copyLogs(ctx context.Context, cfg logCopy, stderr io.Writer) error {
	if cfg.dryRun {
		for _, read := range cfg.reads {
			first, last := cfg.bounds(read)
			body, err := json.Marshal(cfg.request(read, first, earlier(first.Add(cfg.split), last), ""))
			if err != nil {
				return err
			}
			fmt.Fprintf(stderr, "%s filter:\n  %s\n%s first request:\n  POST %s\n  %s\n", read.name, cfg.filter(read, first, last),
				read.name, cfg.url(), body)
		}
		return nil
	}
	if err := os.MkdirAll(cfg.out, 0o755); err != nil {
		return err
	}
	reader := &entriesReader{cfg: cfg, stderr: stderr}
	for _, read := range cfg.reads {
		first, last := cfg.bounds(read)
		for from := first; from.Before(last); from = from.Add(cfg.split) {
			to := earlier(from.Add(cfg.split), last)
			path := cfg.path(read, from)
			if _, err := os.Stat(path); err == nil {
				continue
			}
			started := time.Now()
			data, rows, pages, err := reader.span(ctx, read, from, to)
			if err != nil {
				return fmt.Errorf("%s %s..%s: %w", read.name, from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339), err)
			}
			if err := writeAtomic(path, data); err != nil {
				return err
			}
			fmt.Fprintf(stderr, "fanout-pastday logs: %s %s..%s: %d entries in %d pages in %s\n", read.name,
				from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339), rows, pages, time.Since(started).Round(time.Second))
		}
	}
	return nil
}

// entriesReader calls entries.list for the read, one call a cfg.pagePace at most, with an access
// token gcloud printed and prints again once it is cfg.tokenEvery old.
type entriesReader struct {
	cfg      logCopy
	stderr   io.Writer
	token    string
	tokenAt  time.Time
	lastCall time.Time
}

// logEntry is the part of a Logging entry entryFields asks for.
type logEntry struct {
	Timestamp time.Time `json:"timestamp"`
	Resource  struct {
		Labels struct {
			NamespaceName string `json:"namespace_name"`
			PodName       string `json:"pod_name"`
			ContainerName string `json:"container_name"`
		} `json:"labels"`
	} `json:"resource"`
	JSONPayload struct {
		Msg          string          `json:"msg"`
		SessionID    string          `json:"session_id"`
		Topics       json.RawMessage `json:"topics"`
		LiveWindow   json.RawMessage `json:"live_window"`
		GoneHorizon  json.RawMessage `json:"gone_horizon"`
		ReapInterval json.RawMessage `json:"reap_interval"`
	} `json:"jsonPayload"`
}

// span reads every page of read over [from, to) and returns its rows, one line each.
func (r *entriesReader) span(ctx context.Context, read logRead, from, to time.Time) ([]byte, int, int, error) {
	var data bytes.Buffer
	rows, pages := 0, 0
	pageToken := ""
	for {
		body, err := json.Marshal(r.cfg.request(read, from, to, pageToken))
		if err != nil {
			return nil, 0, 0, err
		}
		answer, err := r.call(ctx, body)
		if err != nil {
			return nil, 0, 0, err
		}
		pages++
		var page struct {
			Entries       []logEntry `json:"entries"`
			NextPageToken string     `json:"nextPageToken"`
		}
		if err := json.Unmarshal(answer, &page); err != nil {
			return nil, 0, 0, fmt.Errorf("entries.list answered no JSON page: %w", err)
		}
		for _, entry := range page.Entries {
			if !slices.Contains(read.msgs, entry.JSONPayload.Msg) {
				return nil, 0, 0, fmt.Errorf("entries.list answered a line of the message %q, none of the filter's", entry.JSONPayload.Msg)
			}
			if err := appendLine(&data, projectEntry(entry, read)); err != nil {
				return nil, 0, 0, err
			}
			rows++
		}
		if page.NextPageToken == "" {
			return data.Bytes(), rows, pages, nil
		}
		pageToken = page.NextPageToken
	}
}

// projectEntry is entry as read keeps it.
func projectEntry(entry logEntry, read logRead) logRow {
	row := logRow{
		Timestamp: entry.Timestamp.UTC(), Namespace: entry.Resource.Labels.NamespaceName, Pod: entry.Resource.Labels.PodName,
		Container: entry.Resource.Labels.ContainerName,
	}
	if read.name == "lifetime" {
		row.LiveWindow, row.GoneHorizon, row.ReapInterval = entry.JSONPayload.LiveWindow, entry.JSONPayload.GoneHorizon, entry.JSONPayload.ReapInterval
	} else {
		row.SessionID = entry.JSONPayload.SessionID
	}
	if read.name == "subscribe" || read.name == "unsubscribe" {
		row.Topics = entry.JSONPayload.Topics
		if len(row.Topics) == 0 {
			row.Topics = json.RawMessage("null")
		}
	}
	return row
}

// call posts one entries.list body up to cfg.attempts times and returns the answer's body. A 429
// or a server error is called again after its Retry-After, or after a pause doubled at each try;
// a 401 is called again at once with a new token.
func (r *entriesReader) call(ctx context.Context, body []byte) ([]byte, error) {
	pause := r.cfg.retryPause
	for attempt := 1; ; attempt++ {
		answer, status, header, err := r.post(ctx, body)
		if err == nil && status == http.StatusOK {
			return answer, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err == nil {
			err = fmt.Errorf("entries.list answered %d: %s", status, bytes.TrimSpace(answer))
		}
		retried := status == 0 || status == http.StatusTooManyRequests || status == http.StatusUnauthorized || status >= 500
		if !retried || attempt == r.cfg.attempts {
			return nil, err
		}
		wait := time.Duration(0)
		if status == http.StatusUnauthorized {
			r.token = ""
		} else {
			wait = retryAfter(header, pause)
			pause *= 2
		}
		fmt.Fprintf(r.stderr, "fanout-pastday logs: attempt %d failed, again in %s: %v\n", attempt, wait, err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
}

// retryAfter is the wait a refused call's Retry-After names in seconds, or pause where it names
// none.
func retryAfter(header http.Header, pause time.Duration) time.Duration {
	if seconds, err := strconv.Atoi(header.Get("Retry-After")); err == nil && seconds >= 0 {
		return time.Duration(seconds) * time.Second
	}
	return pause
}

// post makes one entries.list call, once the pace since the last call has passed, and returns its
// status, header and body; a status of 0 is a call that got no answer.
func (r *entriesReader) post(ctx context.Context, body []byte) ([]byte, int, http.Header, error) {
	if r.token == "" || time.Since(r.tokenAt) >= r.cfg.tokenEvery {
		token, err := accessToken(ctx, r.cfg.gcloud, r.cfg.credentialFile)
		if err != nil {
			return nil, 0, nil, err
		}
		r.token, r.tokenAt = token, time.Now()
	}
	if wait := time.Until(r.lastCall.Add(r.cfg.pagePace)); wait > 0 {
		select {
		case <-ctx.Done():
			return nil, 0, nil, ctx.Err()
		case <-time.After(wait):
		}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, r.cfg.url(), bytes.NewReader(body))
	if err != nil {
		return nil, 0, nil, err
	}
	request.Header.Set("Authorization", "Bearer "+r.token)
	request.Header.Set("Content-Type", "application/json")
	r.lastCall = time.Now()
	response, err := r.cfg.client.Do(request)
	if err != nil {
		return nil, 0, nil, err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, 0, nil, err
	}
	return answer, response.StatusCode, response.Header, nil
}

// gcloudEnv is the environment of a gcloud call: this process's, with the credential file in
// place of the active account where one is given.
func gcloudEnv(credentialFile string) []string {
	env := os.Environ()
	if credentialFile != "" {
		env = append(env, "CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE="+credentialFile)
	}
	return env
}
