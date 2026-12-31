package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type liveFrame struct {
	at    time.Time
	kind  string
	sub   string
	event struct {
		ID       int64  `json:"id"`
		Type     string `json:"type"`
		IssueKey string `json:"issue_key"`
	}
	titles map[string]string
}

type liveFrames struct {
	conn *gws.Conn

	mu     sync.Mutex
	frames []liveFrame
}

func (p *dispatchProcess) dialLive(t *testing.T) *gws.Conn {
	t.Helper()
	conn, response, err := socketDialer(t).Dial("ws://127.0.0.1:"+strconv.Itoa(p.port)+"/ws/live?"+contracts.LiveSocketWebBuildParam+"=dev", http.Header{
		"X-Dispatch-User": {dispatchTestLogin},
	})
	if err != nil {
		status := "no response"
		if response != nil {
			status = response.Status
		}
		t.Fatalf("open the live socket: %v (%s)", err, status)
	}
	return conn
}

func (p *dispatchProcess) openLiveFrames(t *testing.T) *liveFrames {
	t.Helper()
	conn := p.dialLive(t)
	live := &liveFrames{conn: conn}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		for live.read() == nil {
		}
	}()
	t.Cleanup(func() {
		_ = conn.Close()
		testwait.Receive(t, "the live socket's reader to end once the socket closed", ended)
	})
	return live
}

func (l *liveFrames) read() error {
	_, message, err := l.conn.ReadMessage()
	if err != nil {
		return err
	}
	var read struct {
		Type  string          `json:"type"`
		Sub   string          `json:"sub"`
		Event json.RawMessage `json:"event"`
		Maps  struct {
			Titles map[string]string `json:"issue_titles"`
		} `json:"maps"`
	}
	frame := liveFrame{at: time.Now()}
	if json.Unmarshal(message, &read) == nil {
		frame.kind, frame.sub, frame.titles = read.Type, read.Sub, read.Maps.Titles
		if read.Type == "event" {
			_ = json.Unmarshal(read.Event, &frame.event)
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.frames = append(l.frames, frame)
	return nil
}

func (l *liveFrames) subscribe(t *testing.T, sub string, view map[string]any) {
	t.Helper()
	if err := l.conn.WriteJSON(map[string]any{"type": "subscribe", "sub": sub, "view": view}); err != nil {
		t.Fatalf("subscribe %s: %v", sub, err)
	}
}

func (l *liveFrames) from(first int) []liveFrame {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]liveFrame(nil), l.frames[first:]...)
}

func (l *liveFrames) await(t *testing.T, what string, match func(liveFrame) bool) liveFrame {
	t.Helper()
	return testwait.Until(t, what, func() (liveFrame, bool) {
		var last liveFrame
		for _, frame := range l.from(0) {
			if match(frame) {
				return frame, true
			}
			last = frame
		}
		return last, false
	})
}

func timelineOf(from, to time.Time) map[string]any {
	return map[string]any{"kind": "timeline", "query": "",
		"window": map[string]string{"from": from.Format(time.RFC3339Nano), "to": to.Format(time.RFC3339Nano)}}
}

func putDeliverySettings(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := delivery.PutSettings(t.Context(), database.Pool, delivery.DeliverySettings{
		DeployRepo: "acme/widgets", DeployWorkflowPath: ".github/workflows/deploy.yml",
		ProductionJobNames: []string{"release / release"}, PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
		PopulationAuthors: []string{"octocat"},
	}, model.Actor{Kind: "system", ID: "test"}); err != nil {
		t.Fatalf("write the delivery settings: %v", err)
	}
}

func subscribeViews(t *testing.T, live *liveFrames, views []map[string]any) {
	t.Helper()
	for n, view := range views {
		live.subscribe(t, "view-"+strconv.Itoa(n), view)
	}
	for n := range views {
		sub := "view-" + strconv.Itoa(n)
		live.await(t, fmt.Sprintf("the snapshot of view %d", n), func(frame liveFrame) bool {
			return frame.kind == "snapshot" && frame.sub == sub
		})
	}
}
