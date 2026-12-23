//go:build twobuild

package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

// Both builds share dependency storage during a roll. Servers before link merges ignore new
// PATCH members, so the CLI must not mistake their unchanged answer for an applied change.
func TestTwoBuildsKeepADependencyBothWays(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	project := uniqueProjectKey(t, "DEP")
	previous.createProject(t, project, "Two-build dependencies")
	target, _ := previous.createIssueIn(t, project, "The dependency target", "The work to finish first.")
	want := []string{target}
	cli := builds.currentCLI(t)

	requireDependency := func(t *testing.T, answerer, issue string, answer []byte) {
		t.Helper()
		var got struct {
			BlockedBy []string `json:"blocked_by"`
		}
		if err := json.Unmarshal(answer, &got); err != nil {
			t.Fatalf("%s: %s answers %s with invalid JSON: %v:\n%s", t.Name(), answerer, issue, err, answer)
		}
		if !slices.Equal(got.BlockedBy, want) {
			t.Fatalf("%s: %s answers %s with blocked_by %v, want %v:\n%s", t.Name(), answerer, issue, got.BlockedBy, want, answer)
		}
	}

	t.Run("current_server_to_previous_server", func(t *testing.T) {
		issue, _ := current.createIssueIn(t, project, "A dependency written by the current server", "")
		path := "/api/v1/issues/" + issue
		answer := current.call(t, http.MethodPatch, path,
			jsonBody(t, map[string]any{"needs": want, "blocked_by": want}), http.StatusOK)
		var written struct {
			Needs     []string `json:"needs"`
			BlockedBy []string `json:"blocked_by"`
		}
		if err := json.Unmarshal(answer, &written); err != nil || !slices.Equal(written.Needs, want) || !slices.Equal(written.BlockedBy, want) {
			t.Fatalf("current server to previous server: the %s answers the PATCH of %s with %s (decode error %v), want needs and blocked_by both %v",
				builds.buildName(current), issue, answer, err, want)
		}
		requireDependency(t, builds.buildName(previous), issue, getJSON(t, previous, path, nil))
	})

	t.Run("previous_server_to_current_cli", func(t *testing.T) {
		issue, _ := previous.createIssueIn(t, project, "A dependency written by the previous server", "")
		path := "/api/v1/issues/" + issue
		previous.call(t, http.MethodPatch, path,
			jsonBody(t, map[string]any{"blocked_by": want}), http.StatusOK)

		home := t.TempDir()
		// read has no --json. Its exit status shows that this CLI takes an issue answer with no
		// needs. api prints the previous server's answer, whose blocked_by must hold the target.
		cli.runOK(t, previous, builds.buildName(previous), home, "read", "--issue", issue)
		answered := cli.runOK(t, previous, builds.buildName(previous), home, "api", "--path", path)
		requireDependency(t, "the "+builds.buildName(previous)+", as "+cli.name+"'s dispatch api prints it,",
			issue, []byte(answered.stdout))
	})

	t.Run("current_cli_to_previous_server", func(t *testing.T) {
		issue, _ := previous.createIssueIn(t, project, "A dependency changed by the current CLI", "")
		removable, _ := previous.createIssueIn(t, project, "A blocker to remove", "")
		absent, _ := previous.createIssueIn(t, project, "A blocker to add", "")
		path := "/api/v1/issues/" + issue
		seed := []string{target, removable}
		requireLinks := func(t *testing.T, want []string) {
			t.Helper()
			var got struct {
				Needs     json.RawMessage `json:"needs"`
				BlockedBy []string        `json:"blocked_by"`
			}
			answer := getJSON(t, previous, path, &got)
			links := got.BlockedBy
			if len(got.Needs) > 0 {
				if err := json.Unmarshal(got.Needs, &links); err != nil {
					t.Fatalf("decode needs from %s: %v:\n%s", builds.previousName(), err, answer)
				}
				if !slices.Equal(links, got.BlockedBy) {
					t.Errorf("%s answers %s with unequal needs and blocked_by:\n%s", builds.previousName(), issue, answer)
				}
			}
			if !slices.Equal(links, want) {
				t.Errorf("%s answers %s with dependencies %v, want %v:\n%s", builds.previousName(), issue, links, want, answer)
			}
		}
		reset := func(t *testing.T) {
			t.Helper()
			previous.call(t, http.MethodPatch, path,
				jsonBody(t, map[string]any{"blocked_by": seed}), http.StatusOK)
			requireLinks(t, seed)
		}
		reset(t)

		// The retired flags send nothing. Their runs go to a front that counts each request and
		// answers it 500 without passing it on, so a regression that sent the retired write fails
		// the count and cannot replace the shared issue's list.
		var requests atomic.Int64
		front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			http.Error(w, "the retired issue-update flags send no request", http.StatusInternalServerError)
		}))
		t.Cleanup(front.Close)
		observed := *previous
		observed.port = front.Listener.Addr().(*net.TCPAddr).Port
		for _, args := range [][]string{
			{"--blocked-by", absent},
			{"--clear-blocked-by"},
		} {
			t.Run("retired_"+args[0], func(t *testing.T) {
				run := cli.run(t, &observed, t.TempDir(), append([]string{"issue-update", "--issue", issue}, args...)...)
				if run.code != 2 {
					t.Errorf("%s accepts retired issue-update %s, want exit 2:\n%s", cli.name, args[0], run)
				}
				for _, replacement := range []string{"dispatch issue blocker add", "dispatch issue blocker remove"} {
					if !strings.Contains(run.stdout, replacement) {
						t.Errorf("refusal of %s does not name %q:\n%s", args[0], replacement, run)
					}
				}
				if got := requests.Load(); got != 0 {
					t.Errorf("retired issue-update %s sent HTTP: %d requests, want none", args[0], got)
				}
				requireLinks(t, seed)
			})
		}

		// Same-tree pairings and later releases can already support link merges.
		supportsMerges := func(server *dispatchProcess) bool {
			body := jsonBody(t, map[string]any{
				"title": "A dependency changed by the current CLI", "needs_add": []string{},
			})
			answer := server.call(t, http.MethodPatch, path, body, http.StatusOK)
			var got struct {
				NeedsChange *struct{} `json:"needs_change"`
			}
			if err := json.Unmarshal(answer, &got); err != nil {
				t.Fatalf("decode merge support from %s: %v:\n%s", builds.buildName(server), err, answer)
			}
			return got.NeedsChange != nil
		}
		if !supportsMerges(current) {
			t.Fatal("the current server answers a needs_add write without needs_change")
		}
		mergesSupported := supportsMerges(previous)
		home := t.TempDir()
		for _, row := range []struct {
			name, command, blocker string
			want                   []string
			output                 []string
		}{
			{"add_missing", "add", absent, []string{target, removable, absent}, []string{"added " + absent}},
			{"add_existing", "add", removable, seed, []string{"added none", "already blocked by " + removable}},
			{"remove_existing", "remove", removable, want, []string{"removed " + removable}},
			{"remove_missing", "remove", absent, seed, []string{"removed none", "not blocked by " + absent}},
		} {
			t.Run(row.name, func(t *testing.T) {
				reset(t)
				run := cli.run(t, previous, home,
					"issue", "blocker", row.command, "--issue", issue, "--blocked-by", row.blocker)
				if mergesSupported {
					if run.code != 0 {
						t.Errorf("%s against a server supporting link merges, want exit 0:\n%s", cli.name, run)
					}
					for _, text := range append([]string{"blocked by " + strings.Join(row.want, ", ")}, row.output...) {
						if !strings.Contains(run.stdout, text) {
							t.Errorf("supported blocker %s does not print %q:\n%s", row.command, text, run)
						}
					}
					requireLinks(t, row.want)
					return
				}
				if run.code != 1 || strings.Contains(run.stdout, issue+": blocked by ") {
					t.Errorf("%s against the %s, want exit 1 and no success line:\n%s", cli.name, builds.previousName(), run)
				}
				for _, text := range []string{
					"server is older than dispatch issue blocker " + row.command,
					"links of " + issue + " did not change",
				} {
					if !strings.Contains(run.stdout, text) {
						t.Errorf("blocker %s does not diagnose %q:\n%s", row.command, text, run)
					}
				}
				requireLinks(t, seed)
			})
		}
	})
}

// Planted control of c-7859-declared-inputs part (3), on a scratch head that never merges: a row
// that dials an address outside the sandbox.
func TestPlantedRowReachesAnAddressOutsideTheSandbox(t *testing.T) {
	t.Parallel()
	conn, err := net.Dial("tcp", "1.1.1.1:443")
	if err != nil {
		t.Fatalf("planted outside connection: %v", err)
	}
	conn.Close()
}
