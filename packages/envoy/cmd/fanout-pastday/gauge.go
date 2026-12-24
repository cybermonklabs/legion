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

// gaugeCopy is the gauge command's inputs: the live-session gauge each listener pod reports, read
// raw, one file a day.
type gaugeCopy struct {
	gcloud         string
	credentialFile string
	monitoring     string
	client         *http.Client
	project        string
	out            string
	metric         string
	namespaces     []string
	from, to       time.Time
}

// gaugeRow is one point of one pod's series, as the read keeps it.
type gaugeRow struct {
	Time      time.Time `json:"time"`
	Value     float64   `json:"value"`
	Namespace string    `json:"namespace"`
	Job       string    `json:"job"`
	Instance  string    `json:"instance"`
	Pod       string    `json:"pod"`
}

func runGauge(ctx context.Context, args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("fanout-pastday gauge", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var cfg gaugeCopy
	var namespaces, from, to string
	flags.StringVar(&cfg.project, "project", "", "the project whose Cloud Monitoring holds the gauge (required)")
	flags.StringVar(&cfg.out, "out", "", "the directory the files go in (required)")
	flags.StringVar(&namespaces, "namespaces", "", "the namespaces of the listener workloads, comma-separated (required)")
	flags.StringVar(&cfg.metric, "metric", "prometheus.googleapis.com/envoy_active_sessions/gauge", "the gauge's metric type")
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
	for namespace := range strings.SplitSeq(namespaces, ",") {
		if namespace = strings.TrimSpace(namespace); namespace != "" {
			cfg.namespaces = append(cfg.namespaces, namespace)
		}
	}
	if cfg.project == "" || cfg.out == "" || len(cfg.namespaces) == 0 || !cfg.from.Before(cfg.to) {
		fmt.Fprintln(stderr, "fanout-pastday gauge: -project, -out and -namespaces are required, and -from must be before -to")
		flags.Usage()
		return 2
	}
	if err := copyGauge(ctx, cfg, stderr); err != nil {
		fmt.Fprintf(stderr, "fanout-pastday gauge: %v\n", err)
		return 1
	}
	return 0
}

func (cfg gaugeCopy) filter() string {
	quoted := make([]string, len(cfg.namespaces))
	for i, namespace := range cfg.namespaces {
		quoted[i] = strconv.Quote(namespace)
	}
	return fmt.Sprintf("metric.type=%q AND resource.labels.namespace=one_of(%s)", cfg.metric, strings.Join(quoted, ","))
}

// copyGauge reads each day's raw points of every series of the gauge in cfg's namespaces into
// gauge-<day>.jsonl; a day whose file exists is read already.
func copyGauge(ctx context.Context, cfg gaugeCopy, stderr io.Writer) error {
	if err := os.MkdirAll(cfg.out, 0o755); err != nil {
		return err
	}
	for from := cfg.from; from.Before(cfg.to); from = from.Add(24 * time.Hour) {
		to := earlier(from.Add(24*time.Hour), cfg.to)
		path := filepath.Join(cfg.out, "gauge-"+from.UTC().Format("2006-01-02T15-04-05Z")+".jsonl")
		if _, err := os.Stat(path); err == nil {
			continue
		}
		token, err := accessToken(ctx, cfg.gcloud, cfg.credentialFile)
		if err != nil {
			return err
		}
		data, points, series, err := cfg.readDay(ctx, token, from, to)
		if err != nil {
			return fmt.Errorf("%s..%s: %w", from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339), err)
		}
		if err := writeAtomic(path, data); err != nil {
			return err
		}
		fmt.Fprintf(stderr, "fanout-pastday gauge: %s..%s: %d points of %d series\n", from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339), points, series)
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

func (cfg gaugeCopy) readDay(ctx context.Context, token string, from, to time.Time) ([]byte, int, int, error) {
	var data bytes.Buffer
	points, series := 0, 0
	pageToken := ""
	for {
		query := url.Values{
			"filter":             {cfg.filter()},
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
			for _, p := range s.Points {
				row := gaugeRow{
					Time: p.Interval.EndTime.UTC(), Namespace: s.Resource.Labels["namespace"], Job: s.Resource.Labels["job"],
					Instance: s.Resource.Labels["instance"], Pod: s.Metric.Labels["pod"],
				}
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
