package core

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/topology"
)

const waitingItemsMetricsUsage = "usage: envoy-infra waiting-items-metrics --monitor <http URL> --listen <address>\n"

// WaitingItemsMetrics reads the local hub's stream metadata for each scrape. It requests neither messages nor consumers
// and exposes only the waiting store's counts, capacity and oldest age. Missing leadership, an empty stream and a failed
// metadata read have distinct results. Its client must have a timeout.
func WaitingItemsMetrics(monitor string, client *http.Client) (http.Handler, error) {
	u, err := url.Parse(monitor)
	if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" && u.Path != "/" {
		return nil, errors.New("monitor must be an http or https URL with a host and no path, credential, query or fragment")
	}
	u.Path, u.RawQuery = "/jsz", "streams=true&config=true&stream-leader-only=true&limit=-1"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/metrics" {
			http.NotFound(w, r)
			return
		}
		state, err := readWaitingItemsMetadata(r.Context(), client, u.String())
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		var out strings.Builder
		gauge := func(name, help string, value any) {
			fmt.Fprintf(&out, "# HELP %s %s\n# TYPE %s gauge\n%s %v\n", name, help, name, name, value)
		}
		readOK, present := 0, 0
		if err == nil {
			readOK = 1
			if state != nil {
				present = 1
			}
		}
		gauge("envoy_waiting_items_metadata_read_ok", "Whether the metadata request succeeded", readOK)
		gauge("envoy_waiting_items_metadata_present", "Whether this server leads a readable waiting-items stream", present)
		if state != nil && err == nil {
			gauge("envoy_waiting_items_messages", "The number of waiting items", state.messages)
			gauge("envoy_waiting_items_bytes", "The bytes held by waiting items", state.bytes)
			gauge("envoy_waiting_items_limit_bytes", "The waiting-items stream byte limit", state.limit)
			gauge("envoy_waiting_items_oldest_age_seconds", "The age of the oldest waiting item, or zero for an empty store", state.oldestAge)
		}
		_, _ = io.WriteString(w, out.String())
	}), nil
}

type waitingItemsMetadata struct {
	messages, bytes uint64
	limit           int64
	oldestAge       float64
}

func readWaitingItemsMetadata(ctx context.Context, client *http.Client, endpoint string) (*waitingItemsMetadata, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, errors.New("the metadata endpoint did not answer 200")
	}
	var page struct {
		Now      time.Time `json:"now"`
		Disabled bool      `json:"disabled"`
		Accounts []struct {
			Streams []struct {
				Name   string `json:"name"`
				Config *struct {
					MaxBytes int64 `json:"max_bytes"`
				} `json:"config"`
				State *struct {
					Messages uint64    `json:"messages"`
					Bytes    uint64    `json:"bytes"`
					First    time.Time `json:"first_ts"`
				} `json:"state"`
			} `json:"stream_detail"`
		} `json:"account_details"`
	}
	if err := json.NewDecoder(response.Body).Decode(&page); err != nil {
		return nil, err
	}
	if page.Now.IsZero() || page.Disabled {
		return nil, errors.New("the endpoint supplied no active JetStream metadata")
	}
	var found *waitingItemsMetadata
	for _, account := range page.Accounts {
		for _, stream := range account.Streams {
			if stream.Name != "KV_"+topology.WaitingItemsBucket {
				continue
			}
			if found != nil || stream.State == nil || stream.Config == nil || stream.Config.MaxBytes <= 0 || stream.State.Messages > 0 && stream.State.First.IsZero() {
				return nil, errors.New("the waiting-items metadata is incomplete or repeated")
			}
			found = &waitingItemsMetadata{messages: stream.State.Messages, bytes: stream.State.Bytes, limit: stream.Config.MaxBytes}
			if stream.State.Messages > 0 {
				found.oldestAge = max(0, page.Now.Sub(stream.State.First).Seconds())
			}
		}
	}
	return found, nil
}

// WaitingItemsMetricsCommand serves WaitingItemsMetrics until ctx ends. It reads no NATS credential.
func WaitingItemsMetricsCommand(ctx context.Context, args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("waiting-items-metrics", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var monitor, address string
	fs.StringVar(&monitor, "monitor", "", "the local hub monitoring URL")
	fs.StringVar(&address, "listen", "", "the metrics listener address")
	err := fs.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		_, _ = io.WriteString(stderr, waitingItemsMetricsUsage)
		return 0
	}
	if err != nil || fs.NArg() != 0 || monitor == "" || address == "" {
		_, _ = io.WriteString(stderr, waitingItemsMetricsUsage)
		return 2
	}
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	handler, err := WaitingItemsMetrics(monitor, client)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "waiting-items-metrics: %v\n", err)
		return 2
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "waiting-items-metrics: could not listen")
		return 1
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()
	if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		_, _ = fmt.Fprintln(stderr, "waiting-items-metrics: HTTP serving failed")
		return 1
	}
	return 0
}
