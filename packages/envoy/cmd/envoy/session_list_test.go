package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
	"github.com/sjawhar/envoy/listenerwire"
)

// pageOf answers a bounded read of the session list with its total.
func pageOf(items ...string) listenerclienttest.Answer {
	answer := wholeList(items...)
	answer.Header = http.Header{listenerwire.SessionsTotalHeader: {"2"}}
	return answer
}

// onlyRead is the query of the one session list read a call made; it fails when the call made
// another number of reads.
func onlyRead(t *testing.T, r *envoyopstest.Rig) url.Values {
	t.Helper()
	reads := r.Requests("/v1/sessions")
	if len(reads) != 1 {
		t.Fatalf("%d session list reads; want one", len(reads))
	}
	return reads[0].Query
}

func sameQuery(got url.Values, want map[string]string) bool {
	flat := map[string]string{}
	for key, values := range got {
		flat[key] = strings.Join(values, ",")
	}
	return maps.Equal(flat, want)
}

// withJSON gives a call in text and with --json.
func withJSON(args []string) map[string][]string {
	return map[string][]string{"text": args, "json": append(slices.Clone(args), "--json")}
}

// TestSessionListQueryOfEachFlag is c-pages-client part (5) for session list: the query of each
// flag the command accepts is the one spec v58 gives (Design, "Lists and the listener's pages",
// lines 2018 to 2029; the default page of Limits, line 2514), in text and with --json.
func TestSessionListQueryOfEachFlag(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		flags []string
		want  map[string]string
	}{
		{"no flag", nil, map[string]string{"limit": "100", "subagents": "false"}},
		{"--local", []string{"--local"}, map[string]string{"limit": "100", "subagents": "false", "machine": envoyopstest.Machine}},
		{"--local=false", []string{"--local=false"}, map[string]string{"limit": "100", "subagents": "false"}},
		{"--machine", []string{"--machine", "box-1"}, map[string]string{"limit": "100", "subagents": "false", "machine": "box-1"}},
		{"--dir", []string{"--dir", "src"}, map[string]string{"limit": "100", "subagents": "false", "dir": "src"}},
		{"--title", []string{"--title", "Al"}, map[string]string{"limit": "100", "subagents": "false", "title": "Al"}},
		{"--untitled", []string{"--untitled"}, map[string]string{"limit": "100", "subagents": "false"}},
		{"--untitled=false", []string{"--untitled=false"}, map[string]string{"limit": "100", "subagents": "false"}},
		{"--subagents", []string{"--subagents"}, map[string]string{"limit": "100"}},
		{"--limit", []string{"--limit", "7"}, map[string]string{"limit": "7", "subagents": "false"}},
		{"every filter", []string{"--local", "--dir", "src", "--title", "Al", "--untitled", "--subagents"}, map[string]string{"limit": "100", "machine": envoyopstest.Machine, "dir": "src", "title": "Al"}},
	} {
		for mode, args := range withJSON(append([]string{"session", "list"}, tc.flags...)) {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				t.Parallel()
				r := envoyopstest.New(t)
				r.Listener.Script(http.MethodGet, "/v1/sessions", pageOf(sessionB, sessionC))
				c := rigEnvoy(t, r, "timer", "", args...)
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

// refusedFlag checks a usage refusal: exit 2, nothing on stdout, each text on stderr, and no
// request of any kind (listener requests and broker trades counted).
func refusedFlag(t *testing.T, r *envoyopstest.Rig, c call, texts ...string) {
	t.Helper()
	if c.exit != 2 || c.stdout != "" {
		t.Fatalf("exit %d, stdout %q, stderr %q; want exit 2 and no stdout", c.exit, c.stdout, c.stderr)
	}
	for _, text := range texts {
		if !strings.Contains(c.stderr, text) {
			t.Errorf("stderr %q does not name %q", c.stderr, text)
		}
	}
	expectNothingSent(t, r)
}

// TestSessionListRefusals: --all-machines is a flag of session broadcast only, and --local
// beside --machine is refused; each exits 2, names what to use, and sends nothing (spec v58 R14,
// line 609, and line 2016).
func TestSessionListRefusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		flags []string
		texts []string
	}{
		{"--all-machines", []string{"--all-machines"}, []string{"--all-machines", "envoy session broadcast"}},
		{"--all-machines with --all", []string{"--all", "--all-machines"}, []string{"--all-machines", "envoy session broadcast"}},
		{"--local with --machine", []string{"--local", "--machine", "box-1"}, []string{"--local", "--machine"}},
	} {
		for mode, args := range withJSON(append([]string{"session", "list"}, tc.flags...)) {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				t.Parallel()
				r := envoyopstest.New(t)
				r.Listener.Script(http.MethodGet, "/v1/sessions", pageOf(sessionB, sessionC))
				c := rigEnvoy(t, r, "timer", "", args...)
				refusedFlag(t, r, c, tc.texts...)
				if mode == "json" && c.problem(t)["code"] != "USAGE" {
					t.Errorf("problem %s; want code USAGE", c.stderr)
				}
			})
		}
	}
}

// TestThisMachine: "this machine" is ENVOY_MACHINE_ID, else HOSTNAME, else the output of
// hostname (spec v58 line 2031), the same value for session list --local and the default of
// session broadcast.
func TestThisMachine(t *testing.T) {
	t.Parallel()
	host, err := os.Hostname()
	if err != nil || host == "" {
		t.Fatalf("the test's host has no name (%v): UNKNOWN", err)
	}
	calls := map[string][]string{
		"session list --local":        {"session", "list", "--local", "--json"},
		"session broadcast --dry-run": {"session", "broadcast", "--dry-run", "--json"},
	}
	for _, tc := range []struct {
		name      string
		machineID string
		hostname  string
		want      string
	}{
		{"ENVOY_MACHINE_ID first", "machine-here", "host-from-env", "machine-here"},
		{"then HOSTNAME", "", "host-from-env", "host-from-env"},
		{"then hostname", "", "", host},
	} {
		for name, args := range calls {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				r := envoyopstest.New(t)
				delete(r.Env, "ENVOY_MACHINE_ID")
				if tc.machineID != "" {
					r.Env["ENVOY_MACHINE_ID"] = tc.machineID
				}
				if tc.hostname != "" {
					r.Env["HOSTNAME"] = tc.hostname
				}
				r.Listener.Script(http.MethodGet, "/v1/sessions", pageOf(sessionB, sessionC))
				c := rigEnvoy(t, r, "timer", "", args...)
				if c.exit != 0 {
					t.Fatalf("exit %d, stderr %q", c.exit, c.stderr)
				}
				if got := onlyRead(t, r); got.Get("machine") != tc.want || len(got["machine"]) != 1 {
					t.Errorf("query %v; want machine=%s", got, tc.want)
				}
			})
		}
	}
}

// plantedRows is a session list whose rows carry a member that listenerwire.SessionInfo does not
// declare, which --all --json must keep.
const plantedRows = `[{"session_id":"` + sessionB + `","planted_member":{"kept":[1,2]}},{"session_id":"` + sessionC + `","planted_member":"kept"}]`

// keptItems checks that items holds the listener's rows of plantedRows byte for byte, after
// compaction, and that total is their number.
func keptItems(t *testing.T, stdout string) {
	t.Helper()
	var out struct {
		Items []json.RawMessage `json:"items"`
		Total *int              `json:"total"`
	}
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("output %q: %v", stdout, err)
	}
	var rows []json.RawMessage
	if err := json.Unmarshal([]byte(plantedRows), &rows); err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != len(rows) || out.Total == nil || *out.Total != len(out.Items) {
		t.Fatalf("output %s; want %d items and a total equal to them", stdout, len(rows))
	}
	for i, row := range rows {
		var got, want bytes.Buffer
		_ = json.Compact(&got, out.Items[i])
		_ = json.Compact(&want, row)
		if got.String() != want.String() {
			t.Errorf("item %d is %s; the listener sent %s", i, got.String(), want.String())
		}
	}
}

// TestSessionListAllKeepsTheListenersBytes: --all --json prints {items, total}, each item the
// listener's bytes for that session with a member the fake adds, and total the number of items
// (c-contract-output part (12)); one page of --json is the bare array the listener sent.
func TestSessionListAllKeepsTheListenersBytes(t *testing.T) {
	t.Parallel()
	r := envoyopstest.New(t)
	r.Listener.Script(http.MethodGet, "/v1/sessions", listenerclienttest.Answer{Body: plantedRows})
	c := rigEnvoy(t, r, "timer", "", "session", "list", "--all", "--json")
	if c.exit != 0 {
		t.Fatalf("exit %d, stderr %q", c.exit, c.stderr)
	}
	keptItems(t, c.stdout)
	if query := onlyRead(t, r); query.Has("limit") {
		t.Errorf("--all sent %v; want no limit", query)
	}

	page := envoyopstest.New(t)
	page.Listener.Script(http.MethodGet, "/v1/sessions", listenerclienttest.Answer{Body: plantedRows, Header: http.Header{listenerwire.SessionsTotalHeader: {"9"}}})
	c = rigEnvoy(t, page, "timer", "", "session", "list", "--json")
	if c.exit != 0 || strings.TrimSuffix(c.stdout, "\n") != plantedRows {
		t.Fatalf("one page: exit %d, stdout %q; want the listener's bytes %q", c.exit, c.stdout, plantedRows)
	}
}
