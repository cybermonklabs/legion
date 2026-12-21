package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/core/notice"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/notify/publishfixture"
)

// capturedNoticeOutcomes is what the notice core reads from each answer the Envoy listener's
// publish route gives a role publish, as notify's captured fixtures hold them
// (internal/notify/testdata/publish): the stream stored it for the holder; the listener may have
// stored it (503 maybe_stored), which holds the notice as a lost answer does; the holder's delivery
// mode, the listener's grant or the listener's own limit refused it, which writes it on its issue
// with one alert; or it failed, which retries the publish on the row's backoff within the bound.
// Every answer the fixtures hold must have a row here.
var capturedNoticeOutcomes = map[string]notice.Outcome{
	"200-holder":                              {Kind: notice.Stored},
	"200-duplicate":                           {Kind: notice.Stored},
	"403-capability":                          {Kind: notice.Refused, Why: notice.RefusedMode},
	"403-publish-denied":                      {Kind: notice.Refused, Why: notice.RefusedDenied},
	"413-body":                                {Kind: notice.Refused, Why: notice.RefusedMessage},
	"413-forward-too-large":                   {Kind: notice.Refused, Why: notice.RefusedMessage},
	"404-unclaimed":                           {Kind: notice.Failed},
	"404-lapsed-gone":                         {Kind: notice.Failed},
	"404-lapsed-unresponsive":                 {Kind: notice.Failed},
	"504-delivery-failed":                     {Kind: notice.Failed},
	"504-receipt-timeout":                     {Kind: notice.Failed},
	"401-unauthorized":                        {Kind: notice.Failed},
	"421-host":                                {Kind: notice.Failed},
	"500-claim-unreadable":                    {Kind: notice.Failed},
	"503-starting":                            {Kind: notice.Failed},
	"503-identity-unchecked":                  {Kind: notice.Failed},
	"503-bus-unanswered":                      {Kind: notice.Failed},
	"503-maybe-stored-in-process":             {Kind: notice.Held},
	"503-stored-copy-unreadable":              {Kind: notice.Failed},
	"503-stored-copy-unreadable-maybe-stored": {Kind: notice.Held},
}

var capturedKeptNoticeOutcomes = map[string]notice.Outcome{
	"200-holder":                  {Kind: notice.Stored},
	"202-unclaimed":               {Kind: notice.Held},
	"403-capability":              {Kind: notice.Refused, Why: notice.RefusedMode},
	"403-publish-denied":          {Kind: notice.Refused, Why: notice.RefusedDenied},
	"503-maybe-stored-in-process": {Kind: notice.Held},
}

// The notice core reads each captured answer of the listener's publish route as its row says
// (capturedNoticeOutcomes): the answer is replayed by a stand-in listener as it was captured, read
// by the same kept HTTP method the daemon uses, and mapped by noticeOutcome. A 202 is held:
// Envoy is keeping the message for the next session. Every captured answer must have a mapping.
//
// The control: a noticeOutcome that read every 403 as the holder's mode refusal would fail on
// 403-publish-denied, and one that read a 413 as a failure would fail on both 413s.
func TestTheNoticeCoreReadsEveryCapturedAnswerOfThePublishRoute(t *testing.T) {
	t.Parallel()
	for _, set := range []struct {
		name string
		dir  string
		want map[string]notice.Outcome
	}{
		{name: "legacy", dir: "../notify/testdata/publish", want: capturedNoticeOutcomes},
		{name: "kept", dir: "../notify/testdata/publish-kept", want: capturedKeptNoticeOutcomes},
	} {
		t.Run(set.name, func(t *testing.T) {
			ids := capturedFixtureIDs(t, set.dir)
			if len(ids) == 0 {
				t.Fatalf("UNKNOWN: no captured fixture in %s", set.dir)
			}
			if want := slices.Sorted(maps.Keys(set.want)); !slices.Equal(ids, want) {
				t.Fatalf("the captured answers are %v, and the table names %v: each answer needs a row", ids, want)
			}
			for _, id := range ids {
				t.Run(id, func(t *testing.T) {
					t.Parallel()
					fixture, sent, err := publishfixture.Read(set.dir, id)
					if err != nil {
						t.Fatalf("read the fixture %s: %v", id, err)
					}
					if got, want := noticeOutcome(replayKept(t, fixture, sent)), set.want[id]; got != want {
						t.Fatalf("the notice core reads %s as %+v, want %+v", id, got, want)
					}
				})
			}
		})
	}
	// A kept publish whose answer was lost is held: the listener may have kept the message, so the
	// core waits for Envoy's keep rather than publishing it again (rule 3 of the notice-delivery
	// model, cybermonklabs/legion#10368).
	t.Run("lost-answer", func(t *testing.T) {
		t.Parallel()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				_ = conn.Close()
			}
		}))
		defer server.Close()
		delivery, err := notify.New(server.URL, "").WithSourceSession(dispatch.DaemonSession("ACME")).PublishKeptNotice(context.Background(), "notifications.role.legion-acme-acme-9001-architect",
			"a notice", "a notice", "legion-outbox:1", time.Hour)
		if !errors.Is(err, notify.ErrAnswerLost) {
			t.Fatalf("the connection closed after the request: got %+v, %v; want an uncertain answer", delivery, err)
		}
		if got := noticeOutcome(delivery, err); got != (notice.Outcome{Kind: notice.Held}) {
			t.Fatalf("the notice core reads a kept publish whose answer was lost (%v) as %+v, want held", err, got)
		}
	})
}

// capturedFixtureIDs is the id of each captured fixture in dir, sorted.
func capturedFixtureIDs(t *testing.T, dir string) []string {
	t.Helper()
	matches, err := filepath.Glob(dir + "/*.json")
	if err != nil {
		t.Fatalf("list the captured fixtures: %v", err)
	}
	var ids []string
	for _, path := range matches {
		base := path[len(dir)+1:]
		ids = append(ids, base[:len(base)-len(".json")])
	}
	slices.Sort(ids)
	return ids
}

// replayKept plays back a captured answer through the daemon's kept publication method.
func replayKept(t *testing.T, fixture publishfixture.Fixture, sent []byte) (notify.Delivery, error) {
	t.Helper()
	var request struct {
		Topic         string `json:"topic"`
		Message       string `json:"message"`
		Payload       string `json:"payload"`
		DedupeKey     string `json:"dedupe_key"`
		SourceSession string `json:"source_session"`
	}
	if err := json.Unmarshal(sent, &request); err != nil {
		t.Fatalf("decode the request %s saved: %v", fixture.Answer, err)
	}
	wantSource := request.SourceSession
	if wantSource == "" {
		wantSource = "legion-daemon:ACME"
	}
	project, ok := strings.CutPrefix(wantSource, "legion-daemon:")
	if !ok || project == "" {
		t.Fatalf("fixture %s has invalid daemon source session %q", fixture.Answer, wantSource)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var wire struct {
			SourceSession string `json:"source_session"`
			Keep          bool   `json:"keep"`
			KeepFor       string `json:"keep_for"`
		}
		if err := json.NewDecoder(r.Body).Decode(&wire); err != nil || !wire.Keep || wire.KeepFor != "60m" || wire.SourceSession != wantSource {
			t.Errorf("publish request: %+v, %v; want the daemon's kept notice for one hour", wire, err)
		}
		for name, value := range fixture.Response.Headers {
			if name != "Content-Length" {
				w.Header().Set(name, value)
			}
		}
		w.WriteHeader(fixture.Response.Status)
		_, _ = io.WriteString(w, fixture.Response.Body)
	}))
	defer server.Close()
	return notify.New(server.URL, "capture-token").WithSourceSession(dispatch.DaemonSession(project)).PublishKeptNotice(context.Background(), request.Topic, request.Message,
		json.RawMessage(request.Payload), request.DedupeKey, time.Hour)
}
