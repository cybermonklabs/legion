package hubcompare

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Endpoint identifies one server's own monitoring port, not a load-balanced address.
type Endpoint struct {
	Name string
	URL  string
}

// Replica is the group leader's view of a follower. NATS omits a zero lag on the wire.
type Replica struct {
	Name    string `json:"name"`
	Current bool   `json:"current"`
	Offline bool   `json:"offline"`
	Lag     uint64 `json:"lag"`
}

// Group holds one replicated group's status, authoritative only on its leader's server.
type Group struct {
	Leader   string    `json:"leader"`
	Replicas []Replica `json:"replicas"`
}

// Snapshot binds local states, full health and group evidence to one server process.
type Snapshot struct {
	Reading        Reading
	Healthy        bool
	Enabled        bool
	Groups         map[string]Group
	PendingEntries *uint64
}

// Monitor reads the NATS monitoring API. Client must have a finite request timeout.
type Monitor struct{ Client *http.Client }

type process struct {
	Name  string    `json:"server_name"`
	ID    string    `json:"server_id"`
	Start time.Time `json:"start"`
}

type streamConfig struct {
	Replicas  *int    `json:"num_replicas"`
	MaxAge    *int64  `json:"max_age"`
	Retention *string `json:"retention"`
}

type consumerDetail struct {
	Name   string `json:"name"`
	Config *struct {
		Replicas *int   `json:"num_replicas"`
		Durable  string `json:"durable_name"`
	} `json:"config"`
	Cluster *Group `json:"cluster"`
}

type streamDetail struct {
	Name   string        `json:"name"`
	Config *streamConfig `json:"config"`
	State  *struct {
		First    *uint64 `json:"first_seq"`
		Last     *uint64 `json:"last_seq"`
		Messages *uint64 `json:"messages"`
	} `json:"state"`
	Cluster   *Group           `json:"cluster"`
	Consumers []consumerDetail `json:"consumer_detail"`
}

type jsInfo struct {
	ID        string `json:"server_id"`
	Disabled  bool   `json:"disabled"`
	Streams   *int   `json:"streams"`
	Consumers *int   `json:"consumers"`
	Total     *int   `json:"total"`
	Meta      *struct {
		Group
		Size     int `json:"cluster_size"`
		Snapshot *struct {
			PendingEntries *uint64 `json:"pending_entries"`
		} `json:"snapshot"`
	} `json:"meta_cluster"`
	Accounts []struct {
		ID      string         `json:"id"`
		Streams []streamDetail `json:"stream_detail"`
	} `json:"account_details"`
}

// Read asks for each server's local inventory and brackets it with process identity reads.
func (m Monitor) Read(ctx context.Context, endpoint Endpoint) (Snapshot, error) {
	if m.Client == nil {
		return Snapshot{}, errors.New("monitor client is required")
	}
	base, err := url.Parse(endpoint.URL)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" || (base.Path != "" && base.Path != "/") {
		return Snapshot{}, fmt.Errorf("invalid monitoring address for %q", endpoint.Name)
	}
	var before, after process
	if err := m.read(ctx, base, "/varz", &before); err != nil {
		return Snapshot{}, err
	}
	if before.Name != endpoint.Name || before.ID == "" || before.Start.IsZero() {
		return Snapshot{}, fmt.Errorf("monitoring address for %s reports an incomplete or different process identity", endpoint.Name)
	}
	enabled := m.read(ctx, base, "/healthz?js-enabled-only=true", nil) == nil
	var info jsInfo
	if err := m.read(ctx, base, "/jsz?accounts=true&streams=true&consumers=true&config=true&raft=true", &info); err != nil {
		return Snapshot{}, err
	}
	snapshot, err := localSnapshot(before, info)
	if err != nil {
		return Snapshot{}, err
	}
	snapshot.Enabled = enabled
	snapshot.Healthy = m.read(ctx, base, "/healthz", nil) == nil
	if err := m.read(ctx, base, "/varz", &after); err != nil {
		return Snapshot{}, err
	}
	if before.Name != after.Name || before.ID != after.ID || !before.Start.Equal(after.Start) {
		return Snapshot{}, fmt.Errorf("%s restarted during its monitoring reads", endpoint.Name)
	}
	return snapshot, nil
}

func (m Monitor) read(ctx context.Context, base *url.URL, path string, into any) error {
	relative, err := url.Parse(path)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, base.ResolveReference(relative).String(), nil)
	if err != nil {
		return err
	}
	response, err := m.Client.Do(request)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("%s returned HTTP %d", path, response.StatusCode)
	}
	if into == nil {
		return nil
	}
	if err := json.UnmarshalRead(response.Body, into); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func localSnapshot(identity process, info jsInfo) (Snapshot, error) {
	if info.Disabled || info.ID != identity.ID {
		return Snapshot{}, errors.New("JetStream is disabled or its process identity differs")
	}
	if info.Streams == nil || info.Consumers == nil || info.Total == nil || *info.Total != len(info.Accounts) {
		return Snapshot{}, errors.New("incomplete JetStream account inventory")
	}
	snapshot := Snapshot{
		Reading: Reading{Server: identity.Name, Start: identity.Start, Stores: make(map[Store]State)},
		Groups:  make(map[string]Group),
	}
	snapshot.Groups["metadata"] = Group{}
	if info.Meta != nil {
		if info.Meta.Size == 3 {
			snapshot.Groups["metadata"] = info.Meta.Group
		}
		if info.Meta.Snapshot != nil {
			snapshot.PendingEntries = info.Meta.Snapshot.PendingEntries
		}
	}
	streams, consumers := 0, 0
	for _, account := range info.Accounts {
		if account.ID == "" {
			return Snapshot{}, errors.New("account inventory has no account id")
		}
		for _, stream := range account.Streams {
			streams++
			consumers += len(stream.Consumers)
			store := Store{Account: account.ID, Name: stream.Name}
			if store.Name == "" {
				return Snapshot{}, errors.New("stream inventory has no stream name")
			}
			if _, duplicate := snapshot.Reading.Stores[store]; duplicate {
				return Snapshot{}, fmt.Errorf("duplicate store %s in inventory", store)
			}
			state := State{}
			if stream.Config == nil || stream.Config.Replicas == nil || stream.Config.MaxAge == nil || *stream.Config.Replicas < 1 || *stream.Config.Replicas > 3 {
				state.Unreadable = "stream configuration is missing or unclassified"
			} else if *stream.Config.Replicas != 3 {
				continue
			} else {
				state.MaxAge = time.Duration(*stream.Config.MaxAge)
			}
			if stream.State == nil || stream.State.First == nil || stream.State.Last == nil || stream.State.Messages == nil {
				state.Unreadable = "local stream state is missing"
			} else {
				state.First, state.Last, state.Messages = *stream.State.First, *stream.State.Last, *stream.State.Messages
			}
			snapshot.Reading.Stores[store] = state
			groupName := "stream/" + store.String()
			snapshot.Groups[groupName] = Group{}
			if state.Unreadable == "" && stream.Cluster != nil {
				snapshot.Groups[groupName] = *stream.Cluster
			}
			for _, consumer := range stream.Consumers {
				name := "consumer/" + store.String() + "/" + consumer.Name
				replicas := consumerReplicas(consumer, stream.Config)
				if replicas == 1 || replicas == 2 {
					continue
				}
				snapshot.Groups[name] = Group{}
				if replicas == 3 && consumer.Name != "" && consumer.Cluster != nil {
					snapshot.Groups[name] = *consumer.Cluster
				}
			}
		}
	}
	if streams != *info.Streams || consumers != *info.Consumers {
		return Snapshot{}, fmt.Errorf("incomplete local inventory: %d/%d streams and %d/%d consumers", streams, *info.Streams, consumers, *info.Consumers)
	}
	return snapshot, nil
}

func consumerReplicas(consumer consumerDetail, stream *streamConfig) int {
	if consumer.Config == nil || consumer.Config.Replicas == nil {
		return -1
	}
	replicas := *consumer.Config.Replicas
	if stream == nil || stream.Replicas == nil {
		return -1
	}
	if replicas == 0 {
		if consumer.Config.Durable != "" {
			return *stream.Replicas
		}
		if stream.Retention == nil {
			return -1
		}
		if *stream.Retention == "limits" {
			return 1
		}
		return *stream.Replicas
	}
	if replicas > *stream.Replicas {
		return *stream.Replicas
	}
	return replicas
}

// Current retains each group's successful leader reading until a required server restarts.
type Current struct {
	starts map[string]time.Time
	passed map[string]bool
}

// Reset discards every previously observed group pass.
func (c *Current) Reset() { *c = Current{} }

// Observe requires full health now and a leader's current, online, zero-lag evidence per group.
func (c *Current) Observe(snapshots []Snapshot, servers []string) []string {
	if c.starts == nil {
		c.starts = make(map[string]time.Time)
		c.passed = make(map[string]bool)
	}
	var unmet []string
	for _, server := range servers {
		found := false
		for _, snapshot := range snapshots {
			if snapshot.Reading.Server != server {
				continue
			}
			found = true
			start := snapshot.Reading.Start
			if old, exists := c.starts[server]; exists && !old.Equal(start) {
				clear(c.passed)
			}
			c.starts[server] = start
			if !snapshot.Healthy || start.IsZero() {
				unmet = append(unmet, server+": full healthz or process start is unavailable")
			}
		}
		if !found {
			unmet = append(unmet, server+": monitoring is unavailable")
		}
	}
	groups := make(map[string]bool)
	for _, snapshot := range snapshots {
		if !slices.Contains(servers, snapshot.Reading.Server) {
			continue
		}
		for name, group := range snapshot.Groups {
			groups[name] = true
			if group.Leader != snapshot.Reading.Server || !slices.Contains(servers, group.Leader) {
				continue
			}
			whole := true
			for _, server := range servers {
				if server == group.Leader {
					continue
				}
				found := false
				for _, replica := range group.Replicas {
					if replica.Name == server {
						found = replica.Current && !replica.Offline && replica.Lag == 0
						break
					}
				}
				whole = whole && found
			}
			if whole {
				c.passed[name] = true
			}
		}
	}
	groups["metadata"] = true
	for name := range groups {
		if !c.passed[name] {
			unmet = append(unmet, name+": leader has not shown both servers current, online and lag 0")
		}
	}
	for name := range c.passed {
		if !groups[name] {
			delete(c.passed, name)
		}
	}
	slices.Sort(unmet)
	return unmet
}

// UnmetText formats named stores for logs and recovery reports.
func UnmetText(unmet []Unmet) []string {
	out := make([]string, 0, len(unmet))
	for _, item := range unmet {
		out = append(out, strings.TrimPrefix(item.Store.String(), "/")+": "+item.Reason)
	}
	return out
}
