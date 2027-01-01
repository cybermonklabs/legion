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

// Origin validates the monitoring address shared by the command and monitor.
func (e Endpoint) Origin() (*url.URL, error) {
	base, err := url.Parse(e.URL)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" || (base.Path != "" && base.Path != "/") {
		return nil, fmt.Errorf("invalid monitoring address for %q", e.Name)
	}
	return base, nil
}

// Replica is the group leader's view of a follower. NATS omits a zero lag on the wire.
type Replica struct {
	Name    string `json:"name"`
	Current bool   `json:"current"`
	Offline bool   `json:"offline"`
	Lag     uint64 `json:"lag"`
}

// Group holds one replicated group's status, authoritative only on its leader's server.
// NATS names a new RaftGroup each time a stream or consumer is made, and gives none for the metadata group.
// Any other group without one is not known, since two servers can give none for different groups.
type Group struct {
	RaftGroup string    `json:"raft_group"`
	Leader    string    `json:"leader"`
	Replicas  []Replica `json:"replicas"`
}

// Snapshot binds local states, full health and group evidence to one server process.
type Snapshot struct {
	Reading        Reading
	Healthy        bool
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
	RaftGroup string           `json:"stream_raft_group"`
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

// Read asks for one server's local inventory, bracketed by process identity reads.
func (m Monitor) Read(ctx context.Context, endpoint Endpoint) (Snapshot, error) {
	snapshots, err := m.ReadAll(ctx, []Endpoint{endpoint})
	if err != nil {
		return Snapshot{}, err
	}
	return snapshots[0], nil
}

// ReadAll brackets all inventories together with every server's process identity,
// so a restart between different servers' inventory reads invalidates the reading.
func (m Monitor) ReadAll(ctx context.Context, endpoints []Endpoint) ([]Snapshot, error) {
	if m.Client == nil && len(endpoints) != 0 {
		return nil, errors.New("monitor client is required")
	}
	bases := make([]*url.URL, len(endpoints))
	before := make([]process, len(endpoints))
	for i, endpoint := range endpoints {
		base, err := endpoint.Origin()
		if err != nil {
			return nil, err
		}
		bases[i] = base
		if err := m.read(ctx, base, "/varz", &before[i]); err != nil {
			return nil, fmt.Errorf("read peer %s identity: %w", endpoint.Name, err)
		}
		if before[i].Name != endpoint.Name || before[i].ID == "" || before[i].Start.IsZero() {
			return nil, fmt.Errorf("monitoring address for %s reports an incomplete or different process identity", endpoint.Name)
		}
	}
	snapshots := make([]Snapshot, len(endpoints))
	for i, endpoint := range endpoints {
		var info jsInfo
		if err := m.read(ctx, bases[i], "/jsz?accounts=true&streams=true&consumers=true&config=true&raft=true", &info); err != nil {
			return nil, fmt.Errorf("read peer %s: %w", endpoint.Name, err)
		}
		snapshot, err := localSnapshot(before[i], info)
		if err != nil {
			return nil, fmt.Errorf("read peer %s: %w", endpoint.Name, err)
		}
		snapshot.Healthy = m.read(ctx, bases[i], "/healthz", nil) == nil
		snapshots[i] = snapshot
	}
	for i, endpoint := range endpoints {
		var after process
		if err := m.read(ctx, bases[i], "/varz", &after); err != nil {
			return nil, fmt.Errorf("read peer %s identity: %w", endpoint.Name, err)
		}
		if before[i].Name != after.Name || before[i].ID != after.ID || !before[i].Start.Equal(after.Start) {
			return nil, fmt.Errorf("%s restarted during its monitoring reads", endpoint.Name)
		}
	}
	return snapshots, nil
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
			state := State{Group: stream.RaftGroup}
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
			if state.Unreadable == "" && state.Group == "" {
				state.Unreadable = "stream_raft_group is missing"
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

// NoLeader is in the reason of each group that has no leader although every required server runs.
const NoLeader = "no leader although"

// Current keeps each group's successful leader reading, and the reading before, for the same server processes.
// Both end after more than a minute without a reading and where the clock was set back.
type Current struct {
	at       time.Time
	readings []Reading
	passed   map[string]string
}

// Reset discards every previously observed group pass and reading.
func (c *Current) Reset() { *c = Current{} }

// Observe requires full health now and a leader's current, online, zero-lag evidence per group.
// A group keeps its pass only while every server lists the same group and names the same one of them as its
// leader; a follower that is not current for a while does not end it. After a minute without a leader NATS
// calls the group healthy, although one server's log can hold the only copy of a confirmed message.
// The reason of such a group names the server that still fills by what the two servers' stores hold,
// since the server with every message can fail its full health check too while a group has no leader.
// The servers are read one after the other, so a server counts as behind only where it has not reached
// what the other held in the reading before. Without such a reading none is named.
// NATS lists the replicas also of a group without a leader, so a group without either was not read.
func (c *Current) Observe(at time.Time, snapshots []Snapshot, servers []string) []string {
	var unmet []string
	var read []Snapshot
	var readings []Reading
	groups := map[string]bool{"metadata": true}
	for _, server := range servers {
		i := slices.IndexFunc(snapshots, func(s Snapshot) bool { return s.Reading.Server == server })
		if i < 0 {
			unmet = append(unmet, server+": monitoring is unavailable")
			continue
		}
		snapshot := snapshots[i]
		read, readings = append(read, snapshot), append(readings, snapshot.Reading)
		for name := range snapshot.Groups {
			groups[name] = true
		}
		if !snapshot.Healthy || snapshot.Reading.Start.IsZero() {
			unmet = append(unmet, server+": full healthz or process start is unavailable")
		}
	}
	sameProcess := func(a, b Reading) bool { return a.Server == b.Server && a.Start.Equal(b.Start) }
	if at.Before(c.at) || at.Sub(c.at) > time.Minute || !slices.EqualFunc(c.readings, readings, sameProcess) {
		c.Reset()
	}
	noLeader := ": " + NoLeader + " " + strings.Join(servers, " and ") + " run; "
	if filling := serverBehind(c.readings, readings); filling != "" {
		noLeader += filling + " still fills"
	} else {
		noLeader += "the stores don't show which server lacks messages: compare the two as the README says before you stop one (README section: Compare the two servers)"
	}
	passed := make(map[string]string)
	for name := range groups {
		led, agreed := ledGroup(name, read)
		before, kept := c.passed[name]
		switch {
		case len(read) == len(servers) && agreed && (kept && before == led.RaftGroup || followersCurrent(led, servers)):
			passed[name] = led.RaftGroup
		case len(read) == len(servers) && leaderless(name, read):
			unmet = append(unmet, name+noLeader)
		default:
			unmet = append(unmet, name+": agreed leader has not shown both servers current, online and lag 0")
		}
	}
	c.at, c.readings, c.passed = at, readings, passed
	slices.SortFunc(unmet, func(a, b string) int {
		aReader, bReader := strings.HasPrefix(a, "consumer/"), strings.HasPrefix(b, "consumer/")
		if aReader != bReader {
			if aReader {
				return 1
			}
			return -1
		}
		return strings.Compare(a, b)
	})
	return unmet
}

func ledGroup(name string, read []Snapshot) (led Group, agreed bool) {
	for _, snapshot := range read {
		if group := snapshot.Groups[name]; group.Leader == snapshot.Reading.Server {
			led = group
		}
	}
	return led, led.Leader != "" && (led.RaftGroup != "" || name == "metadata") && !slices.ContainsFunc(read, func(s Snapshot) bool {
		group := s.Groups[name]
		return group.Leader != led.Leader || group.RaftGroup != led.RaftGroup
	})
}

func followersCurrent(led Group, servers []string) bool {
	return !slices.ContainsFunc(servers, func(server string) bool {
		return server != led.Leader && !slices.ContainsFunc(led.Replicas, func(r Replica) bool {
			return r.Name == server && r.Current && !r.Offline && r.Lag == 0
		})
	})
}

func leaderless(name string, read []Snapshot) bool {
	listed := false
	for _, snapshot := range read {
		group, exists := snapshot.Groups[name]
		if exists && (group.Leader != "" || len(group.Replicas) == 0) {
			return false
		}
		listed = listed || exists
	}
	return listed
}

// UnmetText formats named stores for logs and recovery reports.
func UnmetText(unmet []Unmet) []string {
	out := make([]string, 0, len(unmet))
	for _, item := range unmet {
		out = append(out, strings.TrimPrefix(item.Store.String(), "/")+": "+item.Reason)
	}
	return out
}
