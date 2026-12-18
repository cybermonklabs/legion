package daemon

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/core/notice"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/notify/publishfixture"
)

// capturedNoticeOutcomes is what the notice core reads from each answer the Envoy listener's
// publish route gives a role publish, as notify's captured fixtures hold them
// (internal/notify/testdata/publish): the stream stored it for the holder; the listener may have
// stored it (503 maybe_stored), which holds the notice as a lost answer does; the holder's delivery
// mode, the listener's grant or the listener's own limit refused it, which sends it on to the
// controller at once; or it failed, which publishes it again on the row's backoff until the
// core's bound. Every answer the fixtures hold is a row, so an answer the listener adds needs a
// row here before its fixture lands.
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

// The notice core reads each captured answer of the listener's publish route as its row says
// (capturedNoticeOutcomes): the answer is replayed by a stand-in listener as it was captured, read
// by notify's PublishKept as the daemon publishes every notice, and mapped by noticeOutcome. A
// kept publish's 202 is the one answer no fixture holds (the fixtures' requests asked to keep
// nothing): it is held, Envoy keeping the message for the role's next session. Every fixture has a
// row and every row a fixture, so an answer neither side names fails here.
//
// The control: a noticeOutcome that read every 403 as the holder's mode refusal would fail on
// 403-publish-denied, and one that read a 413 as a failure would fail on both 413s.
func TestTheNoticeCoreReadsEveryCapturedAnswerOfThePublishRoute(t *testing.T) {
	t.Parallel()
	const dir = "../notify/testdata/publish"
	ids := capturedFixtureIDs(t, dir)
	if len(ids) == 0 {
		t.Fatalf("UNKNOWN: no captured fixture in %s", dir)
	}
	if got, want := ids, slices.Sorted(maps.Keys(capturedNoticeOutcomes)); !slices.Equal(got, want) {
		t.Fatalf("the captured answers are %v, and the table names %v: each answer needs a row", got, want)
	}
	for _, id := range ids {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			fixture, sent, err := publishfixture.Read(dir, id)
			if err != nil {
				t.Fatalf("read the fixture %s: %v", id, err)
			}
			if got, want := noticeOutcome(replayKept(t, fixture, sent)), capturedNoticeOutcomes[id]; got != want {
				t.Fatalf("the notice core reads %s as %+v, want %+v", id, got, want)
			}
		})
	}
	t.Run("202-kept", func(t *testing.T) {
		t.Parallel()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"kept":true,"kept_until":"2026-12-18T07:00:00Z"}`)
		}))
		defer server.Close()
		delivery, err := notify.New(server.URL, "").PublishKept(context.Background(), "notifications.role.legion-acme-acme-9001-architect",
			"a notice", "a notice", "legion-outbox:1", time.Hour)
		if got := noticeOutcome(delivery, err); got != (notice.Outcome{Kind: notice.Held}) {
			t.Fatalf("the notice core reads a kept publish's 202 as %+v, want held", got)
		}
	})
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
		delivery, err := notify.New(server.URL, "").PublishKept(context.Background(), "notifications.role.legion-acme-acme-9001-architect",
			"a notice", "a notice", "legion-outbox:1", time.Hour)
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

// replayKept publishes, through PublishKept, the fixture's topic, message, payload and dedupe key
// to a stand-in listener that answers as the fixture was captured, and answers what PublishKept
// answered.
func replayKept(t *testing.T, fixture publishfixture.Fixture, sent []byte) (notify.Delivery, error) {
	t.Helper()
	var request struct {
		Topic     string `json:"topic"`
		Message   string `json:"message"`
		Payload   string `json:"payload"`
		DedupeKey string `json:"dedupe_key"`
	}
	if err := json.Unmarshal(sent, &request); err != nil {
		t.Fatalf("decode the request %s saved: %v", fixture.Answer, err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for name, value := range fixture.Response.Headers {
			if name != "Content-Length" {
				w.Header().Set(name, value)
			}
		}
		w.WriteHeader(fixture.Response.Status)
		_, _ = io.WriteString(w, fixture.Response.Body)
	}))
	defer server.Close()
	return notify.New(server.URL, "capture-token").PublishKept(context.Background(), request.Topic, request.Message,
		json.RawMessage(request.Payload), request.DedupeKey, time.Hour)
}
