//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (r *forceStackRig) surfaceCases(t *testing.T) {
	for _, as := range []string{"personal", "person-scoped", "broker", "broker-person", "nonholder-token", "ordinary", "p0", "defaults", "reader", "broker-unscoped", "ordinary-broker", "broker-reader", "shared", "pod"} {
		t.Run("token-identity/"+as, func(t *testing.T) {
			defer r.useTest(t)()
			answer := r.call(as, "GET", "/auth/whoami", nil)
			var browserIdentity struct {
				Code       string          `json:"code"`
				ForceStart json.RawMessage `json:"force_start"`
			}
			if err := json.Unmarshal(answer.Body, &browserIdentity); err != nil {
				t.Fatal(err)
			}
			if answer.Status != 401 || browserIdentity.Code != "NO_IDENTITY" || len(browserIdentity.ForceStart) != 0 {
				t.Fatalf("token-only browser identity was not refused without force_start: %s HTTP %d %s", as, answer.Status, answer.Body)
			}
			r.save("token-browser-refusal-"+as+".json", json.RawMessage(answer.Body))
			resolved := r.call(as, "GET", "/api/v1/whoami", nil)
			var apiIdentity struct {
				Scopes []string `json:"scopes"`
			}
			if err := json.Unmarshal(resolved.Body, &apiIdentity); err != nil {
				t.Fatal(err)
			}
			scoped := as == "personal" || as == "person-scoped" || as == "broker" || as == "broker-person"
			if resolved.Status != 200 || slices.Contains(apiIdentity.Scopes, "force-start") != scoped {
				t.Fatalf("token API authority did not match its explicit scope: %s HTTP %d %s", as, resolved.Status, resolved.Body)
			}
			readOnly := as == "reader" || as == "broker-reader"
			if slices.Contains(apiIdentity.Scopes, "read") != readOnly {
				t.Fatalf("token API read marker did not match its credential: %s HTTP %d %s", as, resolved.Status, resolved.Body)
			}
			r.save("token-api-authority-"+as+".json", json.RawMessage(resolved.Body))
		})
	}
	for _, as := range []string{"owner", "personal", "person-scoped", "broker", "broker-person"} {
		surfaces := []string{"api", "dispatch", "legion"}
		if as == "owner" {
			surfaces = []string{"api", "browser", "outline", "conversation"}
		}
		for _, surface := range surfaces {
			t.Run(as+"/"+surface, func(t *testing.T) {
				defer r.useTest(t)()
				key := r.eligible("surface " + as + " " + surface)
				var result dispatch.ForceStartResult
				expected := r.expected(as, "")
				switch surface {
				case "api":
					result = r.result(r.call(as, "POST", forceStackPath(key), map[string]any{}), "started", "")
				case "browser", "outline", "conversation":
					result = r.result(r.drive(map[string]any{"op": "browser", "as": as, "issue": key, "visible": true, "click": true, "state": "started", "conversation": surface == "conversation", "newPage": surface != "browser"}), "started", "")
				default:
					answer := r.drive(map[string]any{"op": surface, "as": as, "issue": key})
					if answer.Code != 0 || !strings.Contains(answer.Stdout, "started") {
						t.Fatalf("real %s did not exit 0 with started: %+v", surface, answer)
					}
					id := r.requestID(key)
					result = r.decision(id).Result
					if !strings.Contains(answer.Stdout, id) {
						t.Fatal("command lost its request correlation")
					}
				}
				kind := "personal_token"
				if as == "owner" {
					kind = "cookie"
				} else if strings.HasPrefix(as, "broker") {
					kind = "broker_token"
				}
				r.firstPrompt(result, expected, kind)
			})
		}
	}
	for _, source := range []string{"query", "body"} {
		t.Run("unproven-session-"+source, func(t *testing.T) {
			defer r.useTest(t)()
			key := r.eligible("named unproven session " + source)
			path := forceStackPath(key)
			body := map[string]any{}
			if source == "query" {
				path += "?session=unproven-session"
			} else {
				body["actor"] = map[string]any{"kind": "session", "id": "unproven-session", "owner": "fabricated@example.com", "proven": true}
			}
			result := r.result(r.call("personal", "POST", path, body), "started", "")
			r.firstPrompt(result, r.expected("personal", "unproven-session"), "personal_token")
		})
	}
	for _, as := range forceStackUnscopedCredentials {
		t.Run("absent-grant/"+as, func(t *testing.T) {
			defer r.useTest(t)()
			key := r.eligible("no implicit grant " + as)
			before := r.grantsSnapshot()
			r.requireUnscopedCredential(as)
			for _, surface := range []string{"api", "dispatch", "legion"} {
				if as == "nonholder" && surface != "api" {
					continue
				}
				if surface == "api" {
					answer := r.call(as, "POST", forceStackPath(key), map[string]any{})
					if answer.Status != 403 || !strings.Contains(string(answer.Body), forceStackScopeCode(as)) {
						t.Fatalf("unscoped/read-only caller was not refused for its scope: %s %d %s", as, answer.Status, answer.Body)
					}
				} else if answer := r.drive(map[string]any{"op": surface, "as": as, "issue": key}); answer.Code == 0 || !strings.Contains(answer.Stdout+answer.Stderr, forceStackScopeCode(as)) {
					t.Fatalf("unscoped/read-only %s did not return its scope refusal: %+v", surface, answer)
				}
				var requests int
				if err := r.board.QueryRow(t.Context(), `select count(*) from force_start_requests where issue_key = $1`, key).Scan(&requests); err != nil {
					t.Fatal(err)
				}
				if requests != 0 {
					t.Fatal("unscoped/read-only caller created an authorized request")
				}
				r.noStart(key)
			}
			if as == "nonholder" {
				for _, surface := range []string{"browser", "outline", "conversation"} {
					t.Run(surface, func(t *testing.T) {
						defer r.useTest(t)()
						r.drive(map[string]any{"op": "browser", "as": as, "issue": key, "visible": false, "newPage": surface != "browser", "conversation": surface == "conversation"})
					})
				}
			}
			if r.grantsSnapshot() != before {
				t.Fatal("an absent-grant call changed grants or token scopes")
			}
		})
	}
	for _, state := range []string{"revoked", "absent-field", "failed-read"} {
		for _, surface := range []string{"browser", "outline", "conversation"} {
			t.Run("browser-identity/"+state+"/"+surface, func(t *testing.T) {
				defer r.useTest(t)()
				key := r.eligible("browser identity " + state + " " + surface)
				r.browserPermission(t, state, surface, map[string]any{"issue": key, "newPage": surface != "browser", "conversation": surface == "conversation"})
			})
		}
	}
}

func (r *forceStackRig) browserPermission(t *testing.T, state, surface string, order map[string]any) {
	t.Helper()
	if state == "revoked" {
		// This cookie names its own person, whose stored grant changes between browser reads.
		login := "revoked-" + strings.ToLower(surface) + "@example.com"
		r.drive(map[string]any{"op": "signin", "name": "revoked", "login": login})
		tag, err := r.board.Exec(t.Context(), `insert into explicit_scope_grants (person, scope, granted_by) values ($1, 'force-start', 'fixture')`, login)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("revoked browser grant setup: %v, rows %d", err, tag.RowsAffected())
		}
		order["op"], order["name"], order["as"] = "begin-browser", "revoked", "revoked"
		r.drive(order)
		tag, err = r.board.Exec(t.Context(), `delete from explicit_scope_grants where person = $1 and scope = 'force-start'`, login)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("revoked browser grant deletion: %v, rows %d", err, tag.RowsAffected())
		}
		r.drive(map[string]any{"op": "end", "name": "revoked"})
	} else {
		order["op"], order["as"], order["visible"] = "browser", "owner", state == "failed-read"
		if state == "ungranted" {
			order["as"] = "nonholder"
		} else {
			order["permission"] = state
		}
		r.drive(order)
	}
	key := order["issue"].(string)
	if requests := r.projectForceRequestCount(key); requests != 0 {
		t.Fatalf("browser permission observation created %d Force start requests", requests)
	}
	r.noStart(key)
}

func (r *forceStackRig) projectForceRequestCount(key string) int {
	r.t.Helper()
	var requests int
	if err := r.board.QueryRow(r.t.Context(), `select count(*) from force_start_requests where issue_key = $1`, key).Scan(&requests); err != nil {
		r.t.Fatal(err)
	}
	return requests
}

func (r *forceStackRig) projectIssueSurfaces(t *testing.T) {
	for _, surface := range []string{"Board", "List"} {
		t.Run(surface, func(t *testing.T) {
			defer r.useTest(t)()
			// The first scoped row adds a slot. Fill the next row's ceiling with the actual
			// holders so each starts at the ceiling, not already above it.
			holders := r.daemon.api.state().Admission.Active
			ceiling := len(holders)
			if ceiling == 0 {
				t.Fatal("project browser proof has no running slot holder")
			}
			r.signals.blocked.Store(false)
			samples := r.signals.samples.Load()
			r.daemon.cfg.AdmissionCap = ceiling
			r.daemon.restart()
			filter := "force" + strings.ToLower(surface) + strings.ReplaceAll(uuid.NewString(), "-", "")
			ordinary := r.broker.createIssue(rigP, filter+" ordinary", "")
			target := r.broker.createIssue(rigP, filter+" target", "")
			for _, key := range []string{ordinary, target} {
				// The person-scoped P0 token can set priority but cannot authorize Force start.
				answer := r.call("p0", http.MethodPatch, "/api/v1/issues/"+key, map[string]any{
					"status": "todo", "labels_add": []string{"legion"}, "priority": 0,
					"actor": map[string]string{"kind": "session", "id": "project-priority-proof"},
				})
				if answer.Status != http.StatusOK {
					t.Fatalf("numeric P0 setup for %s: HTTP %d %s", key, answer.Status, answer.Body)
				}
			}
			order := func() map[string]any {
				return map[string]any{"issue": target, "newPage": false, "project": map[string]string{
					"key": rigP, "view": surface, "filter": filter, "neighbor": ordinary,
				}}
			}
			for _, permission := range []string{"ungranted", "absent-field", "revoked", "failed-read"} {
				t.Run(permission, func(t *testing.T) {
					defer r.useTest(t)()
					r.browserPermission(t, permission, surface, order())
				})
			}
			t.Run("starts", func(t *testing.T) {
				defer r.useTest(t)()
				boardRank := func() string {
					var rank string
					var priority int
					if err := r.board.QueryRow(t.Context(), `select rank, priority from issues where key = $1`, target).Scan(&rank, &priority); err != nil {
						t.Fatal(err)
					}
					if rank == "" || priority != 0 {
						t.Fatalf("%s is not a ranked numeric P0: rank=%q priority=%d", target, rank, priority)
					}
					return rank
				}
				rank := boardRank()
				before := testwait.Until(t, "both numeric P0 roots in the live ranked line at a full ceiling", func() (api.Admission, bool) {
					line := r.daemon.api.state().Admission
					if r.signals.samples.Load() <= samples || line.Rank == nil || line.Rank.ReadAt == nil {
						return line, false
					}
					for _, key := range []string{ordinary, target} {
						row := r.issue(key)
						if row == nil || row.Priority != record.P0 || row.AdmissionPriority() != record.P0 {
							return line, false
						}
						if row.RunPermit != nil || row.CarriesRun() {
							t.Fatalf("ordinary numeric P0 %s started before the browser action at ceiling %d", key, ceiling)
						}
						if !slices.Contains(line.Rank.Order, key) || !slices.Contains(line.Waiting, key) {
							return line, false
						}
						for _, blocked := range line.Blocked {
							if blocked.Issue == key {
								t.Fatalf("fixture %s is blocked by %v, not just the ceiling", key, blocked.BlockedBy)
							}
						}
					}
					return line, line.Cap == ceiling && len(line.Active) == ceiling
				})
				daemonBefore := r.issue(target)
				if daemonBefore.Rank != rank {
					t.Fatalf("daemon target rank %q does not match board rank %q", daemonBefore.Rank, rank)
				}
				r.noStart(ordinary)
				r.noStart(target)
				r.save("project-"+surface+"-before.json", map[string]any{
					"admission": before, "signals_at_limit": false, "ordinary": ordinary, "target": target, "priority": 0, "board_rank": rank,
				})

				r.holdPublication.Store(true)
				defer r.holdPublication.Store(false)
				browser := order()
				browser["op"], browser["name"], browser["as"] = "begin-browser", surface, "owner"
				browser["click"], browser["state"] = true, "pending"
				r.drive(browser)
				id := r.requestID(target)
				committed := r.decision(id).Result
				if committed.State != "started" || committed.Issue != target || committed.RequestID != id {
					t.Fatalf("daemon did not start exactly the clicked %s: %+v", target, committed)
				}
				path := forceStackPath(target) + "/" + id
				unpublished := r.call("owner", http.MethodGet, path, nil)
				var waiting dispatch.ForceStartRequestState
				if unpublished.Status != http.StatusOK || json.Unmarshal(unpublished.Body, &waiting) != nil ||
					waiting.Request.RequestID != id || waiting.Request.Issue != target || waiting.Result != nil {
					t.Fatalf("held publication did not leave a readable pending request: HTTP %d %s", unpublished.Status, unpublished.Body)
				}

				r.holdPublication.Store(false)
				testwait.Eventually(t, "public request status to report the actual committed outcome", func() bool {
					answer := r.call("owner", http.MethodGet, path, nil)
					var recovered dispatch.ForceStartRequestState
					return answer.Status == http.StatusOK && json.Unmarshal(answer.Body, &recovered) == nil &&
						recovered.Request.RequestID == id && recovered.Request.Issue == target &&
						recovered.Result != nil && reflect.DeepEqual(*recovered.Result, committed)
				})
				answer := r.drive(map[string]any{"op": "end", "name": surface})
				if pending := r.result(answer, "pending", ""); pending.RequestID != id || pending.Issue != target {
					t.Fatal("browser's real pending response lost its issue or request identity")
				}
				r.firstPrompt(committed, r.actors["owner"], "cookie")
				r.noStart(ordinary)
				if r.projectForceRequestCount(ordinary) != 0 || r.projectForceRequestCount(target) != 1 {
					t.Fatal("the browser write created a request for another issue or more than one for its target")
				}
				after := r.daemon.api.state().Admission
				expected := append(slices.Clone(before.Active), target)
				if !slices.Equal(slices.Sorted(slices.Values(after.Active)), slices.Sorted(slices.Values(expected))) {
					t.Fatalf("only %s may take a slot: active before=%v after=%v", target, before.Active, after.Active)
				}
				daemonAfter := r.issue(target)
				if boardRank() != rank || daemonAfter == nil || daemonAfter.Rank != rank ||
					daemonAfter.Priority != daemonBefore.Priority || daemonAfter.Resolved != daemonBefore.Resolved {
					t.Fatal("Force start changed the target's board rank or priority")
				}
				r.save("project-"+surface+"-after.json", map[string]any{
					"admission": after, "board_rank": rank, "stable_result": committed, "browser_error": answer.Stderr,
				})
				if answer.Stderr != "" {
					t.Errorf("scoped browser outcome not confirmed; daemon and stable status read both say started for %s: %s", id, answer.Stderr)
				}
			})
		})
	}
}

func forceStackScopeCode(as string) string {
	if as == "reader" || as == "broker-reader" {
		return "READ_ONLY_TOKEN"
	}
	return "OAUTH_SCOPE_REQUIRED"
}
