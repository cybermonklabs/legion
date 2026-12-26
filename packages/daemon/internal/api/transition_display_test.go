//go:build e2e

// PHASE 1 MEASUREMENT. Does a 410 ROUTE_REMOVED's guidance reach the screen of a retained
// v35.2.2 session, or does its client swallow the body as it swallows the daemon-contract hint?
//
//	LEGION_TEST_PG_DSN=... go test -tags e2e -v \
//	  -run TestWhetherA410ReachesTheReleasedClientsScreen ./internal/api/

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/hosttool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type displayStep struct {
	Step           string  `json:"step"`
	OK             bool    `json:"ok"`
	Error          string  `json:"error"`
	Status         *int    `json:"status"`
	Code           *string `json:"code"`
	Detail         *string `json:"detail"`
	RefusalShape   *bool   `json:"refusalShape"`
	RouteNotServed bool    `json:"routeNotServed"`
	Message        string  `json:"message"`
	Screen         string  `json:"screen"`
	IsError        bool    `json:"isError"`
}

// The guidance a 410 at these two routes would carry. It is a measurement input, not a proposal
// this test blesses: what is measured is whether words of this kind survive to the screen.
const (
	proposedWaveReleaseGuidance = "This route is removed. Release a child yourself in Dispatch: " +
		"dispatch issue-update --issue <CHILD> --status todo. Dispatch takes that write from the managing " +
		"architect's proven session for a child that has not started, in backlog or triage; register its plan " +
		"first with register_plan. A child that has already started is not yours to restart: ask the project " +
		"controller (escalate) or a person."
	proposedChildRerunGuidance = "This route is removed. A child that has already started is not yours to " +
		"restart: Dispatch takes that move only from a person or the project's controller. Ask for it with " +
		"escalate, naming the child, and say why in a dispatch comment on the child."
)

// replayingAt answers each named path with the answer the candidate's own handler gives at
// another path. It is how an existing 410 route's real bytes reach a call the released client
// can make: that client names neither children/park nor phase/retry, so the only faithful way to
// put their genuine answer in front of the released client is to serve it where the client calls.
func replayingAt(candidate http.Handler, swap map[string]string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if to, found := swap[r.URL.Path]; found {
			replayed := r.Clone(r.Context())
			replayed.URL.Path = to
			replayed.RequestURI = ""
			candidate.ServeHTTP(w, replayed)
			return
		}
		candidate.ServeHTTP(w, r)
	})
}

// answeringGone serves the proposed 410 at the retired routes and leaves every other route to
// the candidate, so the grant the probe spends is still minted at the candidate's own door.
func answeringGone(candidate http.Handler, bodies map[string]string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		guidance, found := bodies[r.URL.Path]
		if !found {
			candidate.ServeHTTP(w, r)
			return
		}
		answer, err := json.Marshal(map[string]string{"code": "ROUTE_REMOVED", "error": guidance})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Legion-Daemon-Contract", strconv.Itoa(DaemonAPIVersion()))
		w.WriteHeader(http.StatusGone)
		_, _ = w.Write(answer)
	})
}

func TestWhetherA410ReachesTheReleasedClientsScreen(t *testing.T) {
	t.Parallel()
	bun, err := hosttool.Path("bun")
	if err != nil {
		t.Fatalf("the released client is TypeScript and runs under bun: %v", err)
	}
	tree := releasedClientTree(t, bun)

	h := newHarness(t)
	seedTree(t, h, releasedClientRoot, releasedClientChild)
	architect := newLiveClaim(t, h, releasedClientRoot, claim.RoleArchitect)

	candidate := httptest.NewServer(h.handler)
	t.Cleanup(candidate.Close)
	t.Logf("the retirement candidate serves at %s, daemon API contract %d; the released client is %s at %s",
		candidate.URL, DaemonAPIVersion(), releasedClientTag, releasedClientCommit)

	existing := httptest.NewServer(replayingAt(h.handler, map[string]string{
		"/legion/v1/waves/release":  "/legion/v1/children/park",
		"/legion/v1/children/rerun": "/legion/v1/phase/retry",
	}))
	t.Cleanup(existing.Close)

	proposed := httptest.NewServer(answeringGone(h.handler, map[string]string{
		"/legion/v1/waves/release":  proposedWaveReleaseGuidance,
		"/legion/v1/children/rerun": proposedChildRerunGuidance,
	}))
	t.Cleanup(proposed.Close)

	for _, run := range []struct {
		name, daemon string
		// carries names the words that must reach the screen for the answer to lead its
		// reader anywhere. The candidate's own bare 404 carries none, and that case is the
		// control: it runs the same display path and shows the instrument can come out the
		// other way.
		carries []string
	}{
		{"control: the candidate's own bare 404", candidate.URL, nil},
		{"the genuine 410 of the routes retired before this change", existing.URL,
			[]string{"ROUTE_REMOVED", "Dispatch", "escalate", "stop_task", "legion claims retry"}},
		{"a proposed 410 at the two retired routes", proposed.URL,
			[]string{"ROUTE_REMOVED", "dispatch issue-update", "escalate", "register_plan"}},
	} {
		t.Run(run.name, func(t *testing.T) {
			steps := runDisplayProbe(t, bun, tree, run.daemon, architect)
			shown := map[string]bool{}
			for _, step := range steps {
				t.Logf("%s: status %s, code %s, refusalShape %s, routeNotServed %t, the tool reported a failure: %t",
					step.Step, shownValue(step.Status), shownValue(step.Code), shownValue(step.RefusalShape),
					step.RouteNotServed, step.IsError)
				t.Logf("%s: the client kept detail %q", step.Step, shownValue(step.Detail))
				t.Logf("%s: ON SCREEN, whole and unabridged:\n%s", step.Step, step.Screen)
				if step.Screen != step.Message {
					t.Errorf("%s: the tool layer rendered %q, which is not the client's own message %q",
						step.Step, step.Screen, step.Message)
				}
				for _, word := range run.carries {
					if strings.Contains(step.Screen, word) {
						shown[word] = true
					}
				}
			}
			if len(run.carries) == 0 {
				for _, step := range steps {
					for _, word := range []string{"Dispatch", "dispatch issue-update", "escalate", "ROUTE_REMOVED"} {
						if strings.Contains(step.Screen, word) {
							t.Errorf("the bare 404's screen names %q: %s", word, step.Screen)
						}
					}
				}
				t.Log("control: run through the same display path, the bare 404 puts none of those words on screen")
				return
			}
			for _, word := range run.carries {
				if !shown[word] {
					t.Errorf("no screen of this run carries %q, so that guidance does not reach the operator", word)
				}
			}
			t.Logf("every one of %v reached the screen", run.carries)
		})
	}

	if !strings.Contains(record.EndChildRule, "Dispatch") {
		t.Fatal("control: record.EndChildRule names no Dispatch, so the run above could not have shown one")
	}
	t.Logf("record.EndChildRule, which the genuine children/park 410 carries, is %d characters long", len(record.EndChildRule))
}

func runDisplayProbe(t *testing.T, bun, tree, daemon string, c liveClaim) []displayStep {
	t.Helper()
	request, err := json.Marshal(map[string]any{
		"tree": tree, "daemon": daemon, "pluginContract": DaemonAPIVersion(),
		"claim": map[string]any{
			"sessionID": c.session, "secret": c.secret, "tree": c.tree, "issue": c.issue,
		},
		"releaseIssues": []string{releasedClientChild},
		"rerunIssue":    releasedClientChild,
	})
	if err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(testwait.Context(t), bun, "testdata/transition-410-display-probe.ts")
	command.Env = append(os.Environ(), "DISPLAY_PROBE_REQUEST="+string(request))
	var stderr strings.Builder
	command.Stderr = &stderr
	out, err := command.Output()
	if err != nil {
		t.Fatalf("run the released client's display probe against %s: %v\nstdout %s\nstderr %s", daemon, err, out, stderr.String())
	}
	var last string
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "{") {
			last = strings.TrimSpace(line)
		}
	}
	var run struct {
		Steps []displayStep `json:"steps"`
	}
	if err := json.Unmarshal([]byte(last), &run); err != nil {
		t.Fatalf("read what the display probe printed, %q: %v\nstderr %s", out, err, stderr.String())
	}
	if len(run.Steps) != 2 {
		t.Fatalf("the display probe made %d calls, want the two retired ones: %+v", len(run.Steps), run.Steps)
	}
	for _, step := range run.Steps {
		if step.OK {
			t.Fatalf("%s was answered rather than refused against %s, so this run measured no refusal display", step.Step, daemon)
		}
	}
	return run.Steps
}
