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

// gaugeCopy is the gauge command's inputs: the gauges each listener pod reports, read raw, one
// file a gauge and day.
type gaugeCopy struct {
	gcloud         string
	credentialFile string
	monitoring     string
	client         *http.Client
	project        string
	out            string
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
	var gauges, namespaces, from, to string
	flags.StringVar(&cfg.project, "project", "", "the project whose Cloud Monitoring holds the gauges (required)")
	flags.StringVar(&cfg.out, "out", "", "the directory the files go in (required)")
	flags.StringVar(&namespaces, "namespaces", "", "the namespaces of the listener workloads, comma-separated (required)")
	flags.StringVar(&gauges, "gauges", "envoy_active_sessions,envoy_active_interests", "the gauges to read, comma-separated")
	flags.StringVar(&from, "from", "2026-12-20T00:00:00Z", "the start of the read, RFC 3339")
	flags.StringVar(&to, "to", "2026-12-24T00:00:00Z", "the end of the read, RFC 3339, not included")
	flags.StringVar(&cfg.credentialFile, "credential-file", "", "a credential file gcloud uses in place of its active account")
	flags.StringVar(&cfg.gcloud, "gcloud", "gcloud", "the gcloud program, which prints the access token")
	flags.StringVar(&cfg.monitoring, "monitoring-url", "https://monitoring.googleapis.com", "the Cloud Monitoring API's root")
	cfg.client = &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment}, Timeout: 2 * time.Minute}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	var err error
	if cfg.from, err = time.Parse(time.RFC3339, from); err != nil {
		fmt.Fprintf(stderr, "fanout-pastday gauge: -from: %v\n", err)
		return 2
	}
	if cfg.to, err = time.Parse(time.RFC3339, to); err != nil {
		fmt.Fprintf(stderr, "fanout-pastday gauge: -to: %v\n", err)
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

func splitList(list string) []string {
	var items []string
	for item := range strings.SplitSeq(list, ",") {
		if item = strings.TrimSpace(item); item != "" {
			items = append(items, item)
		}
	}
	return items
}

func (cfg gaugeCopy) filter(gauge string) string {
	quoted := make([]string, len(cfg.namespaces))
	for i, namespace := range cfg.namespaces {
		quoted[i] = strconv.Quote(namespace)
	}
	return fmt.Sprintf("metric.type=%q AND resource.labels.namespace=one_of(%s)",
		"prometheus.googleapis.com/"+gauge+"/gauge", strings.Join(quoted, ","))
}

// copyGauge reads each gauge's raw points of every series in cfg's namespaces, one day at a time,
// into gauge-<gauge>-<day>.jsonl; a file that exists is read already.
func copyGauge(ctx context.Context, cfg gaugeCopy, stderr io.Writer) error {
	if err := os.MkdirAll(cfg.out, 0o755); err != nil {
		return err
	}
	for _, gauge := range cfg.gauges {
		for from := cfg.from; from.Before(cfg.to); from = from.Add(24 * time.Hour) {
			to := earlier(from.Add(24*time.Hour), cfg.to)
			path := filepath.Join(cfg.out, "gauge-"+gauge+"-"+from.UTC().Format("2006-01-02T15-04-05Z")+".jsonl")
			if _, err := os.Stat(path); err == nil {
				continue
			}
			token, err := accessToken(ctx, cfg.gcloud, cfg.credentialFile)
			if err != nil {
				return err
			}
			data, points, series, err := cfg.readDay(ctx, token, gauge, from, to)
			if err != nil {
				return fmt.Errorf("%s %s..%s: %w", gauge, from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339), err)
			}
			if err := writeAtomic(path, data); err != nil {
				return err
			}
			fmt.Fprintf(stderr, "fanout-pastday gauge: %s %s..%s: %d points of %d series\n", gauge,
				from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339), points, series)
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

func (cfg gaugeCopy) readDay(ctx context.Context, token, gauge string, from, to time.Time) ([]byte, int, int, error) {
	var data bytes.Buffer
	points, series := 0, 0
	pageToken := ""
	for {
		query := url.Values{
			"filter":             {cfg.filter(gauge)},
			"interval.startTime": {from.UTC().Format(time.RFC3339)},
			"interval.endTime":   {to.UTC().Format(time.RFC3339)},
		}
		if pageToken != "" {
			query.Set("pageToken", pageToken)
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet,
			strings.TrimSuffix(cfg.monitoring, "/")+"/v3/projects/"+url.PathEscape(cfg.project)+"/timeSeries?"+query.Encode(), nil)
		if err != nil {
			return nil, 0, 0, err
		}
		request.Header.Set("Authorization", "Bearer "+token)
		response, err := cfg.client.Do(request)
		if err != nil {
			return nil, 0, 0, err
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil {
			return nil, 0, 0, err
		}
		if response.StatusCode != http.StatusOK {
			return nil, 0, 0, fmt.Errorf("timeSeries.list answered %s: %s", response.Status, bytes.TrimSpace(body))
		}
		var page struct {
			TimeSeries []struct {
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
			} `json:"timeSeries"`
			NextPageToken string `json:"nextPageToken"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, 0, 0, fmt.Errorf("timeSeries.list answered no JSON: %w", err)
		}
		for _, s := range page.TimeSeries {
			series++
			pod := s.Metric.Labels["pod"]
			if pod == "" {
				pod = s.Resource.Labels["instance"]
				if i := strings.LastIndexByte(pod, ':'); i > 0 {
					pod = pod[:i]
				}
			}
			for _, p := range s.Points {
				row := gaugeRow{Gauge: gauge, Time: p.Interval.EndTime.UTC(), Namespace: s.Resource.Labels["namespace"], Pod: pod}
				switch {
				case p.Value.DoubleValue != nil:
					row.Value = *p.Value.DoubleValue
				case p.Value.Int64Value != nil:
					if row.Value, err = strconv.ParseFloat(*p.Value.Int64Value, 64); err != nil {
						return nil, 0, 0, fmt.Errorf("a point's int64Value %q: %w", *p.Value.Int64Value, err)
					}
				default:
					return nil, 0, 0, errors.New("a point holds neither doubleValue nor int64Value")
				}
				if err := appendLine(&data, row); err != nil {
					return nil, 0, 0, err
				}
				points++
			}
		}
		if page.NextPageToken == "" {
			return data.Bytes(), points, series, nil
		}
		pageToken = page.NextPageToken
	}
}
