// Package waitingmetrics serves the item count, the bytes, the byte limit and the oldest age of the
// hub's waiting-items store as Prometheus gauges. It reads them from the monitoring port of the
// server beside it, and reads no item and no NATS credential.
package waitingmetrics

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/topology"
)

var families = []metrics.GaugeFamily{
	{Name: "envoy_waiting_items_metadata_read_ok", Help: "Whether the metadata request succeeded"},
	{Name: "envoy_waiting_items_metadata_present", Help: "Whether this server leads a readable waiting-items stream in the account that should hold it"},
	{Name: "envoy_waiting_items_messages", Help: "The number of waiting items"},
	{Name: "envoy_waiting_items_bytes", Help: "The bytes held by waiting items"},
	{Name: "envoy_waiting_items_limit_bytes", Help: "The waiting-items stream byte limit"},
	{Name: "envoy_waiting_items_oldest_age_seconds", Help: "The age of the oldest waiting item, or zero for an empty store"},
}

// Handler serves /metrics, and reads the stream metadata of the server at monitor for each scrape.
// Only a waiting-items stream in account counts as present, since a listener reaches no copy in
// another account. A server that does not lead the stream, an empty stream and a failed read have
// distinct results, and each failed read writes its reason, without the answer's text, as one line
// to stderr.
func Handler(monitor, account string, stderr io.Writer) (http.Handler, error) {
	u, err := url.Parse(monitor)
	if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" && u.Path != "/" {
		return nil, errors.New("monitor must be an http or https URL with a host and no path, credential, query or fragment")
	}
	u.Path, u.RawQuery = "/jsz", "streams=true&config=true&stream-leader-only=true&limit=-1"
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	registry := metrics.New()
	registry.NewGaugeGroupFunc(families, func() [][]metrics.GaugeSample {
		held, err := readStore(client, u.String(), account)
		switch {
		case err != nil:
			_, _ = fmt.Fprintf(stderr, "waiting-items-metrics: the metadata read failed: %v\n", err)
			return [][]metrics.GaugeSample{{{Value: 0}}, {{Value: 0}}}
		case held == nil:
			return [][]metrics.GaugeSample{{{Value: 1}}, {{Value: 0}}}
		}
		return [][]metrics.GaugeSample{{{Value: 1}}, {{Value: 1}}, {{Value: held.messages}}, {{Value: held.bytes}}, {{Value: held.limit}}, {{FloatValue: held.oldestAge}}}
	})
	mux := http.NewServeMux()
	mux.Handle("/metrics", registry.Handler())
	return mux, nil
}

type store struct {
	messages, bytes, limit int64
	oldestAge              float64
}

func readStore(client *http.Client, endpoint, account string) (*store, error) {
	response, err := client.Get(endpoint)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the metadata endpoint answered %d", response.StatusCode)
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, err
	}
	var page struct {
		Now      time.Time `json:"now"`
		Disabled bool      `json:"disabled"`
		Accounts []struct {
			ID      string `json:"id"`
			Streams []struct {
				Name   string `json:"name"`
				Config *struct {
					MaxBytes int64 `json:"max_bytes"`
				} `json:"config"`
				State *struct {
					Messages *int64    `json:"messages"`
					Bytes    *int64    `json:"bytes"`
					First    time.Time `json:"first_ts"`
				} `json:"state"`
			} `json:"stream_detail"`
		} `json:"account_details"`
	}
	if json.Unmarshal(body, &page) != nil {
		return nil, errors.New("the metadata answer does not decode")
	}
	if page.Now.IsZero() || page.Disabled {
		return nil, errors.New("the endpoint supplied no active JetStream metadata")
	}
	var found *store
	for _, holder := range page.Accounts {
		if holder.ID != account {
			continue
		}
		for _, stream := range holder.Streams {
			if stream.Name != "KV_"+topology.WaitingItemsBucket {
				continue
			}
			config, state := stream.Config, stream.State
			if found != nil || config == nil || config.MaxBytes <= 0 || state == nil || state.Messages == nil || *state.Messages < 0 || state.Bytes == nil || *state.Bytes < 0 || *state.Messages > 0 && state.First.IsZero() {
				return nil, errors.New("the waiting-items metadata is incomplete or repeated")
			}
			found = &store{messages: *state.Messages, bytes: *state.Bytes, limit: config.MaxBytes}
			if found.messages > 0 {
				found.oldestAge = max(0, page.Now.Sub(state.First).Seconds())
			}
		}
	}
	return found, nil
}
