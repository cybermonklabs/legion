package main

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
)

type slowLine struct {
	at   time.Time
	text string
}

type slowTrace struct {
	mu    sync.Mutex
	begun time.Time
	lines []slowLine
}

func traceSlow(t *testing.T, url string, logs func() string) *slowTrace {
	t.Helper()
	trace := &slowTrace{begun: time.Now()}
	tap := testnats.Connect(t, url)
	if _, err := tap.Subscribe(">", func(msg *natsgo.Msg) {
		body := string(msg.Data)
		if len(body) > 160 {
			body = body[:160]
		}
		var headers []string
		for _, key := range []string{"Status", "Description", "Envoy-Gap", "Envoy-Stream-Seq"} {
			if value := msg.Header.Get(key); value != "" {
				headers = append(headers, key+"="+value)
			}
		}
		for key, values := range msg.Header {
			if strings.Contains(strings.ToLower(key), "gap") || strings.Contains(strings.ToLower(key), "seq") {
				headers = append(headers, key+"="+strings.Join(values, ","))
			}
		}
		trace.note(fmt.Sprintf("%s reply=%s %v %q", msg.Subject, msg.Reply, headers, body))
	}); err != nil {
		t.Fatal(err)
	}
	if err := tap.Flush(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { trace.report(t, logs()) })
	return trace
}

func (s *slowTrace) note(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lines = append(s.lines, slowLine{at: time.Now(), text: text})
}

func (s *slowTrace) report(t *testing.T, logs string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Since(s.begun) < 10*time.Second {
		return
	}
	widest, wide := 0, time.Duration(0)
	for i := 1; i < len(s.lines); i++ {
		if gap := s.lines[i].at.Sub(s.lines[i-1].at); gap > wide {
			widest, wide = i, gap
		}
	}
	var text strings.Builder
	for i := max(0, widest-140); i < min(len(s.lines), widest+40); i++ {
		if i == widest {
			fmt.Fprintf(&text, "SLOWTRACE ======== %s with nothing on the server\n", wide)
		}
		fmt.Fprintf(&text, "SLOWTRACE %8.3f %s\n", s.lines[i].at.Sub(s.begun).Seconds(), s.lines[i].text)
	}
	for line := range strings.Lines(logs) {
		fmt.Fprintf(&text, "SLOWLOG %s", line)
	}
	t.Errorf("the case took %s\n%s", time.Since(s.begun), text.String())
}
