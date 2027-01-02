//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// dumpScenarioEvents is evidence only. A tree-stop driver calls it when a resume wait times out, so
// the case's evidence directory holds Dispatch's event log of every issue of the scenario: the keys
// it names, then every other issue the projects list. Each issue's log is read from
// GET /api/v2/issues/{key}/events, every page, and written as one JSON array of Dispatch's own
// events (id, seq, type, actor, payload: the changed fields) to <name>-events-<key>.json. It fails
// nothing and stops nothing: each error is logged and the next issue is read.
func dumpScenarioEvents(t *testing.T, base, name string, projects []string, keys ...string) {
	t.Helper()
	dir := os.Getenv("LEGION_E2E_COMPOSED_EVIDENCE")
	if dir == "" {
		t.Log("event dump: LEGION_E2E_COMPOSED_EVIDENCE names no directory; no dump written")
		return
	}
	keys = slices.Clone(keys)
	for _, project := range projects {
		var listed wholeList[struct {
			Key string `json:"key"`
		}]
		if err := dumpRead(base, "/api/v2/issues?limit=250&project="+url.QueryEscape(project), &listed); err != nil {
			t.Logf("event dump: list the issues of project %s: %v", project, err)
			continue
		}
		for _, issue := range listed {
			if issue.Key != "" && !slices.Contains(keys, issue.Key) {
				keys = append(keys, issue.Key)
			}
		}
	}
	for _, key := range keys {
		events, err := dumpIssueEvents(base, key)
		if err != nil {
			t.Logf("event dump: read the events of %s (%d read before the error): %v", key, len(events), err)
		}
		if events == nil {
			continue
		}
		body, err := json.MarshalIndent(events, "", "  ")
		if err != nil {
			t.Logf("event dump: encode the events of %s: %v", key, err)
			continue
		}
		path := filepath.Join(dir, name+"-events-"+key+".json")
		if err := os.WriteFile(path, append(body, '\n'), 0o644); err != nil {
			t.Logf("event dump: write %s: %v", path, err)
			continue
		}
		t.Logf("event dump: %d events of %s written to %s", len(events), key, path)
	}
}

// dumpIssueEvents pages one issue's event log in sequence order, 200 events (Dispatch's largest
// page) at a time, until a short page.
func dumpIssueEvents(base, key string) ([]json.RawMessage, error) {
	const page = 200
	all := []json.RawMessage{}
	after := -1
	for range 100 {
		path := issueEventsPath(key, fmt.Sprintf("limit=%d", page))
		if after >= 0 {
			path += fmt.Sprintf("&after=%d", after)
		}
		var events pageRows[json.RawMessage]
		if err := dumpRead(base, path, &events); err != nil {
			return all, err
		}
		all = append(all, events...)
		if len(events) < page {
			return all, nil
		}
		var last struct {
			Seq int `json:"seq"`
		}
		if err := json.Unmarshal(events[len(events)-1], &last); err != nil || last.Seq <= after {
			return all, fmt.Errorf("page after %d ends at an unreadable or earlier sequence %d: %v", after, last.Seq, err)
		}
		after = last.Seq
	}
	return all, fmt.Errorf("more than 100 pages")
}

// dumpRead is one GET as the scratch session, with its own short deadline, so a dump never holds a
// failing test for long.
func dumpRead(base, path string, into any) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return err
	}
	request.Header.Set("X-Dispatch-Test-Call", "1")
	bearing(scratchAgentToken)(request)
	response, err := scratchDispatchClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return err
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s = %d: %s", path, response.StatusCode, body)
	}
	return json.Unmarshal(body, into)
}
