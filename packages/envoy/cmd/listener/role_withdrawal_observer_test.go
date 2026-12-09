package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// indexRequestCost observes only complete client-to-server publications. A server advisory or
// response is never mistaken for a listener write. Every listener connection used by the measured
// operation reaches the same proxy; fixture writes occur while the observer is inactive.
type indexRequestCost struct {
	mu             sync.Mutex
	active         bool
	requests, data map[string]int
	trace          []string
	connections    []*nats.Conn
}

func watchIndexRequestCost(t *testing.T, target string) (*testnats.Proxy, *indexRequestCost) {
	t.Helper()
	cost := &indexRequestCost{}
	proxy := testnats.StartObservedProxy(t, target, func(subject string, body []byte) {
		cost.mu.Lock()
		defer cost.mu.Unlock()
		if !cost.active {
			return
		}
		kind := subject
		if strings.HasPrefix(subject, "$JS.API.") {
			if bytes.HasPrefix(body, []byte("NATS/1.0\r\n")) {
				if _, payload, found := bytes.Cut(body, []byte("\r\n\r\n")); found {
					body = payload
				}
			}
			var request struct {
				Filter string `json:"subjects_filter"`
				Next   string `json:"next_by_subj"`
				Last   string `json:"last_by_subj"`
			}
			_ = json.Unmarshal(body, &request)
			if filter := request.Filter + request.Next + request.Last; filter != "" {
				kind += " filter=" + filter
			}
			cost.requests[kind]++
		} else {
			cost.data[kind]++
		}
		cost.trace = append(cost.trace, kind)
	})
	return proxy, cost
}

func (c *indexRequestCost) start(t *testing.T, connections ...*nats.Conn) {
	t.Helper()
	for _, conn := range connections {
		if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests, c.data, c.trace = map[string]int{}, map[string]int{}, nil
	c.connections, c.active = connections, true
}

// Each PUB callback runs before its bytes cross the proxy. An answered operation and a flush
// therefore bound the reading without a quiet interval or a server-generated marker publication.
// Relay rows additionally await actual consumer acknowledgement floors and completed handovers.
func (c *indexRequestCost) counts(t *testing.T) (map[string]int, map[string]int) {
	t.Helper()
	for _, conn := range c.connections {
		if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.active = false
	t.Logf("whole-request client API=%#v data=%#v trace=%v", c.requests, c.data, c.trace)
	return maps.Clone(c.requests), maps.Clone(c.data)
}
