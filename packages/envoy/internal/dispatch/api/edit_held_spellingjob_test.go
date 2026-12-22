//go:build spellingjob

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// editAnswer is one build's whole answer to an edit through the edits route: the status, the code
// and the error it served, the document's versions before and after, and the latest version's
// markdown. Main's comes from main's harness (zz_mainholds.sh's TestZZMainEditAnswers), in the JSON
// these tags name.
type editAnswer struct {
	Status         int    `json:"status"`
	Code           string `json:"code"`
	Error          string `json:"error"`
	VersionsBefore int    `json:"versions_before"`
	VersionsAfter  int    `json:"versions_after"`
	Stored         string `json:"stored"`
}

// mainEditAnswers is main's answer to each edit of the held edit row, by its row's name
// ("readable", "misread"), from the JSON file SPELLINGJOB_MAIN_EDIT_ANSWERS names, which main's
// harness writes in the same Job; nil where it names none, which fails the full run.
func mainEditAnswers(t *testing.T) map[string]editAnswer {
	t.Helper()
	path := os.Getenv("SPELLINGJOB_MAIN_EDIT_ANSWERS")
	if path == "" {
		if jobFull() {
			t.Fatal("SPELLINGJOB_MAIN_EDIT_ANSWERS names no file of main's answers to the held edits: run main's harness first")
		}
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read main's answers to the held edits: %v", err)
	}
	var answers map[string]editAnswer
	if err := json.Unmarshal(raw, &answers); err != nil {
		t.Fatalf("read main's answers to the held edits from %s: %v", path, err)
	}
	return answers
}

// spellingEventCountsOf is each event of docs.SpellingEventsMetric registry serves, as /metrics
// scrapes it.
func spellingEventCountsOf(t *testing.T, registry *metrics.Registry) map[string]int {
	t.Helper()
	recorder := httptest.NewRecorder()
	registry.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	counts := map[string]int{}
	for line := range strings.Lines(recorder.Body.String()) {
		rest, held := strings.CutPrefix(line, docs.SpellingEventsMetric+`{event="`)
		if !held {
			continue
		}
		event, value, _ := strings.Cut(rest, `"} `)
		count, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil {
			t.Fatalf("read the series line %q: %v", line, err)
		}
		counts[event] = count
	}
	return counts
}

// loggingJobServer is jobServer whose document service writes its lines to logger.
func loggingJobServer(t *testing.T, settle time.Duration, logger *slog.Logger) (http.Handler, *docs.Service, model.Issue) {
	t.Helper()
	var service *docs.Service
	handler, _, _, _ := newInteractionServer(t, func(database *store.Store) docs.API {
		service = docs.New(docs.Deps{Store: database, Settle: settle, MarkWait: 50 * time.Millisecond, Identity: headerIdentity(database), Logger: logger})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), service) })
		return service
	})
	return handler, service, createArtifactIssue(t, handler)
}

// An edit through the edits route past H whose hold path finds no rendering the reader takes
// (every reading refused, pmdoc.PlantHoldRefusalForTest), into a document whose room a browser
// holds open, answers as main's build answers the same edit in the same Job (mainEditAnswers):
// where main's bytes read the title back, with main's status and main's stored bytes; where the
// title's second line opens a heading in them, with main's status and code and no new version,
// main having refused the replace at its own read-back of the block, in other words than this
// build's judgement of main's bytes. Either way the write logs its stop at the hold bound once,
// naming the edit, is counted once, retries nothing and logs no loss. Each row prints both builds'
// status, code and words.
//
//nolint:paralleltest // it records every spelling and owner-lock hold of the process (recordJob), slows every spelling of it and plants a refusal of its hold path's readings.
func TestJobRowAnEditPastTheHoldBoundWithNoReadableRendering(t *testing.T) {
	record := recordJob(t)
	answers := mainEditAnswers(t)
	const hold, slowed = 50 * time.Millisecond, 200 * time.Millisecond
	const planted = "Planted."
	for _, row := range []struct {
		name, title string
		misread     bool
	}{
		{name: "readable", title: "a&#10;b"},
		{name: "misread", title: "a&#10;# b", misread: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			logs := &storetest.LockedLog{}
			handler, service, issue := loggingJobServer(t, 300*time.Millisecond, slog.New(slog.NewTextHandler(logs, nil)))
			artifact := uploadIssueDocument(t, handler, issue.Key, "planted.md", planted+"\n\nsee [x](https://u.test \"a\")\n")
			peer := connectBrowserPeer(t, service, artifact.ID)
			testcleanup.Add(t, peer.close)
			awaitIdle(t, service)
			head := editAnswer{VersionsBefore: len(documentVersions(t, handler, artifact.ID))}
			registry := metrics.New()
			service.RegisterSpellingEvents(registry)
			service.SetSpellPlacesForTest(placesOf(), hold)
			request := newDispatchRequest(t, http.MethodPost, "/api/v1/artifacts/"+artifact.ID+"/edits", map[string]any{"ops": []map[string]any{{
				"op": "replace", "find": `[x](https://u.test "a")`, "with": `[x](https://u.test "` + row.title + `")`,
			}}}, "alice")
			record.take()
			restorePlant := sync.OnceFunc(pmdoc.PlantHoldRefusalForTest(planted, -1, false))
			testcleanup.Add(t, restorePlant)
			restore := sync.OnceFunc(pmdoc.SlowSpellingsForTest(slowed))
			testcleanup.Add(t, restore)

			response, took := servedTimed(handler, request)
			restore()
			restorePlant()
			holds, spellings := record.take()
			awaitIdle(t, service)

			head.Status = response.Code
			if response.Code != http.StatusOK {
				body := decodeBody[struct {
					Code  string `json:"code"`
					Error string `json:"error"`
				}](t, response)
				head.Code, head.Error = body.Code, body.Error
			}
			versions := documentVersions(t, handler, artifact.ID)
			head.VersionsAfter = len(versions)
			head.Stored = versionMarkdown(t, handler, artifact.ID, versions[len(versions)-1].Number)
			var own []jobSpelling
			for _, s := range spellings {
				if s.artifactID == artifact.ID && s.path != "settlement" {
					own = append(own, s)
				}
			}
			counts := spellingEventCountsOf(t, registry)
			mainFields := "main_status=- main_code=- main_error=- main_versions_new=- main_stored=-"
			if answers != nil {
				main, ok := answers[row.name]
				if !ok {
					t.Fatalf("main's answers name no edit %s", row.name)
				}
				mainFields = fmt.Sprintf("main_status=%d main_code=%q main_error=%q main_versions_new=%d main_stored=%q",
					main.Status, main.Code, main.Error, main.VersionsAfter-main.VersionsBefore, main.Stored)
				if head.Status != main.Status {
					t.Errorf("the edit answered %d, and main answered %d", head.Status, main.Status)
				}
				if !row.misread && head.Stored != main.Stored {
					t.Errorf("the edit stored %q, and main stored %q", head.Stored, main.Stored)
				}
				if row.misread && head.Code != main.Code {
					t.Errorf("the edit was refused with code %q, and main with %q", head.Code, main.Code)
				}
				if row.misread && (head.VersionsAfter != head.VersionsBefore || main.VersionsAfter != main.VersionsBefore) {
					t.Errorf("the refused edit left %d versions of %d, and main %d of %d, want no new version in either", head.VersionsAfter, head.VersionsBefore, main.VersionsAfter, main.VersionsBefore)
				}
			}
			printRow("hold-path/edit-no-readable-rendering", "edit", took, holds, own, "row="+row.name,
				fmt.Sprintf("head_status=%d head_code=%q head_error=%q head_versions_new=%d head_stored=%q", head.Status, head.Code, head.Error, head.VersionsAfter-head.VersionsBefore, head.Stored),
				mainFields, fmt.Sprintf("counts=%v", counts))
			want := map[string]int{"hold-bound": 1, "work-bound": 0, "retry": 0, "under-lock": 0, "deferral": 0}
			if !maps.Equal(counts, want) {
				t.Errorf("the series counts %v, want %v", counts, want)
			}
			lines := logs.Lines("dispatch: a write took the hold path at the hold bound")
			if strings.Count(lines, "\n") != 1 || !strings.Contains(lines, " cause=hold-bound") || !strings.Contains(lines, " path=edit") {
				t.Errorf("the hold-bound lines are %q, want one, naming the edit", lines)
			}
			if lost := logs.Lines("in its nearest spelling"); lost != "" {
				t.Errorf("the edit logged losses no stop counted:\n%s", lost)
			}
		})
	}
}
