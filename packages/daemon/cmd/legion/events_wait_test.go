package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/execfile"
)

const eventsWaitSubject = "notifications.github.example.repo.pr.42.comment"

//nolint:paralleltest // it sets environment variables of the whole process (eventsWaitEnvironment).
func TestEventsWaitPrintsOnlyAMatchingEnvelope(t *testing.T) {
	matching := eventsWaitEnvelope(t, "github", eventsWaitSubject, `{"repo":"example/repo","number":"42","body":"attempt 1234 done"}`)
	for _, test := range []struct {
		name        string
		status      int
		body        string
		wantCode    int
		wantStdout  string
		wantMessage string
	}{
		{"match", http.StatusOK, matching, 0, matching, ""},
		{"another field value", http.StatusOK, eventsWaitEnvelope(t, "github", eventsWaitSubject, `{"repo":"example/repo","number":"43","body":"attempt 1234 done"}`), 1, "", "no matching event"},
		{"another subject", http.StatusOK, eventsWaitEnvelope(t, "github", "notifications.github.example.repo.pr.43.comment", `{"repo":"example/repo","number":"42","body":"attempt 1234 done"}`), 1, "", "no matching event"},
		{"another source", http.StatusOK, eventsWaitEnvelope(t, "envoy", eventsWaitSubject, `{"repo":"example/repo","number":"42","body":"attempt 1234 done"}`), 1, "", "no matching event"},
		{"empty response", http.StatusOK, "", 1, "", "no matching event"},
		{"deadline", http.StatusRequestTimeout, `{"error":"no matching event before the deadline"}`, 3, "deadline", "before the deadline"},
		{"lost subscription", http.StatusServiceUnavailable, `{"code":"event_wait_unavailable","error":"event subscription unavailable"}`, 1, "", "HTTP 503: event subscription unavailable"},
		{"refused wait", http.StatusBadRequest, `{"error":"since must lie within the 24h before the request"}`, 2, "", "since must lie within the 24h"},
		{"credential expired", http.StatusUnauthorized, `{"code":"credential_expired","error":"Envoy credentials expired while waiting"}`, 1, "", "Envoy credentials expired"},
		{"subject refused", http.StatusForbidden, `{"error":"at an edge listener a wait names one repository of the caller's projects"}`, 2, "",
			"legion events wait: Envoy refused the wait (HTTP 403): at an edge listener a wait names one repository of the caller's projects\n"},
		{"no such route", http.StatusNotFound, `{"error":"not found"}`, 2, "", "legion events wait: Envoy refused the wait (HTTP 404): not found\n"},
		{"since no longer stored", http.StatusGone, `{"error":"since precedes the oldest CI copy the stream holds"}`, 4, "",
			"legion events wait: since precedes the oldest CI copy the stream holds on " + eventsWaitSubject + "\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var requests atomic.Int32
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				query := r.URL.Query()
				if r.Method != http.MethodGet || r.URL.Path != "/v1/github/events/wait" || query.Get("subject") != eventsWaitSubject ||
					query.Get("since") != "2027-01-01T00:00:00Z" || strings.Join(query["match"], ",") != "number=42" ||
					strings.Join(query["contains"], ",") != "body=attempt 1234" || query.Get("timeout") == "" || query.Get("deadline") == "" ||
					r.Header.Get("Authorization") != "Bearer fixture" {
					t.Errorf("unexpected listener request %s %s", r.Method, r.URL)
				}
				w.WriteHeader(test.status)
				fmt.Fprint(w, test.body)
			}))
			defer listener.Close()
			called := eventsWaitEnvironment(t, listener.URL)
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"legion", "events", "wait", "--subject", eventsWaitSubject, "--since", "2027-01-01T00:00:00Z",
				"--match", "number=42", "--contains", "body=attempt 1234", "--deadline", "3s"}, &stdout, &stderr)
			if code != test.wantCode || strings.TrimSpace(stdout.String()) != test.wantStdout || !strings.Contains(stderr.String(), test.wantMessage) || requests.Load() != 1 {
				t.Errorf("exit %d stdout %q stderr %q, %d listener requests; want exit %d stdout %q stderr containing %q and one listener request",
					code, stdout.String(), stderr.String(), requests.Load(), test.wantCode, test.wantStdout, test.wantMessage)
			}
			if _, err := os.Stat(called); !os.IsNotExist(err) {
				t.Errorf("the wait ran the GitHub CLI, or its marker could not be read: %v", err)
			}
		})
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (eventsWaitEnvironment).
func TestEventsWaitRefusesInvalidArgumentsBeforeAskingEnvoy(t *testing.T) {
	for _, test := range []struct {
		name    string
		args    []string
		message string
	}{
		{"no since", []string{"--subject", eventsWaitSubject}, "--since needs an RFC 3339 time"},
		{"an unreadable since", []string{"--subject", eventsWaitSubject, "--since", "yesterday"}, "--since needs an RFC 3339 time"},
		{"a subject outside GitHub's lane", []string{"--subject", "notifications.dispatch.infra", "--since", "2027-01-01T00:00:00Z"}, "subject must be a NATS subject under notifications.github."},
		{"a match with no equals sign", []string{"--subject", eventsWaitSubject, "--since", "2027-01-01T00:00:00Z", "--match", "number"}, `--match "number" needs FIELD=VALUE`},
		{"a deadline beyond a day", []string{"--subject", eventsWaitSubject, "--since", "2027-01-01T00:00:00Z", "--deadline", "25h"}, "--deadline must be positive and at most 24h"},
		{"a word", []string{"--subject", eventsWaitSubject, "--since", "2027-01-01T00:00:00Z", "extra"}, `unexpected argument "extra"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			var requests atomic.Int32
			listener := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
			defer listener.Close()
			eventsWaitEnvironment(t, listener.URL)
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), append([]string{"legion", "events", "wait"}, test.args...), &stdout, &stderr)
			if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), test.message) || requests.Load() != 0 {
				t.Errorf("exit %d stdout %q stderr %q, %d listener requests; want exit 2, %q and no listener request", code, &stdout, &stderr, requests.Load(), test.message)
			}
		})
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (eventsWaitEnvironment).
func TestEventsWaitRejectsAnEnvelopeAfterItsDeadline(t *testing.T) {
	envelope := eventsWaitEnvelope(t, "github", eventsWaitSubject, `{"number":"42"}`)
	var sent atomic.Bool
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		timeout, err := time.ParseDuration(r.URL.Query().Get("timeout"))
		if err != nil {
			t.Errorf("parse the listener's wait timeout: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		timer := time.NewTimer(timeout + 125*time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
			sent.Store(true)
			fmt.Fprint(w, envelope)
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(listener.Close)
	eventsWaitEnvironment(t, listener.URL)
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"legion", "events", "wait", "--subject", eventsWaitSubject, "--since", time.Now().UTC().Format(time.RFC3339Nano),
		"--match", "number=42", "--deadline", "500ms"}, &stdout, &stderr)
	if code != 3 || stdout.String() != "deadline\n" || !sent.Load() {
		t.Fatalf("exit %d, stdout %q, stderr %q, listener sent %v; want exit 3 and deadline", code, &stdout, &stderr, sent.Load())
	}
}

func eventsWaitEnvironment(t *testing.T, listener string) string {
	t.Helper()
	dir := t.TempDir()
	if err := execfile.Write(filepath.Join(dir, "dispatch"), []byte("#!/bin/sh\nprintf 'Authorization: Bearer fixture\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	gh := filepath.Join(dir, "gh")
	called := filepath.Join(dir, "gh-called")
	if err := execfile.Write(gh, []byte("#!/bin/sh\ntouch -- \"$EVENTS_WAIT_GH_CALLED\"\nexit 99\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ENVOY_URL", listener)
	t.Setenv("LEGION_GH_PATH", gh)
	t.Setenv("EVENTS_WAIT_GH_CALLED", called)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return called
}

func eventsWaitEnvelope(t *testing.T, source, topic, payload string) string {
	t.Helper()
	body, err := json.Marshal(listenerwire.Envelope{
		EventID: "evt-1", Source: source, SourceEventID: "evt-1", Topic: topic, DedupeKey: "events-wait-test.evt-1",
		IssuedAt: 1, PayloadSummary: "comment", Payload: payload, TraceID: "trace-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}
