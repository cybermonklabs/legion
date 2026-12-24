package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// logRead is one read the logs command makes: the listener's lines of one message (every line,
// for the masking read), the file prefix it writes under, and what it keeps of each entry.
type logRead struct {
	name string
	// msg is the message of the lines read; "" reads every line of the listener's containers.
	msg string
	// masking keeps an entry's time and pod alone, over the measured day.
	masking bool
}

// logReads are the reads: a registration the listener answered 200 on its full path (an
// unchanged heartbeat's line is at DEBUG, below what the log keeps), a session's removal of
// topics, the reaper's delete of a session that reached the gone horizon without a clean stop,
// and every line, which shows the minutes a pod wrote nothing.
var logReads = []logRead{
	{name: "subscribe", msg: "listener subscribe"},
	{name: "unsubscribe", msg: "listener unsubscribe"},
	{name: "reaped", msg: "session reaper deleted the record of a session that reached the gone horizon with no clean stop"},
	{name: "masking", masking: true},
}

// logRow is the whole of what the read keeps of one entry of the three line reads. Topics is kept
// for a subscribe line and an unsubscribe line, null where the line names none: an unsubscribe
// naming no topics removes every topic.
type logRow struct {
	Timestamp time.Time       `json:"timestamp"`
	Namespace string          `json:"namespace"`
	Pod       string          `json:"pod"`
	Container string          `json:"container"`
	SessionID string          `json:"session_id"`
	Topics    json.RawMessage `json:"topics,omitempty"`
}

// maskingRow is the whole of what the masking read keeps of one entry.
type maskingRow struct {
	Timestamp time.Time `json:"timestamp"`
	Pod       string    `json:"pod"`
}

// What gcloud is asked to print of each entry: the fields the rows keep, and no other.
const (
	lineProjection    = "json(timestamp,resource.labels.namespace_name,resource.labels.pod_name,resource.labels.container_name,jsonPayload.session_id,jsonPayload.topics)"
	maskingProjection = "json(timestamp,resource.labels.pod_name)"
)

// container is one listener workload's namespace and container, which the filters name: a
// container elsewhere can write the same lines.
type container struct{ namespace, name string }

type logCopy struct {
	gcloud         string
	project        string
	credentialFile string
	out            string
	containers     []container
	reads          []logRead
	// from and to bound the three line reads; dayFrom and dayTo the masking read.
	from, to       time.Time
	dayFrom, dayTo time.Time
	split          time.Duration
	attempts       int
	retryPause     time.Duration
	// pagePace is the least time one entries.list page may take: a call that read n entries made
	// n/1000+1 pages, and is held to that many paces, so the read keeps under Logging's 60 calls a
	// minute for a project.
	pagePace time.Duration
	dryRun         bool
	countHour      time.Time
}

func runLogs(ctx context.Context, args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("fanout-pastday logs", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var cfg logCopy
	var containers, reads, from, to, dayFrom, dayTo, countHour string
	flags.StringVar(&cfg.project, "project", "", "the project whose logs hold the listener's lines (required)")
	flags.StringVar(&cfg.out, "out", "", "the directory the files go in (required)")
	flags.StringVar(&containers, "containers", "", "the listener workloads' containers, each <namespace>/<container>, comma-separated (required)")
	flags.StringVar(&reads, "reads", "subscribe,unsubscribe,reaped", "the reads to make, of subscribe, unsubscribe, reaped and masking")
	flags.StringVar(&cfg.credentialFile, "credential-file", "", "a credential file gcloud uses in place of its active account")
	flags.StringVar(&cfg.gcloud, "gcloud", "gcloud", "the gcloud program")
	flags.StringVar(&from, "from", "2026-11-24T00:00:00Z", "the start of the line reads, RFC 3339")
	flags.StringVar(&to, "to", "2026-12-24T00:05:00Z", "the end of the line reads, RFC 3339, not included")
	flags.StringVar(&dayFrom, "day-from", "2026-12-23T00:00:00Z", "the start of the masking read, RFC 3339")
	flags.StringVar(&dayTo, "day-to", "2026-12-24T00:00:00Z", "the end of the masking read, RFC 3339, not included")
	flags.DurationVar(&cfg.split, "split", time.Hour, "the span of one gcloud call and one file")
	flags.IntVar(&cfg.attempts, "attempts", 5, "the calls made for one span before the read stops")
	flags.DurationVar(&cfg.retryPause, "retry-pause", 30*time.Second, "the pause after a failed call, doubled after each")
	flags.DurationVar(&cfg.pagePace, "page-pace", time.Second, "the least time one entries.list page of 1,000 entries may take")
	flags.BoolVar(&cfg.dryRun, "dry-run", false, "print each read's filter and first call, and read nothing")
	flags.StringVar(&countHour, "count-hour", "", "count the masking read's entries in the hour from this RFC 3339 time, print the day's estimate, and write nothing")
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
	for name, value := range map[string]struct {
		text string
		into *time.Time
	}{
		"-from": {from, &cfg.from}, "-to": {to, &cfg.to}, "-day-from": {dayFrom, &cfg.dayFrom}, "-day-to": {dayTo, &cfg.dayTo}, "-count-hour": {countHour, &cfg.countHour},
	} {
		if value.text == "" && name == "-count-hour" {
			continue
		}
		parsed, err := time.Parse(time.RFC3339, value.text)
		if err != nil {
			return problem("%s: %v", name, err)
		}
		*value.into = parsed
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
	case !cfg.from.Before(cfg.to) || !cfg.dayFrom.Before(cfg.dayTo) || cfg.split <= 0 || cfg.attempts <= 0:
		return problem("-from must be before -to, -day-from before -day-to, and -split and -attempts positive")
	}
	var err error
	if !cfg.countHour.IsZero() {
		err = countMasking(ctx, cfg, stderr)
	} else {
		err = copyLogs(ctx, cfg, stderr)
	}
	if err != nil {
		fmt.Fprintf(stderr, "fanout-pastday logs: %v\n", err)
		return 1
	}
	return 0
}

// filter is the Logging filter of read over [from, to): standard error of the listener's
// containers, each named by its namespace and container, and the lines of read's message.
func (cfg logCopy) filter(read logRead, from, to time.Time) string {
	workloads := make([]string, len(cfg.containers))
	for i, c := range cfg.containers {
		workloads[i] = fmt.Sprintf("(resource.labels.namespace_name=%q AND resource.labels.container_name=%q)", c.namespace, c.name)
	}
	parts := []string{
		`resource.type="k8s_container"`,
		fmt.Sprintf("logName=%q", "projects/"+cfg.project+"/logs/stderr"),
		"(" + strings.Join(workloads, " OR ") + ")",
	}
	if read.msg != "" {
		parts = append(parts, fmt.Sprintf("jsonPayload.msg=%q", read.msg))
	}
	return strings.Join(append(parts,
		fmt.Sprintf("timestamp>=%q", from.UTC().Format(time.RFC3339)),
		fmt.Sprintf("timestamp<%q", to.UTC().Format(time.RFC3339)),
	), " AND ")
}

func (cfg logCopy) args(read logRead, from, to time.Time) []string {
	projection := lineProjection
	if read.masking {
		projection = maskingProjection
	}
	return []string{"logging", "read", cfg.filter(read, from, to), "--project=" + cfg.project, "--order=asc", "--format=" + projection}
}

func (cfg logCopy) path(read logRead, from time.Time) string {
	return filepath.Join(cfg.out, fmt.Sprintf("%s-%s.jsonl", read.name, from.UTC().Format("2006-01-02T15-04-05Z")))
}

func (cfg logCopy) bounds(read logRead) (time.Time, time.Time) {
	if read.masking {
		return cfg.dayFrom, cfg.dayTo
	}
	return cfg.from, cfg.to
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// copyLogs makes each read, one span of cfg.split at a time, into one file a span; a span whose
// file exists is read already.
func copyLogs(ctx context.Context, cfg logCopy, stderr io.Writer) error {
	if cfg.dryRun {
		for _, read := range cfg.reads {
			from, to := cfg.bounds(read)
			fmt.Fprintf(stderr, "%s filter:\n  %s\n%s first call:\n  %s %q\n", read.name, cfg.filter(read, from, to),
				read.name, cfg.gcloud, cfg.args(read, from, earlier(from.Add(cfg.split), to)))
		}
		return nil
	}
	if err := os.MkdirAll(cfg.out, 0o755); err != nil {
		return err
	}
	for _, read := range cfg.reads {
		first, last := cfg.bounds(read)
		for from := first; from.Before(last); from = from.Add(cfg.split) {
			to := earlier(from.Add(cfg.split), last)
			path := cfg.path(read, from)
			if _, err := os.Stat(path); err == nil {
				continue
			}
			started := time.Now()
			var data []byte
			rows, err := cfg.withRetries(ctx, read, from, to, stderr, func(out []byte, n int) { data = out })
			if err != nil {
				return err
			}
			if err := writeAtomic(path, data); err != nil {
				return err
			}
			fmt.Fprintf(stderr, "fanout-pastday logs: %s %s..%s: %d entries in %s\n", read.name,
				from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339), rows, time.Since(started).Round(time.Second))
		}
	}
	return nil
}

// countMasking reads the masking read's entries over one hour and prints their count and what the
// day's read costs at Logging's limit of 60 entries.list calls a minute of 1,000 entries each.
func countMasking(ctx context.Context, cfg logCopy, stderr io.Writer) error {
	read := logReads[slices.IndexFunc(logReads, func(read logRead) bool { return read.masking })]
	started := time.Now()
	rows, err := cfg.withRetries(ctx, read, cfg.countHour, cfg.countHour.Add(time.Hour), stderr, func([]byte, int) {})
	if err != nil {
		return err
	}
	day := float64(rows) * cfg.dayTo.Sub(cfg.dayFrom).Hours()
	fmt.Fprintf(stderr, "fanout-pastday logs: masking %s..+1h: %d entries in %s; the day at this rate: about %.0f entries, at least %s of entries.list calls\n",
		cfg.countHour.UTC().Format(time.RFC3339), rows, time.Since(started).Round(time.Second), day,
		(time.Duration(day / 1000 / 60 * float64(time.Minute))).Round(time.Minute))
	return nil
}

// withRetries runs read's gcloud call over [from, to) up to cfg.attempts times and hands the
// projected rows of the call that answered to keep, once the call has taken its pages' pace.
func (cfg logCopy) withRetries(ctx context.Context, read logRead, from, to time.Time, stderr io.Writer, keep func([]byte, int)) (int, error) {
	pause := cfg.retryPause
	for attempt := 1; ; attempt++ {
		started := time.Now()
		data, rows, err := cfg.readSpan(ctx, read, from, to)
		if err == nil {
			keep(data, rows)
			if wait := time.Duration(rows/1000+1)*cfg.pagePace - time.Since(started); wait > 0 {
				select {
				case <-ctx.Done():
					return 0, ctx.Err()
				case <-time.After(wait):
				}
			}
			return rows, nil
		}
		span := from.UTC().Format(time.RFC3339) + ".." + to.UTC().Format(time.RFC3339)
		if ctx.Err() != nil || attempt == cfg.attempts {
			return 0, fmt.Errorf("%s %s: %w", read.name, span, err)
		}
		fmt.Fprintf(stderr, "fanout-pastday logs: %s %s: attempt %d failed, again in %s: %v\n", read.name, span, attempt, pause, err)
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(pause):
		}
		pause *= 2
	}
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

// readSpan runs one gcloud call and returns the rows of its entries.
func (cfg logCopy) readSpan(ctx context.Context, read logRead, from, to time.Time) ([]byte, int, error) {
	cmd := exec.CommandContext(ctx, cfg.gcloud, cfg.args(read, from, to)...)
	cmd.Env = gcloudEnv(cfg.credentialFile)
	var errOut bytes.Buffer
	cmd.Stderr = &errOut
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, 0, err
	}
	if err := cmd.Start(); err != nil {
		return nil, 0, err
	}
	data, rows, decodeErr := projectEntries(stdout, read)
	_, _ = io.Copy(io.Discard, stdout)
	if err := cmd.Wait(); err != nil {
		return nil, 0, fmt.Errorf("%s: %w: %s", cfg.gcloud, err, strings.TrimSpace(errOut.String()))
	}
	if decodeErr != nil {
		return nil, 0, decodeErr
	}
	return data, rows, nil
}

// projectEntries reads gcloud's JSON array of entries and returns each as read's row, one line
// each.
func projectEntries(r io.Reader, read logRead) ([]byte, int, error) {
	decoder := json.NewDecoder(r)
	token, err := decoder.Token()
	if errors.Is(err, io.EOF) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("gcloud printed no JSON: %w", err)
	}
	if delim, ok := token.(json.Delim); !ok || delim != '[' {
		return nil, 0, fmt.Errorf("gcloud printed %v, not a JSON array", token)
	}
	var data bytes.Buffer
	rows := 0
	for decoder.More() {
		var entry struct {
			Timestamp time.Time `json:"timestamp"`
			Resource  struct {
				Labels struct {
					NamespaceName string `json:"namespace_name"`
					PodName       string `json:"pod_name"`
					ContainerName string `json:"container_name"`
				} `json:"labels"`
			} `json:"resource"`
			JSONPayload struct {
				SessionID string          `json:"session_id"`
				Topics    json.RawMessage `json:"topics"`
			} `json:"jsonPayload"`
		}
		if err := decoder.Decode(&entry); err != nil {
			return nil, 0, fmt.Errorf("gcloud printed an entry that is no JSON object: %w", err)
		}
		var row any = maskingRow{Timestamp: entry.Timestamp.UTC(), Pod: entry.Resource.Labels.PodName}
		if !read.masking {
			line := logRow{
				Timestamp: entry.Timestamp.UTC(), Namespace: entry.Resource.Labels.NamespaceName, Pod: entry.Resource.Labels.PodName,
				Container: entry.Resource.Labels.ContainerName, SessionID: entry.JSONPayload.SessionID,
			}
			if read.name != "reaped" {
				line.Topics = entry.JSONPayload.Topics
				if len(line.Topics) == 0 {
					line.Topics = json.RawMessage("null")
				}
			}
			row = line
		}
		if err := appendLine(&data, row); err != nil {
			return nil, 0, err
		}
		rows++
	}
	if _, err := decoder.Token(); err != nil {
		return nil, 0, fmt.Errorf("gcloud's JSON array did not end: %w", err)
	}
	return data.Bytes(), rows, nil
}
