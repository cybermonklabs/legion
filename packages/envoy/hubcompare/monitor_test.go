package hubcompare

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func monitorFixture(t *testing.T, name string, health int, jsz string) Endpoint {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			if r.URL.RawQuery != "" && r.URL.RawQuery != "js-enabled-only=true" {
				t.Error("unexpected healthz query")
			}
			w.WriteHeader(health)
		case "/varz":
			fmt.Fprintf(w, `{"server_name":%q,"server_id":%q,"start":"2026-12-01T00:00:00Z"}`, name, name)
		case "/jsz":
			for _, flag := range []string{"accounts", "streams", "consumers", "config", "raft"} {
				if r.URL.Query().Get(flag) != "true" {
					t.Errorf("missing %s", flag)
				}
			}
			fmt.Fprint(w, jsz)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return Endpoint{Name: name, URL: server.URL}
}

func TestMonitorReadsLocalStatesAndSingleReplicaWatch(t *testing.T) {
	t.Parallel()
	body := `{"server_id":"n0","streams":1,"consumers":1,"total":1,"meta_cluster":{"leader":"n0","cluster_size":3,"replicas":[{"name":"n1","current":true,"lag":0}],"snapshot":{"pending_entries":0}},"account_details":[{"id":"$G","stream_detail":[{"name":"KV_busy","config":{"num_replicas":3,"max_age":0},"state":{"first_seq":1,"last_seq":10,"messages":8,"consumers":1},"cluster":{"leader":"n0","replicas":[{"name":"n1","current":true,"lag":0}]},"consumer_detail":[{"name":"watch","config":{"num_replicas":1}}]}]}]}`
	endpoint := monitorFixture(t, "n0", 200, body)
	snapshot, err := (Monitor{Client: monitorClient(t)}).Read(context.Background(), endpoint)
	if err != nil {
		t.Fatal(err)
	}
	if got := snapshot.Reading.Stores[Store{Account: "$G", Name: "KV_busy"}]; got.First != 1 || got.Last != 10 || got.Messages != 8 {
		t.Fatalf("wrong local state: %+v", got)
	}
	if len(snapshot.Groups) != 2 {
		t.Fatalf("single-replica watch became a required group: %+v", snapshot.Groups)
	}
	if snapshot.PendingEntries == nil || *snapshot.PendingEntries != 0 {
		t.Fatal("explicit pending_entries=0 lost")
	}
	var current Current
	if unmet := current.Observe(time.Now(), []Snapshot{snapshot, {Reading: Reading{Server: "n1", Start: snapshot.Reading.Start}, Healthy: true, Groups: map[string]Group{"metadata": {Leader: "n0"}, "stream/$G/KV_busy": {Leader: "n0"}}}}, []string{"n0", "n1"}); len(unmet) != 0 {
		t.Fatalf("leader's two-server evidence did not pass: %v", unmet)
	}
}

func TestCurrentRequiresLeaderHealthAndZeroLag(t *testing.T) {
	t.Parallel()
	at := time.Now()
	for _, tc := range []struct {
		name             string
		health           bool
		observer, leader string
		current, offline bool
		lag              uint64
		want             bool
	}{
		{"current", true, "n0", "n0", true, false, 0, true},
		{"health alone", true, "n0", "n0", false, false, 0, false},
		{"raft alone", false, "n0", "n0", true, false, 0, false},
		{"one behind entry", true, "n0", "n0", true, false, 1, false},
		{"offline", true, "n0", "n0", true, true, 0, false},
		{"follower not authoritative", true, "n1", "n0", true, false, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := Snapshot{Reading: Reading{Server: tc.observer, Start: at}, Healthy: tc.health, Groups: map[string]Group{"metadata": {Leader: tc.leader, Replicas: []Replica{{Name: "n1", Current: tc.current, Offline: tc.offline, Lag: tc.lag}}}}}
			other := "n1"
			if tc.observer == other {
				other = "n0"
			}
			var current Current
			if unmet := current.Observe(at, []Snapshot{snapshot, {Reading: Reading{Server: other, Start: at}, Healthy: true, Groups: map[string]Group{"metadata": {Leader: tc.leader}}}}, []string{"n0", "n1"}); (len(unmet) == 0) != tc.want {
				t.Fatalf("unmet=%v, want pass %v", unmet, tc.want)
			}
		})
	}
}

func TestMonitorNamesUnclassifiedAndMissingState(t *testing.T) {
	t.Parallel()
	for _, store := range []string{
		`{"name":"lost","state":{"first_seq":1,"last_seq":1,"messages":1}}`,
		`{"name":"lost","config":{"num_replicas":3,"max_age":0}}`,
	} {
		endpoint := monitorFixture(t, "n0", 200, `{"server_id":"n0","streams":1,"consumers":0,"total":1,"account_details":[{"id":"$G","stream_detail":[`+store+`]}]}`)
		snapshot, err := (Monitor{Client: monitorClient(t)}).Read(context.Background(), endpoint)
		if err != nil {
			t.Fatal(err)
		}
		if state := snapshot.Reading.Stores[Store{Account: "$G", Name: "lost"}]; state.Unreadable == "" {
			t.Fatalf("unclassified store has no reason: %+v", state)
		}
	}
}

func TestMonitorRefusesPartialInventoryAndProcessChange(t *testing.T) {
	t.Parallel()
	endpoint := monitorFixture(t, "n0", 200, `{"server_id":"n0","streams":1,"consumers":0,"total":0,"account_details":[]}`)
	if _, err := (Monitor{Client: monitorClient(t)}).Read(context.Background(), endpoint); err == nil || !strings.Contains(err.Error(), "inventory") {
		t.Fatalf("partial inventory accepted: %v", err)
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/varz":
			fmt.Fprintf(w, `{"server_name":"n0","server_id":"id%d","start":"2026-12-01T00:00:00Z"}`, calls.Add(1))
		case "/jsz":
			fmt.Fprint(w, `{"server_id":"id1","streams":0,"consumers":0,"total":0}`)
		case "/healthz":
			w.WriteHeader(200)
		}
	}))
	defer server.Close()
	if _, err := (Monitor{Client: monitorClient(t)}).Read(context.Background(), Endpoint{Name: "n0", URL: server.URL}); err == nil {
		t.Fatal("reading across process restart accepted")
	}
}

func TestMonitorClassifiesInheritedReaderReplicas(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		retention string
		consumer  string
		wantGroup bool
	}{
		{"ephemeral limits watch", `"limits"`, `{"num_replicas":0}`, false},
		{"durable inherits", `"limits"`, `{"num_replicas":0,"durable_name":"reader"}`, true},
		{"ephemeral interest inherits", `"interest"`, `{"num_replicas":0}`, true},
		{"explicit one copy", `"limits"`, `{"num_replicas":1}`, false},
		{"explicit two copies", `"limits"`, `{"num_replicas":2}`, false},
		{"explicit three copies", `"limits"`, `{"num_replicas":3}`, true},
		{"replicas capped by stream", `"limits"`, `{"num_replicas":5}`, true},
		{"unclassified reader", `"limits"`, `{}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"server_id":"n0","streams":1,"consumers":1,"total":1,"account_details":[{"id":"$G","stream_detail":[{"name":"store","config":{"num_replicas":3,"max_age":3600000000000,"retention":%s},"state":{"first_seq":1,"last_seq":1,"messages":1},"consumer_detail":[{"name":"reader","config":%s}]}]}]}`, tc.retention, tc.consumer)
			endpoint := monitorFixture(t, "n0", http.StatusOK, body)
			snapshot, err := (Monitor{Client: monitorClient(t)}).Read(t.Context(), endpoint)
			if err != nil {
				t.Fatal(err)
			}
			if state := snapshot.Reading.Stores[Store{Account: "$G", Name: "store"}]; state.MaxAge != time.Hour {
				t.Fatalf("max_age = %v, want one hour", state.MaxAge)
			}
			if _, exists := snapshot.Groups["consumer/$G/store/reader"]; exists != tc.wantGroup {
				t.Fatalf("required reader = %v, want %v", exists, tc.wantGroup)
			}
		})
	}
}

func monitorClient(t *testing.T) *http.Client {
	t.Helper()
	client := &http.Client{Timeout: time.Second, Transport: http.DefaultTransport.(*http.Transport).Clone()}
	t.Cleanup(client.CloseIdleConnections)
	return client
}

func TestCurrentRequiresBothReadingsToAgreeOnLeader(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, leader := range []string{"", "n1", "n0"} {
		t.Run("follower-reports-"+leader, func(t *testing.T) {
			snapshots := []Snapshot{
				{Reading: Reading{Server: "n0", Start: at}, Healthy: true, Groups: map[string]Group{"metadata": {Leader: "n0", Replicas: []Replica{{Name: "n1", Current: true}}}}},
				{Reading: Reading{Server: "n1", Start: at}, Healthy: true, Groups: map[string]Group{"metadata": {Leader: leader}}},
			}
			var current Current
			if unmet := current.Observe(at, snapshots, []string{"n0", "n1"}); (len(unmet) == 0) != (leader == "n0") {
				t.Fatalf("leader agreement %q: %v", leader, unmet)
			}
		})
	}
}

func TestCurrentNamesGroupWithoutLeaderAndServerThatStillFills(t *testing.T) {
	t.Parallel()
	const (
		leaderless = `{"replicas":[{"name":"n0","current":true},{"name":"n1","offline":true},{"name":"n2"}]}`
		behind     = `{"leader":"n2","replicas":[{"name":"n0"},{"name":"n1","offline":true}]}`
		longer     = `{"first_seq":1,"last_seq":10,"messages":10}`
		whole      = `{"first_seq":1,"last_seq":9,"messages":9}`
		fewer      = `{"first_seq":1,"last_seq":9,"messages":8}`
		shorter    = `{"first_seq":1,"last_seq":8,"messages":8}`
		unreadable = `{}`
		absent     = ""
		n0Fills    = "no leader although n0 and n2 run; n0 still fills"
		n2Fills    = "no leader although n0 and n2 run; n2 still fills"
		notShown   = "no leader although n0 and n2 run; the stores don't show which server lacks messages: compare the two as the README says before you stop one (README section: Compare the two servers)"
	)
	type held [2][2]string
	unled, same := [2]string{leaderless, leaderless}, held{{whole, whole}, {whole, whole}}
	twice := func(h held) [2]held { return [2]held{h, h} }
	for _, tc := range []struct {
		name           string
		clusters       [2]string
		health         [2]int
		readings       [2]held
		want, unwanted string
	}{
		{"the survivor fails its health check", unled, [2]int{503, 200}, twice(held{{whole, whole}, {shorter, whole}}), n2Fills, "n0 still fills"},
		{"both answer 200 and one is behind in one store", unled, [2]int{200, 200}, twice(held{{whole, shorter}, {whole, whole}}), n0Fills, "n2 still fills"},
		{"each is behind in one store", unled, [2]int{503, 200}, twice(held{{shorter, whole}, {whole, shorter}}), notShown, "still fills"},
		{"one holds fewer messages up to the same last number", unled, [2]int{200, 200}, twice(held{{fewer, whole}, {whole, whole}}), n0Fills, "n2 still fills"},
		{"both hold the same", unled, [2]int{503, 200}, twice(same), notShown, "still fills"},
		{"a message stored after the first server is read", unled, [2]int{200, 200}, [2]held{{{shorter, whole}, {whole, whole}}, {{whole, whole}, {longer, whole}}}, notShown, "still fills"},
		{"a message stored after the second server is read", unled, [2]int{200, 200}, [2]held{{{whole, whole}, {shorter, whole}}, {{longer, whole}, {whole, whole}}}, notShown, "still fills"},
		{"a message that expires between the two reads", unled, [2]int{200, 200}, [2]held{same, {{fewer, whole}, {whole, whole}}}, notShown, "still fills"},
		{"a store made again between the two reads", unled, [2]int{200, 200}, [2]held{{{longer, whole}, {longer, whole}}, {{shorter, whole}, {longer, whole}}}, notShown, "still fills"},
		{"a store deleted between the two reads", unled, [2]int{200, 200}, [2]held{same, {{whole, absent}, {whole, whole}}}, notShown, "still fills"},
		{"a count that grows up to the same last number", unled, [2]int{200, 200}, [2]held{{{fewer, whole}, {fewer, whole}}, {{fewer, whole}, {whole, whole}}}, notShown, "still fills"},
		{"one store cannot be read", unled, [2]int{200, 200}, twice(held{{shorter, unreadable}, {whole, whole}}), notShown, "still fills"},
		{"one store could not be read before", unled, [2]int{200, 200}, [2]held{{{shorter, unreadable}, {whole, whole}}, {{shorter, whole}, {whole, whole}}}, notShown, "still fills"},
		{"not yet listed where it fills", [2]string{"", leaderless}, [2]int{503, 200}, twice(held{{whole, absent}, {whole, whole}}), n0Fills, "agreed leader"},
		{"both answer 503", unled, [2]int{503, 503}, twice(held{{shorter, whole}, {whole, whole}}), n0Fills, "n2 still fills"},
		{"only behind", [2]string{behind, behind}, [2]int{503, 200}, twice(same), "agreed leader", "no leader"},
		{"one server names a leader", [2]string{leaderless, behind}, [2]int{503, 200}, twice(same), "agreed leader", "no leader"},
		{"no group status", [2]string{"null", "null"}, [2]int{503, 200}, twice(same), "agreed leader", "no leader"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
			var current Current
			var reasons []string
			for second, stores := range tc.readings {
				var snapshots []Snapshot
				for i, name := range []string{"n0", "n2"} {
					readers, count := "", 0
					if tc.clusters[i] != "" {
						readers, count = `{"name":"reader","config":{"num_replicas":3},"cluster":`+tc.clusters[i]+`}`, 1
					}
					var streams []string
					for store, state := range stores[i] {
						if state != absent {
							streams = append(streams, fmt.Sprintf(`{"name":%q,"config":{"num_replicas":3,"max_age":0},"state":%s,"cluster":{"leader":"n2","replicas":[{"name":"n0","current":true}]},"consumer_detail":[%s]}`, []string{"MAIN", "KV_keys"}[store], state, []string{readers, ""}[store]))
						}
					}
					body := fmt.Sprintf(`{"server_id":%q,"streams":%d,"consumers":%d,"total":1,"meta_cluster":{"leader":"n2","cluster_size":3,"replicas":[{"name":"n0","current":true}]},"account_details":[{"id":"$G","stream_detail":[%s]}]}`, name, len(streams), count, strings.Join(streams, ","))
					snapshot, err := (Monitor{Client: monitorClient(t)}).Read(t.Context(), monitorFixture(t, name, tc.health[i], body))
					if err != nil {
						t.Fatal(err)
					}
					snapshots = append(snapshots, snapshot)
				}
				reasons = nil
				for _, reason := range current.Observe(at.Add(time.Duration(second)*5*time.Second), snapshots, []string{"n0", "n2"}) {
					if strings.HasPrefix(reason, "consumer/$G/MAIN/reader: ") {
						reasons = append(reasons, reason)
					}
				}
			}
			if len(reasons) != 1 || !strings.Contains(reasons[0], tc.want) || strings.Contains(reasons[0], tc.unwanted) {
				t.Fatalf("reader's reason = %q, want %q without %q", reasons, tc.want, tc.unwanted)
			}
		})
	}
}

func TestCurrentNamesAServerOnlyAfterAReadingWithinTheMinute(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name         string
		gap, restart time.Duration
		named        bool
	}{
		{"a minute later", time.Minute, 0, true},
		{"more than a minute later", 61 * time.Second, 0, false},
		{"after a restart", 5 * time.Second, time.Second, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var current Current
			for i, named := range []bool{false, tc.named} {
				var snapshots []Snapshot
				for peer, last := range []uint64{9, 8} {
					snapshots = append(snapshots, Snapshot{
						Reading: Reading{Server: []string{"n0", "n1"}[peer], Start: at.Add(time.Duration(i*peer) * tc.restart), Stores: map[Store]State{{Account: "$G", Name: "MAIN"}: {First: 1, Last: last, Messages: last}}},
						Healthy: true,
						Groups:  map[string]Group{"metadata": {Replicas: []Replica{{Name: "n0"}, {Name: "n1"}, {Name: "n2", Offline: true}}}},
					})
				}
				unmet := strings.Join(current.Observe(at.Add(time.Duration(i)*tc.gap), snapshots, []string{"n0", "n1"}), "\n")
				if strings.Contains(unmet, "n1 still fills") != named || !strings.Contains(unmet, NoLeader) {
					t.Fatalf("reading %d names the server that still fills or names none: %q, want named=%v", i, unmet, named)
				}
			}
		})
	}
}

func TestMonitorReadAllFencesRestartBetweenPeerReadings(t *testing.T) {
	t.Parallel()
	var restarted atomic.Bool
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/varz":
			id := "before"
			if restarted.Load() {
				id = "after"
			}
			fmt.Fprintf(w, `{"server_name":"n0","server_id":%q,"start":"2026-12-01T00:00:00Z"}`, id)
		case "/jsz":
			fmt.Fprint(w, `{"server_id":"before","streams":0,"consumers":0,"total":0}`)
		case "/healthz":
			w.WriteHeader(http.StatusOK)
		}
	}))
	t.Cleanup(first.Close)
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/varz":
			fmt.Fprint(w, `{"server_name":"n1","server_id":"n1","start":"2026-12-01T00:00:00Z"}`)
		case "/jsz":
			restarted.Store(true)
			fmt.Fprint(w, `{"server_id":"n1","streams":0,"consumers":0,"total":0}`)
		case "/healthz":
			w.WriteHeader(http.StatusOK)
		}
	}))
	t.Cleanup(second.Close)
	_, err := (Monitor{Client: monitorClient(t)}).ReadAll(t.Context(), []Endpoint{{Name: "n0", URL: first.URL}, {Name: "n1", URL: second.URL}})
	if err == nil || !strings.Contains(err.Error(), "n0 restarted") {
		t.Fatalf("restart between peer readings was not fenced: %v", err)
	}
}

func TestCurrentAsksAgainOnceAGroupHasNoLeader(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	replicas := func(current bool) []Replica {
		return []Replica{{Name: "n0"}, {Name: "n1", Current: current}, {Name: "n2", Offline: true}}
	}
	for _, tc := range []struct {
		name  string
		after Group
	}{
		{"no leader", Group{Replicas: replicas(false)}},
		{"status not read", Group{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var current Current
			for i, step := range []struct {
				group Group
				whole bool
			}{
				{Group{Leader: "n0", Replicas: replicas(true)}, true},
				{Group{Leader: "n0", Replicas: replicas(false)}, true},
				{tc.after, false},
				{Group{Leader: "n0", Replicas: replicas(false)}, false},
				{Group{Leader: "n0", Replicas: replicas(true)}, true},
			} {
				snapshots := []Snapshot{
					{Reading: Reading{Server: "n0", Start: at}, Healthy: true, Groups: map[string]Group{"metadata": step.group}},
					{Reading: Reading{Server: "n1", Start: at}, Healthy: true, Groups: map[string]Group{"metadata": step.group}},
				}
				if unmet := current.Observe(at.Add(time.Duration(i)*5*time.Second), snapshots, []string{"n0", "n1"}); (len(unmet) == 0) != step.whole {
					t.Fatalf("the group kept or lost its pass at reading %d: %v, want whole=%v", i, unmet, step.whole)
				}
			}
		})
	}
}
