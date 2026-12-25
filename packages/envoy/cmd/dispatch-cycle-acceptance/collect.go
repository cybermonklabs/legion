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
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
)

// readDSNVariable names the environment variable that holds the read login's database URL, so the
// URL, which can hold a password, is in no process's arguments.
const readDSNVariable = "CYCLE_ACCEPTANCE_READ_DATABASE_URL"

// The Cloud Monitoring series collect reads.
const (
	xidMetric  = "cloudsql.googleapis.com/database/postgresql/transaction_id_count"
	diskMetric = "cloudsql.googleapis.com/database/disk/bytes_used"
	walMetric  = "cloudsql.googleapis.com/database/postgresql/write_ahead_log/written_bytes_count"
)

// identifiedKinds are the search kinds whose meaning statement of the present walks a graph of
// embeddings, each with the embeddings kind of that graph's predicate.
var identifiedKinds = []struct{ kind, embeddingsKind string }{
	{"issue", "issue"}, {"ask", "ask_part"}, {"message", "message_block"},
}

// collectOptions are collect's flags. Every private name is one of them, with no default.
type collectOptions struct {
	output, project, instance, database, table, logFilter, instanceLogFilter string
	apiURL, apiTokenFile, copyRun, release, deployAt, accessTokenFile        string
	searchWords, dispatchLogin                                               string
	deadline, watchInterval, poll                                            time.Duration
}

func collectFlags(flags *flag.FlagSet) *collectOptions {
	o := &collectOptions{}
	flags.StringVar(&o.project, "project", "", "collect: the Google Cloud project of the instance and the logs (required)")
	flags.StringVar(&o.instance, "instance", "", "collect: the Cloud SQL instance's id (required)")
	flags.StringVar(&o.database, "database", "dispatch", "collect: the database the server serves")
	flags.StringVar(&o.dispatchLogin, "dispatch-login", "dispatch", "collect: the server's database login, whose freeze's relations the daily ages read")
	flags.StringVar(&o.table, "table", "public.embeddings", "collect: the named table whose first cycle the record follows")
	flags.StringVar(&o.logFilter, "log-filter", "", "collect: the Cloud Logging filter of the server's own lines (required)")
	flags.StringVar(&o.instanceLogFilter, "instance-log-filter", "", "collect: the Cloud Logging filter of the instance's PostgreSQL log (required)")
	flags.StringVar(&o.apiURL, "api-url", "", "collect: the Dispatch server's base URL (required)")
	flags.StringVar(&o.apiTokenFile, "api-token-file", "", "collect: a file holding a bearer token for the Dispatch API (required)")
	flags.StringVar(&o.copyRun, "copy-run", "", "collect: cf-cycle-copy's run under the same build setting, a JSON file of its measured durations (required)")
	flags.StringVar(&o.release, "release", "", "collect: the commit of the release that holds R5 to R10 (required)")
	flags.StringVar(&o.deployAt, "deploy-at", "", "collect: when that release first served, RFC 3339 (required)")
	flags.StringVar(&o.accessTokenFile, "access-token-file", "", "collect: a Google access token file; without it the metadata server's token")
	flags.StringVar(&o.searchWords, "search-words", "index upkeep", "collect: the words of each identified search after the window")
	flags.DurationVar(&o.watchInterval, "watch-interval", 12*time.Second, "collect: one interval of a release's lock watch of a concurrent build")
	flags.DurationVar(&o.poll, "poll", time.Minute, "collect: how often collect reads the server's lines while it waits")
	return o
}

func (o collectOptions) validate() error {
	var missing []string
	for _, flag := range []struct{ name, value string }{
		{"--output", o.output}, {"--project", o.project}, {"--instance", o.instance}, {"--log-filter", o.logFilter},
		{"--instance-log-filter", o.instanceLogFilter}, {"--api-url", o.apiURL}, {"--api-token-file", o.apiTokenFile},
		{"--copy-run", o.copyRun}, {"--release", o.release}, {"--deploy-at", o.deployAt}, {"--table", o.table}, {"--database", o.database},
		{"--dispatch-login", o.dispatchLogin},
	} {
		if strings.TrimSpace(flag.value) == "" {
			missing = append(missing, flag.name)
		}
	}
	if o.deadline <= 0 {
		missing = append(missing, "--deadline")
	}
	if len(missing) > 0 {
		return fmt.Errorf("collect requires %s", strings.Join(missing, ", "))
	}
	if _, err := time.Parse(time.RFC3339, o.deployAt); err != nil {
		return fmt.Errorf("--deploy-at must be an RFC 3339 time: %w", err)
	}
	if o.watchInterval <= 0 || o.poll <= 0 {
		return errors.New("collect requires a positive --watch-interval and --poll")
	}
	return nil
}

// logEntry is one Cloud Logging entry: its time, the pod that wrote it where a pod did, and its
// text, the textPayload or the jsonPayload as JSON.
type logEntry struct {
	Timestamp time.Time `json:"timestamp"`
	Pod       string    `json:"pod"`
	Text      string    `json:"text"`
}

// google reads Cloud Logging and Cloud Monitoring as the process's Google identity.
type google struct {
	client                      *http.Client
	monitoringBase, loggingBase string
	token                       func() (string, error)
}

// newGoogle reads Google's APIs with the token of tokenFile, or of the metadata server's identity.
func newGoogle(tokenFile string) google {
	client := &http.Client{Timeout: time.Minute}
	g := google{client: client, monitoringBase: "https://monitoring.googleapis.com", loggingBase: "https://logging.googleapis.com"}
	g.token = func() (string, error) {
		if tokenFile != "" {
			raw, err := os.ReadFile(tokenFile)
			return strings.TrimSpace(string(raw)), err
		}
		request, err := http.NewRequest(http.MethodGet, "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token", nil)
		if err != nil {
			return "", err
		}
		request.Header.Set("Metadata-Flavor", "Google")
		response, err := client.Do(request)
		if err != nil {
			return "", fmt.Errorf("read the metadata server's token: %w", err)
		}
		defer response.Body.Close()
		var token struct {
			AccessToken string `json:"access_token"`
		}
		if err := json.NewDecoder(response.Body).Decode(&token); err != nil || token.AccessToken == "" {
			return "", fmt.Errorf("read the metadata server's token: status %d", response.StatusCode)
		}
		return token.AccessToken, nil
	}
	return g
}

// do sends one request with the identity's token and decodes a 200 answer into out.
func (g google) do(ctx context.Context, method, endpoint string, body, out any) error {
	token, err := g.token()
	if err != nil {
		return err
	}
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := g.client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		return err
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %d: %.300s", strings.SplitN(endpoint, "?", 2)[0], response.StatusCode, raw)
	}
	return json.Unmarshal(raw, out)
}

// deltaSeries reads the delta points of the series filter names from from to to, each an hour's
// sum, oldest first.
func (g google) deltaSeries(ctx context.Context, project, filter string, from, to time.Time) ([]XIDPoint, error) {
	var points []XIDPoint
	for token := ""; ; {
		query := url.Values{"filter": {filter}, "interval.startTime": {from.UTC().Format(time.RFC3339)},
			"interval.endTime": {to.UTC().Format(time.RFC3339)}, "aggregation.alignmentPeriod": {"3600s"},
			"aggregation.perSeriesAligner": {"ALIGN_SUM"}, "aggregation.crossSeriesReducer": {"REDUCE_SUM"}}
		if token != "" {
			query.Set("pageToken", token)
		}
		var page struct {
			TimeSeries []struct {
				Points []struct {
					Interval struct {
						StartTime time.Time `json:"startTime"`
						EndTime   time.Time `json:"endTime"`
					} `json:"interval"`
					Value struct {
						Int64Value  string   `json:"int64Value"`
						DoubleValue *float64 `json:"doubleValue"`
					} `json:"value"`
				} `json:"points"`
			} `json:"timeSeries"`
			NextPageToken string `json:"nextPageToken"`
		}
		endpoint := g.monitoringBase + "/v3/projects/" + url.PathEscape(project) + "/timeSeries?" + query.Encode()
		if err := g.do(ctx, http.MethodGet, endpoint, nil, &page); err != nil {
			return nil, err
		}
		for _, series := range page.TimeSeries {
			for _, point := range series.Points {
				value, err := strconv.ParseInt(point.Value.Int64Value, 10, 64)
				if point.Value.DoubleValue != nil {
					value, err = int64(*point.Value.DoubleValue), nil
				}
				if err != nil {
					return nil, fmt.Errorf("a point of %s holds no number: %w", filter, err)
				}
				start := point.Interval.StartTime
				if start.IsZero() || start.Equal(point.Interval.EndTime) {
					start = point.Interval.EndTime.Add(-time.Hour)
				}
				points = append(points, XIDPoint{Start: start.UTC(), End: point.Interval.EndTime.UTC(), Value: value})
			}
		}
		if token = page.NextPageToken; token == "" {
			break
		}
	}
	sort.SliceStable(points, func(i, j int) bool { return points[i].Start.Before(points[j].Start) })
	return points, nil
}

// gaugeSeries reads the hourly mean of the gauge series filter names, oldest first.
func (g google) gaugeSeries(ctx context.Context, project, filter string, from, to time.Time) ([]SeriesPoint, error) {
	var points []SeriesPoint
	for token := ""; ; {
		query := url.Values{"filter": {filter}, "interval.startTime": {from.UTC().Format(time.RFC3339)},
			"interval.endTime": {to.UTC().Format(time.RFC3339)}, "aggregation.alignmentPeriod": {"3600s"},
			"aggregation.perSeriesAligner": {"ALIGN_MEAN"}}
		if token != "" {
			query.Set("pageToken", token)
		}
		var page struct {
			TimeSeries []struct {
				Points []struct {
					Interval struct {
						EndTime time.Time `json:"endTime"`
					} `json:"interval"`
					Value struct {
						Int64Value  string   `json:"int64Value"`
						DoubleValue *float64 `json:"doubleValue"`
					} `json:"value"`
				} `json:"points"`
			} `json:"timeSeries"`
			NextPageToken string `json:"nextPageToken"`
		}
		endpoint := g.monitoringBase + "/v3/projects/" + url.PathEscape(project) + "/timeSeries?" + query.Encode()
		if err := g.do(ctx, http.MethodGet, endpoint, nil, &page); err != nil {
			return nil, err
		}
		for _, series := range page.TimeSeries {
			for _, point := range series.Points {
				value, _ := strconv.ParseInt(point.Value.Int64Value, 10, 64)
				if point.Value.DoubleValue != nil {
					value = int64(*point.Value.DoubleValue)
				}
				points = append(points, SeriesPoint{At: point.Interval.EndTime.UTC(), Value: value})
			}
		}
		if token = page.NextPageToken; token == "" {
			break
		}
	}
	sort.SliceStable(points, func(i, j int) bool { return points[i].At.Before(points[j].At) })
	return points, nil
}

// entries reads every Cloud Logging entry filter names from from to to, oldest first.
func (g google) entries(ctx context.Context, project, filter string, from, to time.Time) ([]logEntry, error) {
	full := fmt.Sprintf("(%s) AND timestamp >= %q AND timestamp < %q", filter, from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339))
	var entries []logEntry
	for token := ""; ; {
		body := map[string]any{"resourceNames": []string{"projects/" + project}, "filter": full, "orderBy": "timestamp asc", "pageSize": 1000}
		if token != "" {
			body["pageToken"] = token
		}
		var page struct {
			Entries []struct {
				Timestamp   time.Time       `json:"timestamp"`
				TextPayload string          `json:"textPayload"`
				JSONPayload json.RawMessage `json:"jsonPayload"`
				Resource    struct {
					Labels map[string]string `json:"labels"`
				} `json:"resource"`
			} `json:"entries"`
			NextPageToken string `json:"nextPageToken"`
		}
		if err := g.do(ctx, http.MethodPost, g.loggingBase+"/v2/entries:list", body, &page); err != nil {
			return nil, err
		}
		for _, entry := range page.Entries {
			text := entry.TextPayload
			if text == "" && len(entry.JSONPayload) > 0 {
				text = string(entry.JSONPayload)
			}
			entries = append(entries, logEntry{Timestamp: entry.Timestamp.UTC(), Pod: entry.Resource.Labels["pod_name"], Text: text})
		}
		if token = page.NextPageToken; token == "" {
			return entries, nil
		}
	}
}

// logfmtField is one key=value of a slog text line, its value bare or quoted with Go's escapes.
var logfmtField = regexp.MustCompile(`([A-Za-z0-9_.]+)=("(?:[^"\\]|\\.)*"|\S*)`)

// parseServerLine reads one line of the server's slog text handler: its time, level and message,
// and each other field. A line without a time, a level and a message is none.
func parseServerLine(text string) (ServerLine, bool) {
	line := ServerLine{Fields: map[string]string{}}
	for _, match := range logfmtField.FindAllStringSubmatch(strings.TrimSpace(text), -1) {
		value := match[2]
		if strings.HasPrefix(value, `"`) {
			unquoted, err := strconv.Unquote(value)
			if err != nil {
				return ServerLine{}, false
			}
			value = unquoted
		}
		switch match[1] {
		case "time":
			at, err := time.Parse(time.RFC3339Nano, value)
			if err != nil {
				return ServerLine{}, false
			}
			line.At = at.UTC()
		case "level":
			line.Level = value
		case "msg":
			line.Message = value
		default:
			line.Fields[match[1]] = value
		}
	}
	if line.At.IsZero() || line.Level == "" || line.Message == "" {
		return ServerLine{}, false
	}
	return line, true
}

// wraparoundLine is PostgreSQL's log of an automatic vacuum to prevent wraparound: the relation it
// names, <database>.<schema>.<table>, and the elapsed seconds of its system usage.
var (
	wraparoundLine = regexp.MustCompile(`automatic aggressive vacuum to prevent wraparound of table "([^".]+)\.([^"]+)"`)
	elapsedSeconds = regexp.MustCompile(`elapsed: ([0-9.]+) s`)
)

// parseWraparound reads a wraparound vacuum of database from one entry of the instance log, written
// at at, its end; its start is at less its elapsed time.
func parseWraparound(at time.Time, text, database string) (Wraparound, bool) {
	match := wraparoundLine.FindStringSubmatch(text)
	if match == nil || match[1] != database {
		return Wraparound{}, false
	}
	elapsed := elapsedSeconds.FindStringSubmatch(text)
	if elapsed == nil {
		return Wraparound{}, false
	}
	seconds, err := strconv.ParseFloat(elapsed[1], 64)
	if err != nil {
		return Wraparound{}, false
	}
	return Wraparound{Relation: match[2], StartedAt: at.Add(-time.Duration(seconds * float64(time.Second))).UTC(), EndedAt: at.UTC(),
		Line: strings.SplitN(text, "\n", 2)[0]}, true
}

// searchHours counts search records by the UTC hour each began in, oldest hour first.
func searchHours(records []searchRecord) []SearchHour {
	byHour := map[time.Time]*SearchHour{}
	steps := map[time.Time]map[string][]int64{}
	for _, record := range records {
		hour := record.SearchedAt.UTC().Truncate(time.Hour)
		counted := byHour[hour]
		if counted == nil {
			counted = &SearchHour{Hour: hour, Steps: map[string]StepTiming{}}
			byHour[hour], steps[hour] = counted, map[string][]int64{}
		}
		counted.Total++
		failed, timedOut := record.Status == "failed", record.Status == "timed_out"
		meaning := record.FallbackReason != nil && *record.FallbackReason == "meaning_timeout"
		if failed {
			counted.Failed++
		}
		if timedOut {
			counted.TimedOut++
		}
		if meaning {
			counted.MeaningTimeout++
		}
		if failed || timedOut || meaning {
			counted.Bad++
		}
		for _, step := range record.Steps {
			steps[hour][step.Name] = append(steps[hour][step.Name], step.US)
		}
	}
	hours := make([]SearchHour, 0, len(byHour))
	for hour, counted := range byHour {
		for name, times := range steps[hour] {
			slices.Sort(times)
			counted.Steps[name] = StepTiming{Count: int64(len(times)), P50US: percentile(times, 0.5), P90US: percentile(times, 0.9), MaxUS: times[len(times)-1]}
		}
		hours = append(hours, *counted)
	}
	sort.Slice(hours, func(i, j int) bool { return hours[i].Hour.Before(hours[j].Hour) })
	return hours
}

// percentile is the nearest-rank percentile q of sorted.
func percentile(sorted []int64, q float64) int64 {
	rank := int(float64(len(sorted))*q+0.999999) - 1
	return sorted[min(max(rank, 0), len(sorted)-1)]
}

// releasesOf finds each release in the server's log: each revision the server's receipt lines name,
// applied at its first line, each failed migration of a pod that names no revision, and each wait
// of a migration on a maintenance backend, the canceller's give-way line or the migration's own
// spent wait.
func releasesOf(entries []logEntry) []Release {
	sorted := slices.Clone(entries)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Timestamp.Before(sorted[j].Timestamp) })
	podRelease := map[string]string{}
	var releases []Release
	index := map[string]int{}
	for _, entry := range sorted {
		var receipt struct {
			Msg      string `json:"msg"`
			Revision string `json:"revision"`
		}
		if json.Unmarshal([]byte(entry.Text), &receipt) != nil || receipt.Msg != "github_native_cost_receipt" || receipt.Revision == "" {
			continue
		}
		podRelease[entry.Pod] = receipt.Revision
		if _, seen := index[receipt.Revision]; !seen {
			index[receipt.Revision] = len(releases)
			releases = append(releases, Release{Commit: receipt.Revision, AppliedAt: entry.Timestamp, Outcome: "applied", Lines: []string{entry.Text}})
		}
	}
	for _, entry := range sorted {
		line, ok := parseServerLine(entry.Text)
		if !ok {
			continue
		}
		at := -1
		if revision, known := podRelease[entry.Pod]; known {
			at = index[revision]
		}
		switch {
		case line.Message == "dispatch: migrate database" && line.Level == "ERROR":
			if at < 0 {
				index["pod "+entry.Pod] = len(releases)
				releases = append(releases, Release{Commit: "unknown revision of pod " + entry.Pod, AppliedAt: entry.Timestamp})
				at = len(releases) - 1
			}
			releases[at].Outcome = "failed"
			releases[at].Lines = append(releases[at].Lines, entry.Text)
		case line.Message == indexupkeep.LineGaveWay && at >= 0:
			releases[at].Waits = append(releases[at].Waits, Wait{At: line.At, Waiter: line.Fields["to"], Blocker: line.Fields["application"], Maintenance: true})
			releases[at].Lines = append(releases[at].Lines, entry.Text)
		case strings.HasPrefix(line.Message, "pgmigrate: ") && strings.Contains(line.Message, "gave up waiting for a lock") && at >= 0:
			spent, _ := time.ParseDuration(line.Fields["spent"])
			reason := line.Fields["reason"]
			blocker := ""
			if start := strings.Index(reason, "dispatch-maintenance:"); start >= 0 {
				blocker = strings.FieldsFunc(reason[start:], func(r rune) bool { return r == ' ' || r == ',' || r == ')' || r == ';' })[0]
			}
			releases[at].Waits = append(releases[at].Waits, Wait{At: line.At, Waiter: line.Fields["name"], Blocker: blocker, Maintenance: blocker != "", Waited: Duration(spent)})
			releases[at].Lines = append(releases[at].Lines, entry.Text)
		}
	}
	return releases
}

// measurePlatform measures the platform factor from the cycle's rebuilds: production's rebuild
// window, from the cycle's start to the last rebuild's end, over the copy's, and the spec Design's
// estimate at that factor against deadline.
func measurePlatform(c cycle, rebuilt []rebuild, copy CopyRun, deadline time.Duration) (Platform, error) {
	if len(rebuilt) == 0 {
		return Platform{}, errors.New("the cycle holds no completed rebuild")
	}
	if copy.RebuildWindow <= 0 {
		return Platform{}, errors.New("the copy's run names no rebuild window")
	}
	window := rebuilt[len(rebuilt)-1].line.At.Sub(c.Start)
	workers, _ := strconv.Atoi(rebuilt[0].line.Fields["workers"])
	p := Platform{BuildSetting: BuildSetting{Workers: workers, Memory: rebuilt[0].line.Fields["memory"]}, RebuildWindow: Duration(window),
		Copy: copy, Deadline: Duration(deadline)}
	if c.End != nil {
		p.Cycle = Duration(c.End.Sub(c.Start))
	}
	p.Factor = float64(window) / float64(copy.RebuildWindow)
	estimate := cycleEstimate(p.Factor, copy)
	p.Estimate, p.EstimatePassesDeadline = Duration(estimate), estimate > deadline
	p.Note = fmt.Sprintf("at f = %.3f the estimate of the cycle is %s, within the deadline of %s", p.Factor, estimate.Round(time.Second), deadline)
	if p.EstimatePassesDeadline {
		p.Note = fmt.Sprintf("at f = %.3f the estimate of the cycle is %s, past the deadline of %s: set the deadline and the build setting (%d workers, %s) again",
			p.Factor, estimate.Round(time.Second), deadline, workers, p.BuildSetting.Memory)
	}
	return p, nil
}

// collectState is what collect has read so far, kept beside the record so a collect that stopped
// goes on from it.
type collectState struct {
	DueAt      *time.Time   `json:"due_at"`
	CycleStart *time.Time   `json:"cycle_start"`
	CycleEnd   *time.Time   `json:"cycle_end"`
	Ages       Ages         `json:"ages"`
	SharedAges Ages         `json:"shared_ages"`
	Activity   Activity     `json:"activity"`
	IndexScans IndexScans   `json:"index_scans"`
	Statements []Statement  `json:"statements"`
	Lines      []ServerLine `json:"lines"`
	LinesTo    time.Time    `json:"lines_to"`
}

const fileState = "collect-state.json"

// collector is one collect's state.
type collector struct {
	o        collectOptions
	out      io.Writer
	read     reader
	pool     *pgxpool.Pool
	google   google
	api      apiClient
	state    collectState
	deployAt time.Time
}

// runCollect follows the cycle from the deploy until one hour after its end, or until its deadline,
// taking the readings cf-production names when it names them, then reads everything a reading
// after the window may take, and writes the record. A collect that stops goes on from its state
// file when started again on the same --output.
func runCollect(ctx context.Context, o collectOptions, stdout io.Writer) error {
	dsn := os.Getenv(readDSNVariable)
	if dsn == "" {
		return fmt.Errorf("%s must hold the read login's database URL", readDSNVariable)
	}
	token, err := os.ReadFile(o.apiTokenFile)
	if err != nil {
		return fmt.Errorf("read --api-token-file: %w", err)
	}
	if err := os.MkdirAll(o.output, 0o700); err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return errors.New("the read login's database URL does not open")
	}
	defer pool.Close()
	deployAt, _ := time.Parse(time.RFC3339, o.deployAt)
	c := &collector{o: o, out: stdout, pool: pool, google: newGoogle(o.accessTokenFile), deployAt: deployAt.UTC(),
		api: apiClient{base: strings.TrimSuffix(o.apiURL, "/"), token: strings.TrimSpace(string(token))}}
	if raw, err := os.ReadFile(filepath.Join(o.output, fileState)); err == nil {
		if err := json.Unmarshal(raw, &c.state); err != nil {
			return fmt.Errorf("read %s: %w", fileState, err)
		}
	}
	c.read = reader{q: pool, log: &statementLog{statements: c.state.Statements}, login: o.dispatchLogin}
	if c.state.LinesTo.IsZero() {
		c.state.LinesTo = c.deployAt
	}
	if err := c.follow(ctx); err != nil {
		return err
	}
	return c.finish(ctx)
}

func (c *collector) say(format string, args ...any) {
	fmt.Fprintf(c.out, "%s "+format+"\n", append([]any{time.Now().UTC().Format(time.RFC3339)}, args...)...)
}

// save writes the state file.
func (c *collector) save() error {
	c.state.Statements = c.read.log.all()
	return writeJSON(filepath.Join(c.o.output, fileState), c.state)
}

// follow takes the readings of the acceptance as it runs: each UTC day's ages and activity, the
// cycle's due time until its first rebuild, and idx_scan of the table's indexes at the window's
// start, each hour and its end. It returns at the window's end, or at the deadline of a cycle that
// has not ended.
func (c *collector) follow(ctx context.Context) error {
	lastScan := time.Time{}
	if n := len(c.state.IndexScans.Readings); n > 0 {
		lastScan = c.state.IndexScans.Readings[n-1].ReadAt
	}
	for {
		now := time.Now().UTC()
		if err := c.daily(ctx, now); err != nil {
			return err
		}
		if err := c.readLines(ctx, now); err != nil {
			return err
		}
		if c.state.CycleStart == nil {
			due, err := c.read.cycleDue(ctx, c.o.table)
			if err != nil {
				return err
			}
			if due != nil {
				c.state.DueAt = due
			}
		}
		c.markCycle()
		if c.state.CycleStart != nil {
			windowEnd := time.Time{}
			if c.state.CycleEnd != nil {
				windowEnd = c.state.CycleEnd.Add(trafficTail)
			}
			if lastScan.IsZero() || now.Sub(lastScan) >= time.Hour || (!windowEnd.IsZero() && !now.Before(windowEnd)) {
				purpose := "idx_scan each hour"
				if lastScan.IsZero() {
					purpose = "idx_scan at the window's start"
				}
				if !windowEnd.IsZero() && !now.Before(windowEnd) {
					purpose = "idx_scan at the window's end"
				}
				readings, err := c.read.indexScans(ctx, purpose, c.o.table)
				if err != nil {
					return err
				}
				c.state.IndexScans.Readings = append(c.state.IndexScans.Readings, readings...)
				lastScan = now
				c.say("reading=%q indexes=%d", purpose, len(readings))
				if purpose == "idx_scan at the window's end" {
					return c.save()
				}
			}
		}
		if c.state.DueAt != nil && c.state.CycleEnd == nil && !now.Before(c.state.DueAt.Add(c.o.deadline)) {
			c.say("deadline=%s the cycle has not ended", c.state.DueAt.Add(c.o.deadline).Format(time.RFC3339))
			return c.save()
		}
		if err := c.save(); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(c.o.poll):
		}
	}
}

// daily takes the day's catalog read of ages and its read of legion_read.activity(), once each UTC
// day.
func (c *collector) daily(ctx context.Context, now time.Time) error {
	day := now.Truncate(24 * time.Hour)
	if slices.ContainsFunc(c.state.Ages.Readings, func(r AgeReading) bool { return !r.ReadAt.Before(day) }) {
		return nil
	}
	ages, shared, err := c.read.ages(ctx)
	if err != nil {
		return err
	}
	activity, err := c.read.activity(ctx)
	if err != nil {
		return err
	}
	if activity == nil {
		return errors.New("the read login reads no legion_read.activity()")
	}
	c.state.Ages.Readings = append(c.state.Ages.Readings, ages...)
	c.state.SharedAges.Readings = append(c.state.SharedAges.Readings, shared...)
	c.state.Activity.Reads = append(c.state.Activity.Reads, *activity)
	c.say("reading=daily relations=%d shared=%d sessions=%d", len(ages), len(shared), len(activity.Rows))
	return nil
}

// readLines reads the server's lines from where the last read ended to now.
func (c *collector) readLines(ctx context.Context, now time.Time) error {
	// The read takes the lines of the kept messages alone; kept decides each exactly.
	filter := "(" + c.o.logFilter + `) AND (textPayload:"index upkeep" OR textPayload:"HNSW freeze" OR textPayload:"freeze oldest relation" OR textPayload:"database gauge failing")`
	entries, err := c.google.entries(ctx, c.o.project, filter, c.state.LinesTo, now)
	if err != nil {
		return fmt.Errorf("read the server's lines: %w", err)
	}
	for _, entry := range entries {
		if line, ok := parseServerLine(entry.Text); ok && kept(line.Message) {
			c.state.Lines = append(c.state.Lines, line)
		}
	}
	c.state.LinesTo = now
	return nil
}

// kept reports whether a line of message is one the record keeps: the index upkeep's and the
// freeze's.
func kept(message string) bool {
	return strings.HasPrefix(message, "dispatch: index upkeep") || message == indexupkeep.LineGaugeFailing ||
		strings.HasPrefix(message, "dispatch: HNSW freeze") || message == hnswfreeze.OldestRelationMessage
}

// markCycle reads the cycle's start and end from the lines read so far.
func (c *collector) markCycle() {
	if c.state.DueAt == nil {
		return
	}
	record := &Record{Meta: &Meta{Table: c.o.table, CycleDueAt: *c.state.DueAt}, ServerLines: &ServerLines{Lines: c.state.Lines}}
	cy, ok := deriveCycle(record)
	if !ok {
		return
	}
	if c.state.CycleStart == nil {
		start := cy.Start
		c.state.CycleStart = &start
		c.say("cycle=started at=%s", start.Format(time.RFC3339))
	}
	if cy.End != nil && c.state.CycleEnd == nil {
		end := *cy.End
		c.state.CycleEnd = &end
		c.say("cycle=ended at=%s", end.Format(time.RFC3339))
	}
}

// finish takes what a reading after the window may take, the identified searches and their plans
// among them, and writes the record.
func (c *collector) finish(ctx context.Context) error {
	if c.state.DueAt == nil {
		return errors.New("the record holds no due time of the cycle")
	}
	collected := time.Now().UTC()
	record := &Record{}
	from := c.deployAt
	wraparounds, err := c.wraparounds(ctx, collected)
	if err != nil {
		return err
	}
	shared := map[string]bool{}
	for _, reading := range c.state.SharedAges.Readings {
		shared[reading.Relation] = true
	}
	for _, vacuum := range wraparounds.Vacuums {
		if !shared[vacuum.Relation] && vacuum.StartedAt.Before(c.deployAt) && vacuum.EndedAt.After(from) {
			from = vacuum.EndedAt
		}
	}
	record.Wraparounds = &wraparounds
	record.Meta = &Meta{Check: "cf-production", Table: c.o.table, Release: c.o.release, DeployAt: c.deployAt, From: from,
		CycleDueAt: *c.state.DueAt, WatchInterval: Duration(c.o.watchInterval), CollectedAt: collected}
	record.Ages, record.SharedAges, record.Activity = &c.state.Ages, &c.state.SharedAges, &c.state.Activity
	record.IndexScans = &c.state.IndexScans
	record.ServerLines = &ServerLines{ReadFrom: c.deployAt, ReadTo: c.state.LinesTo, Lines: c.state.Lines}
	if c.state.CycleStart != nil {
		cy := cycle{Start: *c.state.CycleStart, End: c.state.CycleEnd}
		if err := c.afterWindow(ctx, record, cy, collected); err != nil {
			return err
		}
	}
	if err := c.series(ctx, record, from, collected); err != nil {
		return err
	}
	entries, err := c.google.entries(ctx, c.o.project, "("+c.o.logFilter+`) AND (textPayload:"migrate database" OR textPayload:"gave way" OR textPayload:"gave up waiting" OR jsonPayload.msg="github_native_cost_receipt")`, c.deployAt, collected)
	if err != nil {
		return fmt.Errorf("read the releases' lines: %w", err)
	}
	record.Releases = &Releases{Releases: releasesOf(entries)}
	record.Statements = &Statements{Statements: c.read.log.all()}
	if err := writeRecord(c.o.output, record); err != nil {
		return err
	}
	c.say("record=%s", c.o.output)
	return c.save()
}

// wraparounds reads the instance log's wraparound vacuums from a day before the deploy, so one that
// began before it and ran on past it moves the acceptance's start to its end.
func (c *collector) wraparounds(ctx context.Context, to time.Time) (Wraparounds, error) {
	from := c.deployAt.Add(-24 * time.Hour)
	entries, err := c.google.entries(ctx, c.o.project, "("+c.o.instanceLogFilter+`) AND textPayload:"to prevent wraparound"`, from, to)
	if err != nil {
		return Wraparounds{}, fmt.Errorf("read the instance log: %w", err)
	}
	read := Wraparounds{ReadFrom: from, ReadTo: to, Vacuums: []Wraparound{}}
	for _, entry := range entries {
		if vacuum, ok := parseWraparound(entry.Timestamp, entry.Text, c.o.database); ok {
			read.Vacuums = append(read.Vacuums, vacuum)
		}
	}
	return read, nil
}

// afterWindow reads the write counts, the search records and the copy's run, and runs and explains
// the identified searches.
func (c *collector) afterWindow(ctx context.Context, record *Record, cy cycle, collected time.Time) error {
	first := cy.Start.UTC().Truncate(time.Hour)
	last := cy.last(collected).UTC().Truncate(time.Hour).Add(time.Hour)
	baselineFrom, baselineTo := first.Add(-baselineDays*24*time.Hour), first
	present, err := c.read.writeCountsPresent(ctx)
	if err != nil {
		return err
	}
	if present {
		coverage, err := c.read.writeCountsCoverage(ctx, c.o.table)
		if err != nil {
			return err
		}
		hours, err := c.read.writeCounts(ctx, "write counts of the seven days before the cycle and its hours", baselineFrom, last)
		if err != nil {
			return err
		}
		record.WriteCounts = &WriteCounts{CoverageStart: coverage, BaselineFrom: &baselineFrom, BaselineTo: &baselineTo, CycleFrom: first, CycleTo: last, Hours: hours}
	}
	var records []searchRecord
	for from := baselineFrom; from.Before(last); from = from.Add(24 * time.Hour) {
		to := from.Add(24 * time.Hour)
		if to.After(last) {
			to = last
		}
		read, err := c.api.searchRecords(ctx, from, to)
		if err != nil {
			return fmt.Errorf("read the search records from %s: %w", stamp(from), err)
		}
		records = append(records, read...)
	}
	record.Searches = &Searches{BaselineFrom: &baselineFrom, BaselineTo: &baselineTo, CycleFrom: first, CycleTo: last, Hours: searchHours(records)}
	raw, err := os.ReadFile(c.o.copyRun)
	if err != nil {
		return fmt.Errorf("read --copy-run: %w", err)
	}
	var copy CopyRun
	if err := json.Unmarshal(raw, &copy); err != nil {
		return fmt.Errorf("read --copy-run: %w", err)
	}
	rebuilt := rebuildsOf(record, c.o.table, cy.Start, cy.last(collected))
	if platform, err := measurePlatform(cy, rebuilt, copy, c.o.deadline); err == nil {
		record.Platform = &platform
	} else {
		c.say("platform=unmeasured reason=%q", err)
	}
	plans, err := c.identifiedSearches(ctx)
	if err != nil {
		return err
	}
	record.Plans = &Plans{Plans: plans}
	return nil
}

// identifiedSearches runs one search of each kind whose meaning statement walks a graph through the
// API, then reads the executed plan of that statement through the read login. The plan binds as
// its query vector a vector the kind's graph holds, since the API's query vector is the embedder's
// and leaves no copy: the statement, its other arguments and its settings are the search's own, and
// a graph's plan does not depend on the vector's value.
func (c *collector) identifiedSearches(ctx context.Context) ([]Plan, error) {
	var plans []Plan
	for _, kind := range identifiedKinds {
		answer, at, err := c.api.search(ctx, c.o.searchWords, kind.kind, false)
		if err != nil {
			return nil, fmt.Errorf("the identified %s search: %w", kind.kind, err)
		}
		searched, err := c.api.recordOf(ctx, answer.SearchID, at)
		if err != nil {
			return nil, err
		}
		if searched.Embedder == nil {
			return nil, fmt.Errorf("the identified %s search %s read no vector set (shape %q, fallback %v)", kind.kind, answer.SearchID, searched.Shape, searched.FallbackReason)
		}
		var vector string
		if err := c.read.queryRow(ctx, "a vector of the "+kind.kind+" graph to bind as the query vector",
			`select embedding::text from public.embeddings where kind = $1 and model = $2 and embedding is not null limit 1`,
			kind.embeddingsKind, *searched.Embedder).Scan(&vector); err != nil {
			return nil, fmt.Errorf("read a vector of the %s graph: %w", kind.kind, err)
		}
		parsed, err := parseVector(vector)
		if err != nil {
			return nil, err
		}
		explainedAt := time.Now().UTC()
		plan, err := api.ExplainSearch(ctx, c.pool, api.SearchPlanRequest{Words: c.o.searchWords, Kind: kind.kind, Vector: parsed, Embedder: *searched.Embedder})
		c.read.log.recordAt(explainedAt, "executed plan of the identified "+kind.kind+" search", "explain (analyze, format json) "+plan.Statement)
		if err != nil {
			return nil, fmt.Errorf("explain the identified %s search: %w", kind.kind, err)
		}
		plans = append(plans, Plan{Kind: kind.kind, SearchID: answer.SearchID, SearchedAt: searched.SearchedAt, Words: c.o.searchWords,
			Shape: plan.Shape, ExplainedAt: explainedAt, Plan: plan.Plan})
	}
	return plans, nil
}

// parseVector reads pgvector's text form, [1,2,3].
func parseVector(text string) ([]float32, error) {
	fields := strings.Split(strings.Trim(strings.TrimSpace(text), "[]"), ",")
	vector := make([]float32, 0, len(fields))
	for _, field := range fields {
		value, err := strconv.ParseFloat(strings.TrimSpace(field), 32)
		if err != nil {
			return nil, fmt.Errorf("read a vector: %w", err)
		}
		vector = append(vector, float32(value))
	}
	return vector, nil
}

// series reads the transaction IDs assigned, the disk in use and the write-ahead log written, from
// a day before the acceptance's start to its end, so every interval between two readings is
// covered.
func (c *collector) series(ctx context.Context, record *Record, from, to time.Time) error {
	databaseID := fmt.Sprintf(`resource.labels.database_id=%q`, c.o.project+":"+c.o.instance)
	start := from.Add(-24 * time.Hour)
	xids, err := c.google.deltaSeries(ctx, c.o.project, fmt.Sprintf(`metric.type=%q AND metric.labels.action="assigned" AND %s`, xidMetric, databaseID), start, to)
	if err != nil {
		return fmt.Errorf("read the transaction IDs assigned: %w", err)
	}
	record.XIDs = &XIDs{Metric: xidMetric, Action: "assigned", Points: xids}
	disk, err := c.google.gaugeSeries(ctx, c.o.project, fmt.Sprintf(`metric.type=%q AND %s`, diskMetric, databaseID), start, to)
	if err != nil {
		return fmt.Errorf("read the disk in use: %w", err)
	}
	wal, err := c.google.deltaSeries(ctx, c.o.project, fmt.Sprintf(`metric.type=%q AND %s`, walMetric, databaseID), start, to)
	if err != nil {
		return fmt.Errorf("read the write-ahead log written: %w", err)
	}
	record.Growth = &Growth{DiskMetric: diskMetric, Disk: disk, WALMetric: walMetric, WAL: wal}
	return nil
}
