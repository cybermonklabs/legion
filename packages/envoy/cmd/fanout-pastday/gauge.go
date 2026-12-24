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
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// monitoring is a reader of Cloud Monitoring's timeSeries.list, with gcloud's access token.
type monitoring struct {
	gcloud         string
	credentialFile string
	root           string
	client         *http.Client
	project        string
}

func (m *monitoring) flags(flags *flag.FlagSet) {
	flags.StringVar(&m.project, "project", "", "the project whose Cloud Monitoring holds the series (required)")
	flags.StringVar(&m.credentialFile, "credential-file", "", "a credential file gcloud uses in place of its active account")
	flags.StringVar(&m.gcloud, "gcloud", "gcloud", "the gcloud program, which prints the access token")
	flags.StringVar(&m.root, "monitoring-url", "https://monitoring.googleapis.com", "the Cloud Monitoring API's root")
	m.client = &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment}, Timeout: 2 * time.Minute}
}

// series is one time series of a timeSeries.list answer.
type series struct {
	Metric struct {
		Labels map[string]string `json:"labels"`
	} `json:"metric"`
	Resource struct {
		Labels map[string]string `json:"labels"`
	} `json:"resource"`
	Points []struct {
		Interval struct {
			EndTime time.Time `json:"endTime"`
		} `json:"interval"`
		Value struct {
			DoubleValue *float64 `json:"doubleValue"`
			Int64Value  *string  `json:"int64Value"`
		} `json:"value"`
	} `json:"points"`
}

func pointValue(double *float64, int64Value *string) (float64, error) {
	switch {
	case double != nil:
		return *double, nil
	case int64Value != nil:
		value, err := strconv.ParseFloat(*int64Value, 64)
		if err != nil {
			return 0, fmt.Errorf("a point's int64Value %q: %w", *int64Value, err)
		}
		return value, nil
	}
	return 0, errors.New("a point holds neither doubleValue nor int64Value")
}

// list asks timeSeries.list query over [from, to), follows each page, and hands each series to
// each.
func (m *monitoring) list(ctx context.Context, query url.Values, from, to time.Time, each func(series) error) (int, error) {
	token, err := accessToken(ctx, m.gcloud, m.credentialFile)
	if err != nil {
		return 0, err
	}
	query.Set("interval.startTime", from.UTC().Format(time.RFC3339))
	query.Set("interval.endTime", to.UTC().Format(time.RFC3339))
	count := 0
	for {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet,
			strings.TrimSuffix(m.root, "/")+"/v3/projects/"+url.PathEscape(m.project)+"/timeSeries?"+query.Encode(), nil)
		if err != nil {
			return 0, err
		}
		request.Header.Set("Authorization", "Bearer "+token)
		response, err := m.client.Do(request)
		if err != nil {
			return 0, err
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil {
			return 0, err
		}
		if response.StatusCode != http.StatusOK {
			return 0, fmt.Errorf("timeSeries.list answered %s: %s", response.Status, bytes.TrimSpace(body))
		}
		var page struct {
			TimeSeries    []series `json:"timeSeries"`
			NextPageToken string   `json:"nextPageToken"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return 0, fmt.Errorf("timeSeries.list answered no JSON: %w", err)
		}
		for _, s := range page.TimeSeries {
			count++
			if err := each(s); err != nil {
				return 0, err
			}
		}
		if page.NextPageToken == "" {
			return count, nil
		}
		query.Set("pageToken", page.NextPageToken)
	}
}

// eachDay reads [from, to) a day at a time into the file name gives each day; a file that exists
// is read already.
func eachDay(from, to time.Time, out string, name func(day time.Time) string, read func(from, to time.Time) ([]byte, error)) error {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	for day := from; day.Before(to); day = day.Add(24 * time.Hour) {
		path := filepath.Join(out, name(day))
		if _, err := os.Stat(path); err == nil {
			continue
		}
		data, err := read(day, earlier(day.Add(24*time.Hour), to))
		if err != nil {
			return fmt.Errorf("%s: %w", filepath.Base(path), err)
		}
		if err := writeAtomic(path, data); err != nil {
			return err
		}
	}
	return nil
}

func accessToken(ctx context.Context, gcloud, credentialFile string) (string, error) {
	cmd := exec.CommandContext(ctx, gcloud, "auth", "print-access-token")
	cmd.Env = gcloudEnv(credentialFile)
	var errOut bytes.Buffer
	cmd.Stderr = &errOut
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s auth print-access-token: %w: %s", gcloud, err, strings.TrimSpace(errOut.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

func splitList(list string) []string {
	var items []string
	for item := range strings.SplitSeq(list, ",") {
		if item = strings.TrimSpace(item); item != "" {
			items = append(items, item)
		}
	}
	return items
}

func oneOf(values []string) string {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = strconv.Quote(value)
	}
	return "one_of(" + strings.Join(quoted, ",") + ")"
}

func parseBounds(name, from, to string, stderr io.Writer) (time.Time, time.Time, bool) {
	start, err := time.Parse(time.RFC3339, from)
	if err != nil {
		fmt.Fprintf(stderr, "fanout-pastday %s: -from: %v\n", name, err)
		return time.Time{}, time.Time{}, false
	}
	end, err := time.Parse(time.RFC3339, to)
	if err != nil {
		fmt.Fprintf(stderr, "fanout-pastday %s: -to: %v\n", name, err)
		return time.Time{}, time.Time{}, false
	}
	return start, end, true
}

// gaugeCopy is the gauge command's inputs: the gauges each listener pod reports, read raw, one
// file a gauge and day.
type gaugeCopy struct {
	monitoring
	out string
	// gauges are the gauges' names; each is read as the managed Prometheus metric
	// prometheus.googleapis.com/<name>/gauge.
	gauges     []string
	namespaces []string
	from, to   time.Time
}

// gaugeRow is one point of one pod's series, as the read keeps it. Pod is the series' pod label,
// or its instance without the port where it has none, as managed collection names a target.
type gaugeRow struct {
	Gauge     string    `json:"gauge"`
	Time      time.Time `json:"time"`
	Value     float64   `json:"value"`
	Namespace string    `json:"namespace"`
	Pod       string    `json:"pod"`
}

func runGauge(ctx context.Context, args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("fanout-pastday gauge", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var cfg gaugeCopy
	cfg.monitoring.flags(flags)
	var gauges, namespaces, from, to string
	flags.StringVar(&cfg.out, "out", "", "the directory the files go in (required)")
	flags.StringVar(&namespaces, "namespaces", "", "the namespaces of the listener workloads, comma-separated (required)")
	flags.StringVar(&gauges, "gauges", "envoy_active_sessions", "the gauges to read, comma-separated")
	flags.StringVar(&from, "from", "2026-12-19T22:59:00Z", "the start of the read, RFC 3339: the day's 72 hours and the S window before them")
	flags.StringVar(&to, "to", "2026-12-24T00:00:00Z", "the end of the read, RFC 3339, not included")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	var ok bool
	if cfg.from, cfg.to, ok = parseBounds("gauge", from, to, stderr); !ok {
		return 2
	}
	cfg.namespaces, cfg.gauges = splitList(namespaces), splitList(gauges)
	if cfg.project == "" || cfg.out == "" || len(cfg.namespaces) == 0 || len(cfg.gauges) == 0 || !cfg.from.Before(cfg.to) {
		fmt.Fprintln(stderr, "fanout-pastday gauge: -project, -out, -namespaces and -gauges are required, and -from must be before -to")
		flags.Usage()
		return 2
	}
	if err := copyGauge(ctx, cfg, stderr); err != nil {
		fmt.Fprintf(stderr, "fanout-pastday gauge: %v\n", err)
		return 1
	}
	return 0
}

func (cfg gaugeCopy) filter(gauge string) string {
	return fmt.Sprintf("metric.type=%q AND resource.labels.namespace=%s", "prometheus.googleapis.com/"+gauge+"/gauge", oneOf(cfg.namespaces))
}

// copyGauge reads each gauge's raw points of every series in cfg's namespaces into
// gauge-<gauge>-<day>.jsonl.
func copyGauge(ctx context.Context, cfg gaugeCopy, stderr io.Writer) error {
	for _, gauge := range cfg.gauges {
		err := eachDay(cfg.from, cfg.to, cfg.out, func(day time.Time) string {
			return "gauge-" + gauge + "-" + day.UTC().Format("2006-01-02T15-04-05Z") + ".jsonl"
		}, func(from, to time.Time) ([]byte, error) {
			var data bytes.Buffer
			points := 0
			count, err := cfg.list(ctx, url.Values{"filter": {cfg.filter(gauge)}}, from, to, func(s series) error {
				pod := s.Metric.Labels["pod"]
				if pod == "" {
					pod = s.Resource.Labels["instance"]
					if i := strings.LastIndexByte(pod, ':'); i > 0 {
						pod = pod[:i]
					}
				}
				for _, p := range s.Points {
					value, err := pointValue(p.Value.DoubleValue, p.Value.Int64Value)
					if err != nil {
						return err
					}
					if err := appendLine(&data, gaugeRow{Gauge: gauge, Time: p.Interval.EndTime.UTC(), Value: value, Namespace: s.Resource.Labels["namespace"], Pod: pod}); err != nil {
						return err
					}
					points++
				}
				return nil
			})
			if err == nil {
				fmt.Fprintf(stderr, "fanout-pastday gauge: %s %s: %d points of %d series\n", gauge, from.UTC().Format(time.RFC3339), points, count)
			}
			return data.Bytes(), err
		})
		if err != nil {
			return fmt.Errorf("%s: %w", gauge, err)
		}
	}
	return nil
}

// entryCopy is the entries command's inputs: the lines each listener pod wrote each minute, by
// Cloud Logging's own count of the entries it took.
type entryCopy struct {
	monitoring
	out        string
	namespaces []string
	containers []string
	from, to   time.Time
}

// entryRow is the lines one pod wrote in one minute. A minute is the 60 seconds that end at the
// point's end time.
type entryRow struct {
	Minute    time.Time `json:"minute"`
	Namespace string    `json:"namespace"`
	Container string    `json:"container"`
	Pod       string    `json:"pod"`
	Lines     float64   `json:"lines"`
}

func runEntries(ctx context.Context, args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("fanout-pastday entries", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var cfg entryCopy
	cfg.monitoring.flags(flags)
	var namespaces, containers, from, to string
	flags.StringVar(&cfg.out, "out", "", "the directory the files go in (required)")
	flags.StringVar(&namespaces, "namespaces", "", "the namespaces of the listener workloads, comma-separated (required)")
	flags.StringVar(&containers, "containers", "", "the containers of the listener workloads, comma-separated (required)")
	flags.StringVar(&from, "from", "2026-12-19T22:59:00Z", "the start of the read, RFC 3339: the day's 72 hours and the S window before them")
	flags.StringVar(&to, "to", "2026-12-24T00:00:00Z", "the end of the read, RFC 3339, not included")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	var ok bool
	if cfg.from, cfg.to, ok = parseBounds("entries", from, to, stderr); !ok {
		return 2
	}
	cfg.namespaces, cfg.containers = splitList(namespaces), splitList(containers)
	if cfg.project == "" || cfg.out == "" || len(cfg.namespaces) == 0 || len(cfg.containers) == 0 || !cfg.from.Before(cfg.to) {
		fmt.Fprintln(stderr, "fanout-pastday entries: -project, -out, -namespaces and -containers are required, and -from must be before -to")
		flags.Usage()
		return 2
	}
	if err := copyEntries(ctx, cfg, stderr); err != nil {
		fmt.Fprintf(stderr, "fanout-pastday entries: %v\n", err)
		return 1
	}
	return 0
}

// query is the count of log entries the listener containers wrote, summed a minute and over every
// series of each pod.
func (cfg entryCopy) query() url.Values {
	return url.Values{
		"filter": {fmt.Sprintf(`metric.type="logging.googleapis.com/log_entry_count" AND resource.type="k8s_container" AND resource.labels.namespace_name=%s AND resource.labels.container_name=%s`,
			oneOf(cfg.namespaces), oneOf(cfg.containers))},
		"aggregation.alignmentPeriod":    {"60s"},
		"aggregation.perSeriesAligner":   {"ALIGN_SUM"},
		"aggregation.crossSeriesReducer": {"REDUCE_SUM"},
		"aggregation.groupByFields":      {"resource.labels.pod_name", "resource.labels.namespace_name", "resource.labels.container_name"},
	}
}

// copyEntries reads each pod's lines a minute into entries-<day>.jsonl.
func copyEntries(ctx context.Context, cfg entryCopy, stderr io.Writer) error {
	return eachDay(cfg.from, cfg.to, cfg.out, func(day time.Time) string {
		return "entries-" + day.UTC().Format("2006-01-02T15-04-05Z") + ".jsonl"
	}, func(from, to time.Time) ([]byte, error) {
		var data bytes.Buffer
		points := 0
		count, err := cfg.list(ctx, cfg.query(), from, to, func(s series) error {
			for _, p := range s.Points {
				value, err := pointValue(p.Value.DoubleValue, p.Value.Int64Value)
				if err != nil {
					return err
				}
				row := entryRow{
					Minute: p.Interval.EndTime.UTC().Add(-time.Minute), Namespace: s.Resource.Labels["namespace_name"],
					Container: s.Resource.Labels["container_name"], Pod: s.Resource.Labels["pod_name"], Lines: value,
				}
				if err := appendLine(&data, row); err != nil {
					return err
				}
				points++
			}
			return nil
		})
		if err == nil {
			fmt.Fprintf(stderr, "fanout-pastday entries: %s: %d minutes of %d pods\n", from.UTC().Format(time.RFC3339), points, count)
		}
		return data.Bytes(), err
	})
}
