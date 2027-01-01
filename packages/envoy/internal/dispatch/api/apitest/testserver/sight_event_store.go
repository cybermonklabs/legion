//go:build testhooks

package testserver

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

const SightHiddenStage = "planted111stage"

type SightEventStore struct {
	mu         sync.Mutex
	statements []string
	url        string
}

var (
	sightStoreProject = regexp.MustCompile(`project = '([A-Z0-9]+)'`)
	sightStoreIssue   = regexp.MustCompile(`'([A-Z0-9]+-[0-9]+)'`)
)

func NewSightEventStore(t *testing.T) *SightEventStore {
	t.Helper()
	events := &SightEventStore{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent, _ := io.ReadAll(r.Body)
		statement := string(sent)
		events.mu.Lock()
		events.statements = append(events.statements, statement)
		events.mu.Unlock()
		asked := sightStoreProject.FindStringSubmatch(statement)
		if asked == nil {
			return
		}
		project, stage := asked[1], "implementer"
		if project == "HIDDEN" {
			stage = SightHiddenStage
		}
		switch {
		case strings.Contains(statement, "FROM events.issue_segment_figures\n"):
			for _, issue := range sightStoreIssue.FindAllStringSubmatch(statement, -1) {
				_, _ = fmt.Fprintf(w, `{"project":%q,"issue_key":%q,"issue_type":"bug","kind":"stage","segment":%q,"segments":1,"minutes":60,"open":0,"computed_at":"2026-12-21 05:00:00.000"}`+"\n", project, issue[1], stage)
			}
		case strings.Contains(statement, "FROM events.issue_stage_figures\n"):
			for _, issue := range sightStoreIssue.FindAllStringSubmatch(statement, -1) {
				_, _ = fmt.Fprintf(w, `{"project":%q,"issue_key":%q,"issue_type":"bug","stage":%q,"visits":1,"minutes":60,"open_since":null,"computed_at":"2026-12-21 05:00:00.000"}`+"\n", project, issue[1], stage)
			}
		case strings.Contains(statement, "FROM events.stage_stats("):
			_, _ = fmt.Fprintf(w, `{"project":%q,"issue_type":"bug","kind":"stage","segment":%q,"ended":2,"hours":1.5}`+"\n", project, stage)
		case strings.Contains(statement, "FROM events.issue_type_summaries("):
			_, _ = fmt.Fprintf(w, `{"project":%q,"issue_type":"bug","finished":3,"open_visits":1,"open_visit_minutes":[90.5]}`+"\n", project)
		}
	}))
	testcleanup.Add(t, server.Close)
	events.url = server.URL
	return events
}

func (s *SightEventStore) Reader() *telemetry.Reader {
	return telemetry.NewReader(telemetry.Config{URL: s.url, Read: telemetrytest.DispatchReader})
}

func (s *SightEventStore) Take() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	taken := s.statements
	s.statements = nil
	return taken
}
