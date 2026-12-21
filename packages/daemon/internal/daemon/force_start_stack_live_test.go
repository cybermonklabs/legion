//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestForceStartRunningStack is deliberately one stack, not one fixture per row.
// Not parallel: it restarts the external JetStream server this binary holds alone.
func TestForceStartRunningStack(t *testing.T) {
	// Not parallel: this proof restarts its one external JetStream server.
	r := newForceStackRig(t)
	owner := r.broker.broker.Operator
	r.actors["owner"] = forceStackActor(owner, "", "", "", false)
	// A successful own-project broker publication is the first operation. There is
	// capacity here, but the controlled signal holds every ordinary new start.
	bootstrap := r.eligible("initial own-project decision")
	started := r.result(r.call("owner", "POST", forceStackPath(bootstrap), map[string]any{}), "started", "")
	r.firstPrompt(started, r.actors["owner"], "cookie")
	var publishedBy []byte
	if err := r.board.QueryRow(t.Context(), `select published_by from force_start_decisions where request_id = $1`, started.RequestID).Scan(&publishedBy); err != nil {
		t.Fatal(err)
	}
	var publisher dispatch.ForceStartActor
	if err := json.Unmarshal(publishedBy, &publisher); err != nil {
		t.Fatal(err)
	}
	if publisher.Kind != "session" || publisher.ID != "legion-daemon:"+rigP || !publisher.Proven || publisher.Owner == nil || *publisher.Owner != owner {
		t.Fatal("the first accepted publication was not the broker-proven own-project daemon's")
	}
	r.save("initial-own-project-publication.json", map[string]any{"request_id": started.RequestID, "result": started, "published_by": publisher})
	// That real run now fills the ceiling for every later surface.
	r.grantsAndCredentials()
	t.Run("CapacityHoldsOnlyTheTargetBypass", func(t *testing.T) { defer r.useTest(t)(); r.capacityCases(t) })
	t.Run("NamedPrerequisites", func(t *testing.T) { defer r.useTest(t)(); r.prerequisiteCases(t, bootstrap) })
	t.Run("CredentialAndSurfaceMatrix", func(t *testing.T) { defer r.useTest(t)(); r.surfaceCases(t) })
	t.Run("DurableIntakeAndRecovery", func(t *testing.T) { defer r.useTest(t)(); r.transportCases(t) })
	t.Run("ProjectIssueSurfaces", func(t *testing.T) { defer r.useTest(t)(); r.projectIssueSurfaces(t) })
	r.drive(map[string]any{"op": "close"})
}

func forceStackPath(issue string) string { return "/api/v2/issues/" + issue + "/force-start-requests" }

func (r *forceStackRig) grantsAndCredentials() {
	r.t.Helper()
	for _, token := range []struct {
		name   string
		scopes []string
		as     string
	}{
		{"personal", []string{"force-start"}, "owner"},
		{"person-scoped", []string{"person", "force-start"}, "owner"},
		{"ordinary", []string{"person", "approve"}, "owner"},
		{"p0", []string{"person", "approve", "p0"}, "owner"},
		{"defaults", nil, "owner"},
		{"reader", []string{"read", "person"}, "owner"},
		{"nonholder-token", []string{"person", "approve"}, "nonholder"},
	} {
		order := map[string]any{"op": "mint", "name": token.name, "as": token.as}
		if token.scopes != nil {
			order["scopes"] = token.scopes
		}
		answer := r.drive(order)
		if answer.Status != 201 {
			r.t.Fatalf("mint %s failed: %d %s", token.name, answer.Status, answer.Body)
		}
		var minted struct {
			ID, Name, Owner string
			Scopes          []string
		}
		if err := json.Unmarshal(answer.Body, &minted); err != nil {
			r.t.Fatal(err)
		}
		var historical []string
		for _, scope := range minted.Scopes {
			if scope != "force-start" && scope != "read" {
				historical = append(historical, scope)
			}
		}
		r.actors[token.name] = forceStackActor(minted.Owner, minted.ID, minted.Name, "", false, historical...)
		if token.name != "personal" && token.name != "person-scoped" && strings.Contains(strings.Join(minted.Scopes, " "), "force-start") {
			r.t.Fatal("absent-grant: ordinary, p0, read-only or default mint inherited force-start")
		}
	}
	ordinaryRole := r.broker.registeredRole("ordinary-broker")
	ordinaryClient := r.broker.brokerClientFor(ordinaryRole)
	ordinaryToken, err := ordinaryClient.Token(r.t.Context())
	if err != nil {
		r.t.Fatal(err)
	}
	r.handed = append(r.handed, ordinaryToken.AccessToken)
	tokenFile := r.broker.file("ordinary-broker.token", ordinaryToken.AccessToken)
	r.drive(map[string]any{"op": "import-broker", "name": "ordinary-broker", "path": tokenFile,
		"key": ordinaryRole.keyDir + "/" + cipherclient.RoleKeyFile, "login": ordinaryRole.session})
	// Narrow the same registered role's real broker trade, not its token or an auth flag.
	identity, err := cipherclient.MachineIdentity(getenvOf(map[string]string{
		cipherclient.IdentityVar: cipherclient.IdentityKubernetes, cipherclient.MachineTokenFileVar: ordinaryRole.subject,
	}))
	if err != nil {
		r.t.Fatal(err)
	}
	readerClient, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(r.broker.broker.URL), Key: ordinaryRole.key, Subject: identity, Session: ordinaryRole.session,
		Scope: "read", NoLauncherCredential: true, HTTP: cipherclient.HTTPClient(), Log: quietLogger(),
	})
	if err != nil {
		r.t.Fatal(err)
	}
	readerToken, err := readerClient.Token(r.t.Context())
	if err != nil {
		r.t.Fatal(err)
	}
	if readerToken.Scope != "read" {
		r.t.Fatalf("broker read trade granted scopes %q, want read alone", readerToken.Scope)
	}
	r.handed = append(r.handed, readerToken.AccessToken)
	readerFile := r.broker.file("broker-reader.token", readerToken.AccessToken)
	r.drive(map[string]any{"op": "import-broker", "name": "broker-reader", "path": readerFile,
		"key": ordinaryRole.keyDir + "/" + cipherclient.RoleKeyFile, "login": ordinaryRole.session})
	r.save("broker-reader-trade.json", map[string]any{"requested_scope": "read", "granted_scope": readerToken.Scope, "session": ordinaryRole.session})
	for _, broker := range []struct {
		name   string
		scopes []string
	}{
		{"broker", []string{"force-start"}},
		{"broker-person", []string{"person", "force-start"}},
		{"broker-unscoped", []string{"person"}},
	} {
		answer := r.drive(map[string]any{"op": "broker", "name": broker.name, "scopes": broker.scopes})
		var historical []string
		for _, scope := range broker.scopes {
			if scope != "force-start" {
				historical = append(historical, scope)
			}
		}
		r.actors[broker.name] = forceStackActor(answer.Owner, "", "", answer.Session, true, historical...)
	}
	for _, as := range forceStackUnscopedCredentials {
		r.requireUnscopedCredential(as)
	}
	for _, as := range []string{"nonholder", "ordinary"} {
		for _, op := range []string{"mint", "widen", "consent"} {
			before := r.grantsSnapshot()
			method, path := "POST", "/api/v1/me/agent-tokens"
			body := map[string]any{"name": "forbidden", "scopes": []string{"person", "force-start"}}
			if op == "widen" {
				method = "PATCH"
				id := r.actors["ordinary"].Act.TokenID
				if as == "nonholder" {
					id = r.actors["nonholder-token"].Act.TokenID
				}
				path += "/" + id
				body = map[string]any{"scopes": []string{"person", "force-start"}}
			}
			var answer forceStackReply
			if op == "consent" {
				// Use a real pending device authorization, not a nonexistent record.
				answer = r.drive(map[string]any{"op": "consent", "as": as})
			} else {
				answer = r.call(as, method, path, body)
			}
			if answer.Status != 403 || !strings.Contains(string(answer.Body), "OAUTH_SCOPE_REQUIRED") {
				r.t.Fatalf("refused-delegation %s %s: %d %s", as, op, answer.Status, answer.Body)
			}
			if r.grantsSnapshot() != before {
				r.t.Fatal("refused-delegation changed stored grants or scopes")
			}
		}
	}
	r.grantsRead()
}

func (r *forceStackRig) grantsRead() {
	r.t.Helper()
	type holderKey struct {
		person, tokenID, tokenOwner string
	}
	type grant struct {
		Key       holderKey
		Holder    json.RawMessage `json:"holder"`
		GrantedBy string          `json:"granted_by"`
		GrantedAt time.Time       `json:"granted_at"`
	}
	var expected []grant
	rows, err := r.board.Query(r.t.Context(), `select g.person, coalesce(g.token_id::text,''), coalesce(t.owner,''), g.granted_by, g.granted_at from explicit_scope_grants g left join agent_tokens t on t.id = g.token_id order by g.person nulls last, g.token_id nulls last`)
	if err != nil {
		r.t.Fatal(err)
	}
	for rows.Next() {
		var person *string
		var id, owner string
		var g grant
		if err := rows.Scan(&person, &id, &owner, &g.GrantedBy, &g.GrantedAt); err != nil {
			rows.Close()
			r.t.Fatal(err)
		}
		if person != nil {
			g.Key = holderKey{person: *person}
		} else {
			g.Key = holderKey{tokenID: id, tokenOwner: owner}
		}
		expected = append(expected, g)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	rows.Close()
	for _, as := range []string{"personal", "ordinary", "reader", "nonholder"} {
		before := r.grantsSnapshot()
		answer := r.call(as, "GET", "/api/v2/force-start-grants", nil)
		if answer.Status != 200 {
			r.t.Fatalf("grants reader %s: HTTP %d", as, answer.Status)
		}
		var page struct {
			Items []map[string]json.RawMessage `json:"items"`
			Total int                          `json:"total"`
		}
		if err := json.Unmarshal(answer.Body, &page); err != nil {
			r.t.Fatal(err)
		}
		if page.Total != len(expected) || len(page.Items) != len(expected) {
			r.t.Fatal("grants read omitted or synthesized a holder")
		}
		byHolder := map[holderKey]grant{}
		for _, raw := range page.Items {
			forceStackFields(r.t, raw, "holder", "granted_by", "granted_at")
			var g grant
			encoded, _ := json.Marshal(raw)
			if err := json.Unmarshal(encoded, &g); err != nil {
				r.t.Fatal(err)
			}
			var holder map[string]json.RawMessage
			if err := json.Unmarshal(g.Holder, &holder); err != nil {
				r.t.Fatal(err)
			}
			var parsed struct {
				Person string `json:"person"`
				Token  *struct {
					ID    string `json:"id"`
					Owner string `json:"owner"`
				} `json:"token"`
			}
			if err := json.Unmarshal(g.Holder, &parsed); err != nil {
				r.t.Fatal(err)
			}
			if token, ok := holder["token"]; ok {
				forceStackFields(r.t, holder, "token")
				var identity map[string]json.RawMessage
				if err := json.Unmarshal(token, &identity); err != nil {
					r.t.Fatal(err)
				}
				forceStackFields(r.t, identity, "id", "owner")
				if parsed.Token == nil {
					r.t.Fatal("grants read omitted token identity")
				}
				g.Key = holderKey{tokenID: parsed.Token.ID, tokenOwner: parsed.Token.Owner}
			} else {
				forceStackFields(r.t, holder, "person")
				g.Key = holderKey{person: parsed.Person}
			}
			byHolder[g.Key] = g
		}
		for _, want := range expected {
			got, ok := byHolder[want.Key]
			if !ok || got.GrantedBy != want.GrantedBy || !got.GrantedAt.Equal(want.GrantedAt) {
				r.t.Fatalf("grants read changed exact holder, granted_by or granted_at: want=%+v got=%+v ok=%v", want, got, ok)
			}
		}
		if r.grantsSnapshot() != before {
			r.t.Fatal("grants reader changed stored grants or token scopes")
		}
		r.save("grants-"+as+".json", json.RawMessage(answer.Body))
	}
	before := r.grantsSnapshot()
	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		answer := r.call("owner", method, "/api/v2/force-start-grants", map[string]any{"person": "forged@example.com", "scope": "force-start"})
		if r.grantsSnapshot() != before {
			r.t.Fatal("non-GET grants request changed the store")
		}
		if answer.Status < 400 || answer.Status >= 500 {
			r.t.Fatalf("grant mutation method was not refused: %s %d", method, answer.Status)
		}
	}
	r.call("owner", "GET", "/api/v2/force-start-grants", map[string]any{"person": "forged@example.com", "grant": true})
	if r.grantsSnapshot() != before {
		r.t.Fatal("GET body changed grants")
	}
	r.call("owner", "GET", "/api/v2/force-start-grants?person=forged%40example.com&grant=true", nil)
	if r.grantsSnapshot() != before {
		r.t.Fatal("GET query changed grants")
	}
}

func (r *forceStackRig) capacityCases(t *testing.T) {
	for _, hold := range []struct {
		name    string
		ceiling int
		signal  bool
	}{
		{"ceiling-alone", 1, false}, {"signal-alone-with-room", 10000, true}, {"ceiling-and-signal", 1, true},
	} {
		t.Run(hold.name, func(t *testing.T) {
			defer r.useTest(t)()
			r.signals.blocked.Store(hold.signal)
			samples := r.signals.samples.Load()
			r.daemon.cfg.AdmissionCap = hold.ceiling
			r.daemon.restart()
			ordinary := r.eligible("ordinary held " + hold.name)
			target := r.eligible("forced eligible " + hold.name)
			var activeBefore int
			if err := r.daemon.pool.QueryRow(t.Context(), `select count(*) from slots`).Scan(&activeBefore); err != nil {
				t.Fatal(err)
			}
			if (hold.ceiling == 1 && activeBefore < hold.ceiling) || (hold.ceiling > 1 && activeBefore >= hold.ceiling) {
				t.Fatal("capacity premise did not hold: full ceiling or available signal-only capacity")
			}
			daemonBefore := r.issue(target)
			var before []byte
			if err := r.board.QueryRow(t.Context(), `select jsonb_build_array(rank, priority)::text from issues where key = $1`, target).Scan(&before); err != nil {
				t.Fatal(err)
			}
			result := r.result(r.call("personal", "POST", forceStackPath(target), map[string]any{}), "started", "")
			if immediate := r.issue(target); immediate.Rank != daemonBefore.Rank || immediate.Priority != daemonBefore.Priority || !reflect.DeepEqual(immediate.Resolved, daemonBefore.Resolved) {
				t.Fatal("Force start changed the daemon's rank or merge ordering priority")
			}
			r.firstPrompt(result, r.actors["personal"], "personal_token")
			r.noStart(ordinary)
			var activeAfter int
			if err := r.daemon.pool.QueryRow(t.Context(), `select count(*) from slots`).Scan(&activeAfter); err != nil {
				t.Fatal(err)
			}
			if activeAfter != activeBefore+1 {
				t.Fatal("Force start counted twice or started unrelated work")
			}
			var after []byte
			if err := r.board.QueryRow(t.Context(), `select jsonb_build_array(rank, priority)::text from issues where key = $1`, target).Scan(&after); err != nil {
				t.Fatal(err)
			}
			if string(before) != string(after) {
				t.Fatal("Force start changed board rank or merge ordering priority")
			}
			daemonAfter := r.issue(target)
			if daemonAfter.Rank != daemonBefore.Rank || daemonAfter.Priority != daemonBefore.Priority || !reflect.DeepEqual(daemonAfter.Resolved, daemonBefore.Resolved) {
				t.Fatal("Force start changed the daemon's rank or merge ordering priority")
			}
			testwait.Eventually(t, "this hold's ordinary admission to sample forceStackSignals.read", func() bool {
				return r.signals.samples.Load() > samples
			})
			r.save(hold.name+".json", map[string]any{"ceiling": hold.ceiling, "signal_at_limit": hold.signal, "source": "forceStackSignals.read", "before_rank_priority": json.RawMessage(before), "after_rank_priority": json.RawMessage(after), "unrelated_held": ordinary, "target": target, "request_id": result.RequestID})
		})
	}
}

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

func (r *forceStackRig) prerequisiteCases(t *testing.T, started string) {
	outside := r.broker.createIssue(rigP, "outside workflow "+uuid.NewString(), "")
	dependency := r.broker.createIssue(rigP, "unfinished prerequisite "+uuid.NewString(), "")
	blocked := r.eligible("blocked target")
	r.broker.call("PATCH", "/api/v1/issues/"+blocked, true, map[string]any{"blocked_by": []string{dependency}}, 200, nil)
	testwait.Eventually(t, "the daemon to read the unfinished dependency", func() bool {
		var held bool
		err := r.daemon.pool.QueryRow(t.Context(), `select exists(select 1 from dispatch_issues where key = $1 and $2 = any(blockers))`, blocked, dependency).Scan(&held)
		return err == nil && held
	})
	// Register a real, unapproved Dispatch document through its running architect.
	var document struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	r.broker.call("GET", "/api/v1/issues/"+started, true, nil, 200, &document)
	architectToken := r.daemon.token(idleRigIssue{key: started, role: claim.RoleArchitect})
	architect := testwait.Until(t, "the architect's current launch to register", func() (idleRigRole, bool) {
		current := r.daemon.api.claim(architectToken)
		if !idleRigWorking(current.State) {
			return idleRigRole{}, false
		}
		registered := r.daemon.agents.role(started, string(claim.RoleArchitect))
		return registered, registered.Generation == current.Generation &&
			registered.Session == current.Session && registered.Secret != ""
	})
	t.Logf("using the registered architect %s generation %d, session %s", architectToken, architect.Generation, architect.Session)
	grant := sessionGrants(t, r.daemon.api, architect.Session, architect.Secret, started)
	if status, body := r.daemon.api.request("POST", "/legion/v1/gates/register",
		api.GateRegisterRequest{GrantID: grant(), Issue: started, ArtifactID: document.PrimaryArtifactID, Version: 1}, false); status != 200 {
		t.Fatalf("real architect gate registration: %d %s", status, body)
	}
	gateChild := r.broker.createIssue(rigP, "closed design child "+uuid.NewString(), "")
	r.broker.call("PATCH", "/api/v1/issues/"+gateChild, true,
		map[string]any{"parent": started, "status": "todo", "priority": 2}, 200, nil)
	testwait.Eventually(t, "closed-gate child in its actual owning tree", func() bool {
		child := r.issue(gateChild)
		return child != nil && child.Tree == started
	})
	for _, tc := range []struct{ name, key, code string }{
		{"outside-workflow", outside, "FORCE_START_OUTSIDE_WORKFLOW"},
		{"already-started", started, "FORCE_START_ALREADY_STARTED"},
		{"unfinished-dependency", blocked, "FORCE_START_DISPATCH_BLOCKER"},
		{"closed-gate", gateChild, "FORCE_START_DESIGN_GATE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer r.useTest(t)()
			for _, surface := range []string{"api", "dispatch", "legion", "browser", "outline"} {
				as := "personal"
				switch surface {
				case "api":
					r.result(r.call(as, "POST", forceStackPath(tc.key), map[string]any{}), "refused", tc.code)
				case "browser", "outline":
					as = "owner"
					r.result(r.drive(map[string]any{"op": "browser", "as": as, "issue": tc.key, "visible": true, "click": true, "state": "refused", "code": tc.code, "newPage": surface == "outline"}), "refused", tc.code)
				default:
					answer := r.drive(map[string]any{"op": surface, "as": as, "issue": tc.key})
					if answer.Code == 0 || !strings.Contains(answer.Stdout+answer.Stderr, tc.code) {
						t.Fatalf("command did not return named prerequisite %s: %+v", tc.code, answer)
					}
				}
				if tc.key != started {
					r.noStart(tc.key)
				}
			}
		})
	}
	paused := r.eligible("paused project target")
	status, body := r.daemon.api.request("POST", "/legion/v1/operator/project/pause", api.OperatorPauseRequest{Reason: "acceptance prerequisite"}, true)
	if status != 200 {
		t.Fatalf("actual operator pause: %d %s", status, body)
	}
	r.result(r.call("owner", "POST", forceStackPath(paused), map[string]any{}), "refused", "FORCE_START_PROJECT_PAUSED")
	r.noStart(paused)
	status, body = r.daemon.api.request("POST", "/legion/v1/operator/project/resume", nil, true)
	if status != 200 {
		t.Fatalf("actual operator resume: %d %s", status, body)
	}
	for _, surface := range []string{"api", "dispatch", "legion", "browser", "outline"} {
		key := r.broker.createIssue(rigQ, "unconfigured project "+surface+uuid.NewString(), "")
		var answer forceStackReply
		switch surface {
		case "api":
			answer = r.call("personal", "POST", forceStackPath(key), map[string]any{})
		case "browser", "outline":
			answer = r.drive(map[string]any{"op": "browser", "as": "owner", "issue": key, "visible": true, "click": true, "code": "LEGION_NOT_CONFIGURED", "newPage": surface == "outline"})
		default:
			answer = r.drive(map[string]any{"op": surface, "as": "personal", "issue": key})
			if answer.Code == 0 || !strings.Contains(answer.Stdout+answer.Stderr, "LEGION_NOT_CONFIGURED") {
				t.Fatal("unconfigured project's command did not report its named refusal")
			}
		}
		if surface == "api" || surface == "browser" || surface == "outline" {
			if answer.Status != 404 || !strings.Contains(string(answer.Body), "LEGION_NOT_CONFIGURED") {
				t.Fatal("unconfigured project did not refuse before request creation")
			}
		}
		var requests int
		if err := r.board.QueryRow(t.Context(), `select count(*) from force_start_requests where issue_key = $1`, key).Scan(&requests); err != nil {
			t.Fatal(err)
		}
		if requests != 0 {
			t.Fatal("unconfigured project recorded a pending Force start request")
		}
	}
}

func (r *forceStackRig) transportCases(t *testing.T) {
	// Pause the actual durable. A storage ack is witnessed in JetStream itself.
	key := r.eligible("durable pause then resume")
	r.pauseIntake(true)
	id := r.begin(key, "paused-intake")
	event := r.busEvent(t, key)
	r.pending(key, id)
	r.pauseIntake(false)
	result := r.result(r.drive(map[string]any{"op": "end", "name": "paused-intake"}), "started", "")
	r.firstPrompt(result, r.actors["owner"], "cookie")
	r.replay(t, event, result)
	// Disconnect keeps only the persisted request. Recovery does not create work.
	key = r.eligible("client disconnect")
	r.pauseIntake(true)
	id = r.begin(key, "client-disconnect")
	r.drive(map[string]any{"op": "disconnect", "name": "client-disconnect"})
	r.pending(key, id)
	r.pauseIntake(false)
	decision := r.decision(id)
	testwait.Eventually(t, "disconnected client's decision to publish", func() bool {
		var saved bool
		_ = r.board.QueryRow(t.Context(), `select exists(select 1 from force_start_decisions where request_id=$1)`, id).Scan(&saved)
		return saved
	})
	r.recovered(key, id, decision.Result)
	r.firstPrompt(decision.Result, r.actors["owner"], "cookie")
	// An undecided request waits out the actual shared 60-second deadline.
	key = r.eligible("expired durable intake")
	r.pauseIntake(true)
	id = r.begin(key, "expired-intake")
	expired := r.result(r.drive(map[string]any{"op": "end", "name": "expired-intake"}), "pending", "")
	if expired.RequestID != id {
		t.Fatal("pending response lost its recovery id")
	}
	r.pending(key, id)
	r.pauseIntake(false)
	late := r.decision(id)
	if late.Result.State != "refused" || late.Result.Code != "FORCE_START_EXPIRED" {
		t.Fatal("expired undecided request executed")
	}
	r.noStart(key)
	// A lifecycle transition after authorization supersedes an undecided request,
	// even when the label and status are restored before intake resumes.
	key = r.eligible("stale undecided authorization")
	r.pauseIntake(true)
	id = r.begin(key, "stale-intake")
	r.broker.call("PATCH", "/api/v1/issues/"+key, true, map[string]any{"status": "backlog", "labels_remove": []string{"legion"}}, 200, nil)
	r.broker.call("PATCH", "/api/v1/issues/"+key, true, map[string]any{"status": "todo", "labels_add": []string{"legion"}}, 200, nil)
	r.pauseIntake(false)
	r.result(r.drive(map[string]any{"op": "end", "name": "stale-intake"}), "refused", "FORCE_START_SUPERSEDED")
	r.noStart(key)
	for _, surface := range []string{"dispatch", "legion"} {
		key = r.eligible("pending command " + surface)
		r.pauseIntake(true)
		name := "pending-" + surface
		r.drive(map[string]any{"op": "begin-" + surface, "name": name, "as": "personal", "issue": key})
		id = r.requestID(key)
		answer := r.drive(map[string]any{"op": "end", "name": name})
		if answer.Code == 0 || !strings.Contains(answer.Stdout, "pending") || !strings.Contains(answer.Stdout, id) ||
			strings.Contains(answer.Stdout, ": started") || strings.Contains(answer.Stdout, ": refused") {
			t.Fatal("pending command invented an outcome, exited 0, or lost its request id")
		}
		r.pending(key, id)
		r.pauseIntake(false)
		if got := r.decision(id); got.Result.Code != "FORCE_START_EXPIRED" {
			t.Fatal("pending command executed after its deadline")
		}
		r.noStart(key)
	}
	for _, component := range []string{"daemon", "dispatch", "broker", "bus"} {
		for _, point := range []string{"before-decision", "after-commit-before-publication", "after-publication"} {
			t.Run(component+"/"+point, func(t *testing.T) {
				defer r.useTest(t)()
				key := r.eligible("restart " + component + " " + point)
				if point == "before-decision" {
					r.pauseIntake(true)
				} else if point == "after-commit-before-publication" {
					r.holdPublication.Store(true)
				}
				id := r.begin(key, "restart-"+component+"-"+point)
				event := r.busEvent(t, key)
				if point == "before-decision" {
					r.pending(key, id)
					if component == "dispatch" {
						r.drive(map[string]any{"op": "disconnect", "name": "restart-" + component + "-" + point})
					}
					r.restartComponent(t, component)
					r.pauseIntake(false)
				} else {
					committed := r.decision(id)
					if committed.Result.State != "started" || !committed.DecidedAt.Before(committed.Request.Deadline) {
						t.Fatal("late-publication premise: no pre-deadline committed start")
					}
					if point == "after-commit-before-publication" {
						r.firstPrompt(committed.Result, r.actors["owner"], "cookie")
						answer := r.call("owner", "GET", forceStackPath(key)+"/"+id, nil)
						var waiting dispatch.ForceStartRequestState
						if err := json.Unmarshal(answer.Body, &waiting); err != nil {
							t.Fatal(err)
						}
						if answer.Status != 200 || waiting.Result != nil {
							t.Fatal("result publication was not held after the committed first task")
						}
					}
					if point == "after-publication" {
						r.result(r.drive(map[string]any{"op": "end", "name": "restart-" + component + "-" + point}), "started", "")
					}
					if component == "dispatch" && point != "after-publication" {
						r.drive(map[string]any{"op": "disconnect", "name": "restart-" + component + "-" + point})
					}
					r.restartComponent(t, component)
					retained, err := store.ReadOnly(t.Context(), r.daemon.pool, "recover committed decision after restart", func(ctx context.Context, tx pgx.Tx) (*record.ForceStartDecision, error) {
						return record.NewStore().ForceStartDecision(ctx, tx, id)
					})
					if err != nil || retained == nil || !reflect.DeepEqual(*retained, committed) {
						t.Fatal("restart recovery lost or replaced the committed decision")
					}
					if point == "after-commit-before-publication" {
						// No deadline edits. The POST itself must return pending after 60 seconds.
						answer := r.drive(map[string]any{"op": "end", "name": "restart-" + component + "-" + point})
						if answer.Status == 0 && component == "dispatch" {
							// Dispatch's client disconnected before the process restart.
							committed := r.decision(id)
							timer := time.NewTimer(time.Until(committed.Request.Deadline))
							<-timer.C
						} else if pending := r.result(answer, "pending", ""); pending.RequestID != id {
							t.Fatal("delayed publication lost pending request identity")
						}
						r.holdPublication.Store(false)
					}
				}
				decision := r.decision(id)
				if decision.Result.State != "started" {
					t.Fatal("restart lost the committed or eligible start")
				}
				testwait.Eventually(t, "public recovery after restart retains the committed started result", func() bool {
					answer := r.call("owner", "GET", forceStackPath(key)+"/"+id, nil)
					var recovered dispatch.ForceStartRequestState
					return answer.Status == 200 && json.Unmarshal(answer.Body, &recovered) == nil && recovered.Result != nil && reflect.DeepEqual(*recovered.Result, decision.Result)
				})
				if point == "before-decision" {
					answer := r.drive(map[string]any{"op": "end", "name": "restart-" + component + "-" + point})
					if answer.Status != 0 || component != "dispatch" {
						r.result(answer, "started", "")
					}
				}
				r.recovered(key, id, decision.Result)
				r.firstPrompt(decision.Result, r.actors["owner"], "cookie")
				r.replay(t, event, decision.Result)
				r.save("restart-"+component+"-"+point+".json", map[string]any{"component": component, "point": point, "decision": decision})
			})
		}
	}
	r.rejectWriters(t, result)
	t.Run("fabricated-event", func(t *testing.T) { defer r.useTest(t)(); r.fabricatedEvent(t, event) })
	// A terminal record remains the same after workflow exit and a new generation.
	before := r.decision(result.RequestID)
	r.broker.call("PATCH", "/api/v1/issues/"+result.Issue, true, map[string]any{"status": "backlog", "labels_remove": []string{"legion"}}, 200, nil)
	testwait.Eventually(t, "workflow exit to remove run permission", func() bool { got := r.issue(result.Issue); return got != nil && got.RunPermit == nil })
	r.replay(t, event, result)
	r.broker.call("PATCH", "/api/v1/issues/"+result.Issue, true, map[string]any{"status": "todo", "labels_add": []string{"legion"}}, 200, nil)
	testwait.Eventually(t, "later workflow generation", func() bool { got := r.issue(result.Issue); return got != nil && got.Generation > *result.Generation })
	r.replay(t, event, result)
	if got := r.decision(result.RequestID); !reflect.DeepEqual(got, before) {
		t.Fatal("workflow exit or later generation replaced the original decision")
	}
	r.save("workflow-exit-later-generation.json", map[string]any{"original": before, "retained": r.decision(result.RequestID), "later_generation": r.issue(result.Issue).Generation})
}

type forceStackEvent struct {
	subject string
	data    []byte
}

func (r *forceStackRig) busEvent(t *testing.T, key string) forceStackEvent {
	t.Helper()
	subject := "notifications.dispatch.issue." + key + ".issue.force_start_requested"
	stream, err := r.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	msg := testwait.Until(t, "JetStream's stored request (publisher storage acknowledgement)", func() (*jetstream.RawStreamMsg, bool) {
		msg, err := stream.GetLastMsgForSubject(t.Context(), subject)
		return msg, err == nil
	})
	return forceStackEvent{subject, append([]byte(nil), msg.Data...)}
}

func (r *forceStackRig) replay(t *testing.T, event forceStackEvent, want dispatch.ForceStartResult) {
	t.Helper()
	var entries int
	if err := r.daemon.pool.QueryRow(t.Context(), `select coalesce(sum(entry),0) from phases where issue=$1`, want.Issue).Scan(&entries); err != nil {
		t.Fatal(err)
	}
	ack, err := r.js.Publish(t.Context(), event.subject, event.data)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := r.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "redelivered request acknowledged by the actual durable", func() bool {
		c, err := stream.Consumer(t.Context(), "legion-go-"+rigP+"-dispatch")
		if err != nil {
			return false
		}
		info, err := c.Info(t.Context())
		return err == nil && info.AckFloor.Stream >= ack.Sequence
	})
	// The public direct daemon route accepts an existing request id, never a force flag.
	status, body := r.daemon.api.request("POST", "/legion/v1/issues/"+want.Issue+"/force-start", map[string]any{"request_id": want.RequestID}, true)
	if status != 200 {
		t.Fatalf("request-id replay: %d %s", status, body)
	}
	var replayed dispatch.ForceStartResult
	if err := json.Unmarshal([]byte(body), &replayed); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(replayed, want) {
		t.Fatal("daemon request-id replay replaced the original correlated result")
	}
	r.recovered(want.Issue, want.RequestID, want)
	var after int
	if err := r.daemon.pool.QueryRow(t.Context(), `select coalesce(sum(entry),0) from phases where issue=$1`, want.Issue).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != entries {
		t.Fatal("redelivery or request-id replay created a second task/entry")
	}
}

func (r *forceStackRig) restartComponent(t *testing.T, component string) {
	t.Helper()
	switch component {
	case "daemon":
		r.daemon.restart()
	case "dispatch":
		r.broker.dispatch.stop()
		r.broker.dispatch.start()
	case "broker":
		r.broker.broker.Restart(t)
	case "bus":
		command := exec.CommandContext(t.Context(), os.Getenv("LEGION_E2E_FORCE_START_NATS_RESTART"))
		command.Dir = r.broker.root
		command.Env = []string{"PATH=" + os.Getenv("PATH"), "TMPDIR=" + testtmp.Dir(t, "")}
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("isolated JetStream restart failed (output withheld, %d bytes): %v", len(output), err)
		}
		testwait.Eventually(t, "same JetStream store after bus restart", func() bool { _, err := r.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS"); return err == nil })
	}
}

func (r *forceStackRig) rejectWriters(t *testing.T, result dispatch.ForceStartResult) {
	t.Helper()
	for _, writer := range []struct{ name, session, account, assertion string }{
		{"foreign-daemon", "legion-daemon:" + rigQ, ciphertest.OtherProjectDaemonAccount, "actual foreign-project daemon writer"},
		{"non-daemon", ciphertest.OtherProjectSession, ciphertest.OtherProjectAccount, "non-daemon writer"},
	} {
		role := r.broker.newRole(writer.name, writer.session, writer.name+"-pod")
		role.writeSubject(t, r.broker.broker.MintSubjectToken(t, writer.account, role.pod))
		client := r.broker.brokerClientFor(role)
		encoded, err := json.Marshal(map[string]any{"state": result.State, "generation": result.Generation,
			"actor": map[string]string{"kind": "session", "id": writer.session}})
		if err != nil {
			t.Fatal(err)
		}
		request, err := http.NewRequestWithContext(t.Context(), "PUT", r.broker.url+forceStackPath(result.Issue)+"/"+result.RequestID+"/state", bytes.NewReader(encoded))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		// Each writer gets a fresh key so KEY_REUSED cannot stand in for authorization.
		request.Header.Set("Idempotency-Key", uuid.NewString())
		response, err := (&http.Client{Transport: cipherclient.NewTokenTransport(client, http.DefaultTransport)}).Do(request)
		if err != nil {
			t.Fatal("writer control received no HTTP answer")
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || response.StatusCode != 403 || !strings.Contains(string(body), "ROLE_HOLDER_FORBIDDEN") {
			t.Fatalf("%s = HTTP %d %s, want 403 ROLE_HOLDER_FORBIDDEN", writer.assertion, response.StatusCode, body)
		}
		r.save(writer.name+"-refusal.json", map[string]any{"status": response.StatusCode, "body": json.RawMessage(body)})
	}
	subject, _ := r.broker.daemonSubject()
	_, transport := r.broker.daemonClient(subject)
	encoded, err := json.Marshal(map[string]any{"state": "refused", "generation": result.Generation, "code": "FABRICATED", "message": "conflicting replacement", "actor": map[string]string{"kind": "session", "id": "legion-daemon:" + rigP}})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(t.Context(), "PUT", r.broker.url+forceStackPath(result.Issue)+"/"+result.RequestID+"/state", bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Idempotency-Key", uuid.NewString())
	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		t.Fatal("own daemon's conflicting replacement received no HTTP answer")
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || response.StatusCode != 409 || !strings.Contains(string(body), "FORCE_START_DECISION_CONFLICT") {
		t.Fatal("own daemon replaced an immutable result or only hit an unrelated error")
	}
	r.recovered(result.Issue, result.RequestID, result)
}

func (r *forceStackRig) fabricatedEvent(t *testing.T, template forceStackEvent) {
	t.Helper()
	const eventNumber = 99_999_999
	key := r.eligible("fabricated authorization target")
	id := uuid.NewString()
	path := fmt.Sprintf("/api/v1/issues/%s/events?ids=%d", key, eventNumber)
	var stored []json.RawMessage
	r.broker.call(http.MethodGet, path, true, nil, http.StatusOK, &stored)
	if stored == nil || len(stored) != 0 {
		t.Fatalf("Dispatch did not return an empty feed for the fabricated event: %s", stored)
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(template.data, &envelope); err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(map[string]any{"id": eventNumber, "issue_key": key, "seq": eventNumber, "notify": true, "type": "issue.force_start_requested", "actor": map[string]any{"kind": "user", "id": r.broker.broker.Operator, "proven": true}, "payload": map[string]any{"request_id": id, "scopes": []string{"force-start"}, "owner": r.broker.broker.Operator}})
	envelope["payload"], _ = json.Marshal(string(payload))
	eventID := intake.DispatchEventID(eventNumber)
	envelope["event_id"], _ = json.Marshal(eventID)
	envelope["dedupe_key"], _ = json.Marshal(eventID)
	subject := "notifications.dispatch.issue." + key + ".issue.force_start_requested"
	envelope["topic"], _ = json.Marshal(subject)
	encoded, _ := json.Marshal(envelope)
	mark := r.broker.proxy.count()
	ack, err := r.js.Publish(t.Context(), subject, encoded)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := r.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "fabricated event to leave the real durable intake", func() bool {
		c, err := stream.Consumer(t.Context(), "legion-go-"+rigP+"-dispatch")
		if err != nil {
			return false
		}
		info, err := c.Info(t.Context())
		return err == nil && info.AckFloor.Stream >= ack.Sequence
	})
	if !slices.ContainsFunc(r.broker.proxy.since(mark), func(call proxyRecord) bool {
		return call.Method == http.MethodGet && call.Route == path && call.Status == http.StatusOK
	}) {
		t.Fatalf("acknowledged %s without an observed successful Dispatch read of %s", eventID, path)
	}
	var applied bool
	if err := r.daemon.pool.QueryRow(t.Context(), `select exists(select 1 from processed_events where source = 'dispatch' and event_id = $1)`, eventID).Scan(&applied); err != nil {
		t.Fatal(err)
	}
	if applied {
		t.Fatal("the daemon recorded a fabricated Dispatch event as applied")
	}
	var decisions int
	if err := r.daemon.pool.QueryRow(t.Context(), `select count(*) from force_start_decisions where request_id=$1`, id).Scan(&decisions); err != nil {
		t.Fatal(err)
	}
	if decisions != 0 {
		t.Fatal("fabricated authorization occupied a durable decision key")
	}
	r.noStart(key)
	r.save("fabricated-authorization.json", map[string]any{"issue": key, "request_id": id, "event_id": eventID, "applied": applied, "decisions": decisions, "started": false})
}

func forceStackScopeCode(as string) string {
	if as == "reader" || as == "broker-reader" {
		return "READ_ONLY_TOKEN"
	}
	return "OAUTH_SCOPE_REQUIRED"
}
