package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

func TestALegionGhLineCountsChargedRevalidatedAndRefusedByRoute(t *testing.T) {
	t.Parallel()
	ghBudgetWithinOneHour(t, func() func() {
		env, proxy := ghRelayRig(t)
		env["LEGION_GH_SESSION_REST_BUDGET"] = "2"
		read := ghRelayRequest{Method: "GET", Host: "api.github.com", URI: "/repos/acme/widgets/issues/1"}
		write := ghRelayRequest{Method: "POST", Host: "api.github.com", URI: "/repos/acme/widgets/issues"}
		proxy.relayReplies(read.Host, read.Method, read.URI, ghRelayOK())
		proxy.relayReplies(write.Host, write.Method, write.URI, ghRelayReply{Body: `{}`})
		ghRelaySetRequests(t, env, read, read, write, write)
		run := ghRelayRun(t, env, "api", "repos/acme/widgets/issues/1")
		return func() {
			if run.code != 1 {
				t.Errorf("missing intended budget refusal: exit %d, want gh's HTTP 429 exit 1; stderr %q", run.code, run.stderr)
			}
			line := ghOneCallLine(t, run)
			ghRelayWantTotals(t, []map[string]any{line}, 2, 1, 1)
			if line["session"] != env["DISPATCH_SESSION_ID"] {
				t.Errorf("session=%v, want the caller's agent session", line["session"])
			}
			if line["counted"] != true || number(line, "rest") != 3 {
				t.Errorf("line does not count the three requests that reached GitHub: %v", line)
			}
			for _, removed := range []string{"cached", "uncounted"} {
				if _, ok := line[removed]; ok {
					t.Errorf("obsolete %s field remains on the line", removed)
				}
			}
			paths, ok := line["rest_paths"].(map[string]any)
			if !ok {
				t.Fatalf("missing intended route object: %v", line["rest_paths"])
			}
			for route, counts := range map[string]map[string]int{
				"issues/*": {"charged": 1, "revalidated": 1}, "issues": {"charged": 1, "refused": 1},
			} {
				got, ok := paths[route].(map[string]any)
				if !ok {
					t.Errorf("route %q is %v, want an object of charge outcomes", route, paths[route])
					continue
				}
				for _, key := range []string{"charged", "revalidated", "refused"} {
					if want := counts[key]; want > 0 {
						if number(got, key) != want {
							t.Errorf("%s.%s=%v, want %d", route, key, got[key], want)
						}
					} else if _, ok := got[key]; ok {
						t.Errorf("%s has zero-valued member %s", route, key)
					}
				}
			}
			if got := len(proxy.relayTake()); got != 3 {
				t.Errorf("upstream saw %d requests, want three; refused request must not leave the relay", got)
			}
			for _, observation := range ghRelaySeen(t, env) {
				if observation.Debug != "" {
					t.Errorf("relay still asks gh for GH_DEBUG=%q", observation.Debug)
				}
			}
		}
	})
}

// No count of a session's REST calls refuses one: each of 1,501 requests that one call of an
// agent session sends reaches GitHub and gets GitHub's answer, and the line counts every one as
// charged and none as refused.
func TestASessionsRESTCallsAreNeverRefusedForTheirNumber(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	const uri = "/repos/acme/widgets/issues/1"
	proxy.relayReplies("api.github.com", "GET", uri, ghRelayReply{Body: `{}`})
	requests := make([]ghRelayRequest, 1501)
	for i := range requests {
		requests[i] = ghRelayRequest{Method: "GET", Host: "api.github.com", URI: uri}
	}
	ghRelaySetRequests(t, env, requests...)
	run := ghRelayRun(t, env, "api", "repos/acme/widgets/issues/1")
	if run.code != 0 {
		t.Fatalf("legion gh exited %d for a session's 1,501 REST requests, want 0: stderr %q", run.code, run.stderr)
	}
	if sent := len(proxy.relayTake()); sent != len(requests) {
		t.Errorf("GitHub received %d requests, want all %d", sent, len(requests))
	}
	ghRelayWantTotals(t, run.lines(t), len(requests), 0, 0)
}

func TestALegionGhLineWithEveryRouteFitsInOneWrite(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	var requests []ghRelayRequest
	for i := range 40 {
		// No digits: ghRESTKey deliberately groups digit-bearing path segments.
		uri := "/repos/acme/widgets/" + string(rune('a'+i/26)) + string(rune('a'+i%26)) + "/" + strings.Repeat("x", 60)
		requests = append(requests, ghRelayRequest{Method: "GET", Host: "api.github.com", URI: uri})
		proxy.relayReplies("api.github.com", "GET", uri, ghRelayReply{Body: `{}`})
	}
	ghRelaySetRequests(t, env, requests...)
	run := ghRelayRun(t, env, "api", "repos/acme/widgets/commits/main")
	if run.code != 0 {
		t.Fatalf("legion gh = exit %d: %s", run.code, run.stderr)
	}
	line := ghOneCallLine(t, run)
	ghRelayWantTotals(t, []map[string]any{line}, 40, 0, 0)
	paths, _ := line["rest_paths"].(map[string]any)
	if len(paths) == 0 || len(paths) > 17 {
		t.Errorf("route map has %d members, want at most sixteen routes and (other)", len(paths))
	}
	var charged int
	for route, value := range paths {
		counts, ok := value.(map[string]any)
		if !ok {
			t.Errorf("route %s is not an outcome object: %v", route, value)
			continue
		}
		charged += max(0, number(counts, "charged"))
	}
	if charged != 40 {
		t.Errorf("route outcomes lost requests: charged sum=%d, want 40", charged)
	}
	other, _ := paths["(other)"].(map[string]any)
	if number(other, "charged") < 24 {
		t.Errorf("(other) lost overflow routes: %v", other)
	}
	for text := range strings.Lines(run.log.String()) {
		if strings.Contains(text, `"msg":"legion_gh_calls"`) && len(text) > ghLineMax {
			t.Errorf("line is %d bytes, exceeds one atomic write (%d)", len(text), ghLineMax)
		}
	}
}

func TestAGuardCountsFileCarriesTheRelaysCountsAndReadsAnOlderOne(t *testing.T) {
	t.Parallel()
	t.Run("writer carries relay outcomes", func(t *testing.T) {
		t.Parallel()
		env, proxy := ghRelayRig(t)
		file := filepath.Join(t.TempDir(), "guard-counts")
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		env[ghGuardCountsVar], env[leakguard.VisibilityReadVar] = file, "acme/widgets"
		for range 2 {
			run := ghRelayRun(t, env, leakguard.VisibilityReadWithHeadersArgs("acme/widgets")...)
			if run.code != 0 {
				t.Fatalf("guard read = exit %d: %s", run.code, run.stderr)
			}
			if len(run.lines(t)) != 0 {
				t.Error("counts-file writer also wrote a line, double-counting its request")
			}
		}
		var totals []map[string]any
		for line := range strings.Lines(readRecord(t, file)) {
			var counts map[string]any
			if err := json.Unmarshal([]byte(line), &counts); err != nil {
				t.Fatal(err)
			}
			totals = append(totals, counts)
			// This is exactly the older reader's two-field contract.
			var older struct {
				REST    int `json:"rest"`
				GraphQL int `json:"graphql"`
			}
			if err := json.Unmarshal([]byte(line), &older); err != nil || older.REST != 1 || older.GraphQL != 0 {
				t.Errorf("older reader cannot read %s: %v", line, err)
			}
		}
		ghRelayWantTotals(t, totals, 1, 1, 0)
		if got := len(proxy.relayTake()); got != 2 {
			t.Errorf("guard sent %d requests, want two", got)
		}
	})
	for _, row := range []struct {
		name, data                    string
		charged, revalidated, refused int
	}{
		{"new reader accepts older file", "{\"rest\":2,\"graphql\":1}\n", 0, 0, 0},
		{"new reader keeps every new field", "{\"rest\":2,\"graphql\":1,\"charged\":1,\"revalidated\":1,\"refused\":1,\"cache_errors\":0,\"rest_paths\":{\"repo\":{\"charged\":1,\"revalidated\":1,\"refused\":1}}}\n", 1, 1, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			record := ghCallForTest(t, map[string]string{"XDG_STATE_HOME": t.TempDir()})
			if record.openGuardFile(nil) == nil {
				t.Fatal("fixture could not create private guard file")
			}
			path := record.guardFile.Name()
			if err := os.WriteFile(path, []byte(row.data), 0o600); err != nil {
				t.Fatal(err)
			}
			record.readGuardFile()
			if record.guardREST != 2 || record.guardGraphQL != 1 {
				t.Errorf("legacy counters=(%d,%d), want (2,1)", record.guardREST, record.guardGraphQL)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Errorf("reader did not remove the handed-over file: %v", err)
			}
			lines := []map[string]any{ghReportLine(t, record, true)}
			ghRelayWantTotals(t, lines, row.charged, row.revalidated, row.refused)
			if row.charged != 0 {
				paths, _ := lines[0]["rest_paths"].(map[string]any)
				counts, _ := paths["repo"].(map[string]any)
				if number(counts, "charged") != 1 || number(counts, "revalidated") != 1 || number(counts, "refused") != 1 {
					t.Errorf("reader dropped handed-over route outcomes: %v", paths)
				}
			}
		})
	}
}

func TestACurlReadPastTheBudgetIsRefusedAndCounted(t *testing.T) {
	t.Parallel()
	ghBudgetWithinOneHour(t, func() func() {
		env, proxy := ghRelayRig(t)
		env["LEGION_GH_SESSION_REST_BUDGET"] = "1"
		env[testCurlEnv] = ghRelayCurlProgram(t, proxy)
		uri := "/repos/outside-author/sample-project"
		proxy.relayReplies("api.github.com", "GET", uri, ghRelayReply{Body: ghRelayForkBody})
		var runs []ghShimRun
		for i := range 2 {
			_, wait := ghShim(t, t.TempDir(), "", env, forkRequest("outside-author/sample-project.git"), "auth", "git-credential", "get")
			run := wait()
			if i == 0 && run.code != 0 {
				t.Fatalf("first credential read failed: %s", run.stderr)
			}
			runs = append(runs, run)
		}
		return func() {
			if run := runs[1]; run.code == 0 || !strings.Contains(run.stderr, "budget") {
				t.Errorf("missing intended curl budget refusal: exit %d, stderr %q", run.code, run.stderr)
			}
			ghRelayWantTotals(t, runs[1].lines(t), 0, 0, 1)
			if got := len(proxy.relayTake()); got != 1 {
				t.Errorf("curl sent %d requests, want one before refusal", got)
			}
		}
	})
}
