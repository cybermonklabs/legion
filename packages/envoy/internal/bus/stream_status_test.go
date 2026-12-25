package bus

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"
)

// A filtered StreamStatus over more subjects than one STREAM.INFO answer holds is read in pages,
// and answers the identity, creation and tail of the first. It combines the pages only while each
// is of the stream the first was: a later page of a stream created at another time, as a restore
// between two pages makes it, or carrying another identity, as a stream deleted and made again
// between them does, is refused (errIncompleteSubjectList), never listed under the first page's
// identity and tail. Each row's store pages two of its three subjects at a time, as a server pages
// 100,000, so the second page is asked at offset 1, where the first page's last subject begins it
// (everySubject).
func TestStreamStatusCombinesOnlyPagesOfOneStream(t *testing.T) {
	t.Parallel()
	created := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	first := statusPage(t, created, "stream-1", 7, "mailbox.a", "mailbox.b")
	for _, row := range []struct {
		name    string
		second  subjectsPage
		refused bool
	}{
		{"a second page of the same stream", statusPage(t, created, "stream-1", 9, "mailbox.b", "mailbox.c"), false},
		{"a second page of a stream created later", statusPage(t, created.Add(time.Second), "stream-1", 2, "mailbox.b", "mailbox.c"), true},
		{"a second page of a stream of another identity", statusPage(t, created, "stream-2", 2, "mailbox.b", "mailbox.c"), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pages := map[int]subjectsPage{0: first, 1: row.second}
			status, err := streamStatusOf("mailbox.>", func(offset int) (subjectsPage, error) {
				page, ok := pages[offset]
				if !ok {
					return subjectsPage{}, fmt.Errorf("no page scripted at offset %d", offset)
				}
				return page, nil
			})
			if row.refused {
				if !errors.Is(err, errIncompleteSubjectList) {
					t.Fatalf("the status over %s = %+v, %v; want it refused as %v", row.name, status, err, errIncompleteSubjectList)
				}
				return
			}
			subjects := map[string]uint64{"mailbox.a": 1, "mailbox.b": 1, "mailbox.c": 1}
			if err != nil || status.ID != "stream-1" || !status.Created.Equal(created) || status.LastSequence != 7 || !maps.Equal(status.Subjects, subjects) {
				t.Fatalf("the status over %s = %+v, %v; want stream-1, created at %s, through 7, with the subjects %v", row.name, status, err, created, subjects)
			}
		})
	}
}

// statusPage is one STREAM.INFO answer as streamStatusPageAt decodes it, from the leader of a stream
// created at created, carrying the identity id and holding messages through last: the page that
// lists subjects, one message each, of the three subjects under the read's filter.
func statusPage(t *testing.T, created time.Time, id string, last uint64, subjects ...string) subjectsPage {
	t.Helper()
	counts := map[string]uint64{}
	for _, subject := range subjects {
		counts[subject] = 1
	}
	data, err := json.Marshal(map[string]any{
		"type":    "io.nats.jetstream.api.v1.stream_info_response",
		"total":   3,
		"created": created,
		"config":  map[string]any{"name": "MAILBOXES", "metadata": map[string]string{StreamIDMetadataKey: id}},
		"state":   map[string]any{"first_seq": 1, "last_seq": last, "messages": last, "subjects": counts},
		"cluster": map[string]any{"name": "c", "leader": "s1"},
	})
	if err != nil {
		t.Fatalf("render the scripted answer: %v", err)
	}
	var page subjectsPage
	if err := json.Unmarshal(data, &page); err != nil {
		t.Fatalf("decode the scripted answer: %v", err)
	}
	return page
}

func TestAStreamStatusDecodesItsLostMessages(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		state string
		want  uint64
	}{
		{"no loss reported", `{"messages":3,"first_seq":1,"last_seq":9}`, 0},
		{"three lost messages", `{"messages":3,"first_seq":1,"last_seq":9,"lost":{"msgs":[2,5,8],"bytes":4096}}`, 3},
		{"no lost sequences", `{"messages":3,"first_seq":1,"last_seq":9,"lost":{"msgs":[],"bytes":4096}}`, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			var page subjectsPage
			answer := `{"type":"io.nats.jetstream.api.v1.stream_info_response","config":{"name":"ENVOY_NOTIFICATIONS"},"state":` + row.state + `,"cluster":{"name":"hub","leader":"n1"}}`
			if err := json.Unmarshal([]byte(answer), &page); err != nil {
				t.Fatalf("decode STREAM.INFO: %v", err)
			}
			if got := page.status().LostMessages; got != row.want {
				t.Errorf("lost messages = %d, want %d", got, row.want)
			}
		})
	}
}

// A status takes each source's progress from sources[].seq, the last origin sequence the stream's
// leader stored from it: 0 where the leader reports none, and, for two sources of one stream, whose
// answers name no consumer, the lesser of the two in either order.
func TestAStreamStatusDecodesItsSourcesProgress(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		config, sources string
		want            []StreamSource
	}{
		{name: "one source", config: `{"name":"KV_a","consumer":{"name":"heads_1"}}`, sources: `[{"name":"KV_a","lag":3,"seq":41,"active":100}]`,
			want: []StreamSource{{Name: "KV_a", Consumer: "heads_1", Progress: 41}}},
		{name: "a source that stored nothing", config: `{"name":"KV_a"}`, sources: `[{"name":"KV_a","lag":0,"active":-1}]`,
			want: []StreamSource{{Name: "KV_a"}}},
		{name: "a source the leader reports nothing of", config: `{"name":"KV_a"}`, sources: `[]`,
			want: []StreamSource{{Name: "KV_a"}}},
		{name: "sources of two streams", config: `{"name":"KV_a"},{"name":"KV_b"}`, sources: `[{"name":"KV_b","seq":7},{"name":"KV_a","seq":41}]`,
			want: []StreamSource{{Name: "KV_a", Progress: 41}, {Name: "KV_b", Progress: 7}}},
		{name: "two sources of one stream", config: `{"name":"KV_a","consumer":{"name":"heads_2"}},{"name":"KV_a","consumer":{"name":"heads_1"}}`, sources: `[{"name":"KV_a","seq":41},{"name":"KV_a","seq":9}]`,
			want: []StreamSource{{Name: "KV_a", Consumer: "heads_2", Progress: 9}, {Name: "KV_a", Consumer: "heads_1", Progress: 9}}},
		{name: "two sources of one stream, the other way", config: `{"name":"KV_a","consumer":{"name":"heads_2"}},{"name":"KV_a","consumer":{"name":"heads_1"}}`, sources: `[{"name":"KV_a","seq":9},{"name":"KV_a","seq":41}]`,
			want: []StreamSource{{Name: "KV_a", Consumer: "heads_2", Progress: 9}, {Name: "KV_a", Consumer: "heads_1", Progress: 9}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			var page subjectsPage
			answer := `{"type":"io.nats.jetstream.api.v1.stream_info_response","config":{"name":"ENVOY_NOTIFICATIONS","sources":[` + row.config + `]},"state":{"messages":3,"first_seq":1,"last_seq":9},"sources":` + row.sources + `,"cluster":{"name":"hub","leader":"n1"}}`
			if err := json.Unmarshal([]byte(answer), &page); err != nil {
				t.Fatalf("decode STREAM.INFO: %v", err)
			}
			if got := page.status().Sources; !slices.Equal(got, row.want) {
				t.Errorf("sources = %+v, want %+v", got, row.want)
			}
		})
	}
}

func TestAStreamStatusDecodesItsPeerActivity(t *testing.T) {
	t.Parallel()
	var page subjectsPage
	const answer = `{"type":"io.nats.jetstream.api.v1.stream_info_response","config":{"name":"ENVOY_NOTIFICATIONS"},"state":{"messages":3,"first_seq":1,"last_seq":9},"cluster":{"name":"hub","leader":"n1","replicas":[{"name":"n2","current":true,"active":125000000},{"name":"n3","current":false,"offline":true,"active":61250000000}]}}`
	if err := json.Unmarshal([]byte(answer), &page); err != nil {
		t.Fatalf("decode STREAM.INFO: %v", err)
	}
	peers := page.status().Peers
	if len(peers) != 2 || peers[0].Name != "n2" || peers[0].Active != 125*time.Millisecond || peers[1].Name != "n3" || peers[1].Active != 61*time.Second+250*time.Millisecond {
		t.Fatalf("peer activity = %+v, want n2 at 125ms and n3 at 1m1.25s", peers)
	}
	page.Cluster = nil
	if peers := page.status().Peers; len(peers) != 0 {
		t.Errorf("a response without a cluster gives peers %+v, want none", peers)
	}
}
