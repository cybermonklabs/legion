package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
)

// TestSessionBroadcastQueryOfEachFlag is c-pages-client part (5) for session broadcast: the query
// of each flag the command accepts is the one spec v58 gives (lines 2018 to 2029), in text and
// with --json. With no flag it sends machine= this machine, untitled=false, subagents=false and
// exclude_ids= its own session, and never a limit.
func TestSessionBroadcastQueryOfEachFlag(t *testing.T) {
	t.Parallel()
	base := func(extra map[string]string, drop ...string) map[string]string {
		want := map[string]string{"machine": envoyopstest.Machine, "untitled": "false", "subagents": "false", "exclude_ids": sessionA}
		for key, value := range extra {
			want[key] = value
		}
		for _, key := range drop {
			delete(want, key)
		}
		return want
	}
	for _, tc := range []struct {
		name  string
		flags []string
		want  map[string]string
	}{
		{"no flag", nil, base(nil)},
		{"--local", []string{"--local"}, base(nil)},
		{"--all-machines", []string{"--all-machines"}, base(nil, "machine")},
		{"--machine", []string{"--machine", "box-1"}, base(map[string]string{"machine": "box-1"})},
		{"--dir", []string{"--dir", "src"}, base(map[string]string{"dir": "src"})},
		{"--title", []string{"--title", "Al"}, base(map[string]string{"title": "Al"})},
		{"--untitled", []string{"--untitled"}, base(nil, "untitled")},
		{"--untitled=false", []string{"--untitled=false"}, base(nil)},
	} {
		for mode, args := range withJSON(append([]string{"session", "broadcast", "--dry-run"}, tc.flags...)) {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				t.Parallel()
				r := envoyopstest.New(t).UnderOhMyPi(sessionA)
				r.Listener.Script(http.MethodGet, "/v1/sessions", wholeList(sessionB, sessionC))
				c := rigEnvoy(t, r, "omp", "", args...)
				if c.exit != 0 {
					t.Fatalf("exit %d, stderr %q", c.exit, c.stderr)
				}
				if query := onlyRead(t, r); !sameQuery(query, tc.want) {
					t.Errorf("query %v; want %v", query, tc.want)
				}
			})
		}
	}
}

// TestSessionBroadcastRefusals: --subagents is a flag of session list only, and --local beside
// --machine or --all-machines is refused; each exits 2, names what to use, and sends nothing, in
// a preview and in a send (spec v58 R14, line 609, and line 2016).
func TestSessionBroadcastRefusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		flags []string
		texts []string
	}{
		{"--subagents", []string{"--subagents"}, []string{"--subagents", "envoy session list"}},
		{"--subagents=false", []string{"--subagents=false"}, []string{"--subagents", "envoy session list"}},
		{"--local with --machine", []string{"--local", "--machine", "box-1"}, []string{"--local", "--machine"}},
		{"--local with --all-machines", []string{"--all-machines", "--local"}, []string{"--local", "--all-machines"}},
	} {
		for _, body := range [][]string{{"--dry-run"}, {"--message-file", "-"}} {
			for mode, args := range withJSON(slices.Concat([]string{"session", "broadcast"}, body, tc.flags)) {
				t.Run(tc.name+"/"+body[0]+"/"+mode, func(t *testing.T) {
					t.Parallel()
					r := envoyopstest.New(t).UnderOhMyPi(sessionA)
					scriptMessages(r)
					r.Listener.Script(http.MethodGet, "/v1/sessions", wholeList(sessionB, sessionC))
					c := rigEnvoy(t, r, "omp", "hello", args...)
					refusedFlag(t, r, c, tc.texts...)
				})
			}
		}
	}
}

// fixtureSessions are count lower-case UUIDs, in order.
func fixtureSessions(count int) []string {
	ids := make([]string, count)
	for i := range ids {
		ids[i] = fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1)
	}
	return ids
}

// sentTargets are the target sessions of the listener's sends, in order.
func sentTargets(t *testing.T, r *envoyopstest.Rig) []string {
	t.Helper()
	var targets []string
	for _, request := range r.Requests("/v1/messages/send") {
		target, _ := requestBody(t, request.Body)["target_session"].(string)
		targets = append(targets, target)
	}
	return targets
}

// TestSessionBroadcastReadsTheWholeSet is c-pages-client part (6): one fixture of 250 matching
// sessions serves the preview and the send. The preview lists all 250; the send reads once with
// no limit and sends to each of the 250.
func TestSessionBroadcastReadsTheWholeSet(t *testing.T) {
	t.Parallel()
	ids := fixtureSessions(250)
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	scriptMessages(r)
	r.Listener.Script(http.MethodGet, "/v1/sessions", wholeList(ids...))
	preview := rigEnvoy(t, r, "omp", "", "session", "broadcast", "--dry-run", "--json")
	var snapshot struct {
		Items []struct {
			Session string `json:"session_id"`
		} `json:"items"`
		Total int `json:"total"`
	}
	if preview.exit != 0 || json.Unmarshal([]byte(preview.stdout), &snapshot) != nil {
		t.Fatalf("preview: exit %d, stdout %.200q, stderr %q", preview.exit, preview.stdout, preview.stderr)
	}
	if len(snapshot.Items) != 250 || snapshot.Total != 250 {
		t.Fatalf("the preview lists %d sessions with total %d; want 250", len(snapshot.Items), snapshot.Total)
	}
	if sent := r.Requests("/v1/messages/send"); len(sent) != 0 {
		t.Fatalf("the preview sent %d messages", len(sent))
	}
	c := rigEnvoy(t, r, "omp", "hello", "session", "broadcast", "--message-file", "-", "--json")
	if c.exit != 0 {
		t.Fatalf("send: exit %d, stderr %.500q", c.exit, c.stderr)
	}
	reads := r.Requests("/v1/sessions")
	if len(reads) != 2 {
		t.Fatalf("%d session list reads for a preview and a send; want 2", len(reads))
	}
	for _, read := range reads {
		if read.Query.Has("limit") {
			t.Errorf("a read sent %v; want no limit", read.Query)
		}
	}
	targets := sentTargets(t, r)
	if len(targets) != 250 {
		t.Fatalf("the send made %d sends; want 250", len(targets))
	}
	if slices.Sort(targets); !slices.Equal(targets, ids) {
		t.Errorf("the sends reached %d sessions that are not the fixture's 250", len(targets))
	}
}

// TestSessionBroadcastSendsNothingAfterAFailedRead is c-pages-client part (7): the send's read of
// the session list fails, so it sends nothing, exits 1 and gives the reason.
func TestSessionBroadcastSendsNothingAfterAFailedRead(t *testing.T) {
	t.Parallel()
	for mode, args := range withJSON([]string{"session", "broadcast", "--message-file", "-"}) {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			r := envoyopstest.New(t).UnderOhMyPi(sessionA)
			scriptMessages(r)
			r.Listener.Script(http.MethodGet, "/v1/sessions", listenerclienttest.Answer{Status: http.StatusInternalServerError, Body: `{"error":"the session copy is unreadable"}`})
			c := rigEnvoy(t, r, "omp", "hello", args...)
			if c.exit != 1 || c.stdout != "" || !strings.Contains(c.stderr, "500") {
				t.Fatalf("exit %d, stdout %q, stderr %q; want exit 1, no stdout and the listener's status", c.exit, c.stdout, c.stderr)
			}
			if reads := r.Requests("/v1/sessions"); len(reads) == 0 {
				t.Fatal("no session list read was made, so the failure is not the read's: UNKNOWN")
			}
			if sent := r.Requests("/v1/messages/send"); len(sent) != 0 {
				t.Errorf("the send made %d sends after a failed read", len(sent))
			}
		})
	}
}

// TestSessionBroadcastSendReadsAgain is c-pages-client part (8): between the preview and the
// send one session leaves and one registers. The send reaches the set it reads, in JSON and in
// text: the new session and not the one that left.
func TestSessionBroadcastSendReadsAgain(t *testing.T) {
	t.Parallel()
	ids := fixtureSessions(4)
	before, after := ids[:3], ids[1:]
	for _, mode := range []string{"text", "json"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			r := envoyopstest.New(t).UnderOhMyPi(sessionA)
			scriptMessages(r)
			r.Listener.Script(http.MethodGet, "/v1/sessions", wholeList(before...))
			preview := rigEnvoy(t, r, "omp", "", "session", "broadcast", "--dry-run")
			if preview.exit != 0 || !strings.Contains(preview.stdout, before[0]) || strings.Contains(preview.stdout, after[2]) {
				t.Fatalf("preview: exit %d, stdout %q", preview.exit, preview.stdout)
			}
			r.Listener.Script(http.MethodGet, "/v1/sessions", wholeList(after...))
			args := []string{"session", "broadcast", "--message-file", "-"}
			if mode == "json" {
				args = append(args, "--json")
			}
			c := rigEnvoy(t, r, "omp", "hello", args...)
			if c.exit != 0 {
				t.Fatalf("send: exit %d, stderr %q", c.exit, c.stderr)
			}
			var printed []string
			if mode == "json" {
				var result struct {
					Sent []struct {
						Session string `json:"session_id"`
					} `json:"sent"`
				}
				if err := json.Unmarshal([]byte(c.stdout), &result); err != nil {
					t.Fatalf("output %q: %v", c.stdout, err)
				}
				for _, step := range result.Sent {
					printed = append(printed, step.Session)
				}
			} else {
				for line := range strings.Lines(c.stdout) {
					if rest, ok := strings.CutPrefix(line, "Sent to "); ok {
						printed = append(printed, strings.Fields(rest)[0])
					}
				}
			}
			if len(printed) != len(after) || !slices.Equal(printed, after) || !slices.Equal(sentTargets(t, r), after) {
				t.Errorf("the send printed %q and sent to %q; want %q, the set of its own read", printed, sentTargets(t, r), after)
			}
		})
	}
}

// TestSessionBroadcastPreviewKeepsTheListenersBytes: the preview's items are the listener's rows
// as it sent them, a member the fake adds included, and total is their number.
func TestSessionBroadcastPreviewKeepsTheListenersBytes(t *testing.T) {
	t.Parallel()
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	r.Listener.Script(http.MethodGet, "/v1/sessions", listenerclienttest.Answer{Body: plantedRows})
	c := rigEnvoy(t, r, "omp", "", "session", "broadcast", "--dry-run", "--json")
	if c.exit != 0 {
		t.Fatalf("exit %d, stderr %q", c.exit, c.stderr)
	}
	keptItems(t, c.stdout)
}
