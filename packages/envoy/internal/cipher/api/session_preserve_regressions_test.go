package api_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestEverySessionPreservationReleasePathIsChecked inventories the value-release and upstream-use
// boundaries separately. Each row first obtains a genuine grant under broad untagged rules; the
// proxy rows obtain real placeholders and the warm rows forward an authorized request. Losing
// admission must then release no value, mint no token and start no upstream call, while leaving
// that same grant retryable. Neither cold nor warm use may rely on the CONNECT grant's target
// when a sibling grant is selected by the request's placeholder.
func TestEverySessionPreservationReleasePathIsChecked(t *testing.T) {
	for _, path := range []string{"request", "legacy", "own cold", "sibling cold", "own warm", "sibling warm"} {
		t.Run(path, func(t *testing.T) {
			r := newPreservationRig(t, preservePattern)
			c := r.job(t, preservePublicJob, preserveService)
			switch path {
			case "request":
				g := r.ask(t, c, preservePush, "acme/outside")
				r.refused(t, c, g, "SESSION_PRESERVE_SCOPE", http.StatusForbidden, nil)
			case "legacy":
				g, body := r.legacy(t, c, "outside")
				r.refused(t, c, g, "SESSION_PRESERVE_SCOPE", http.StatusForbidden, body)
			default:
				g := r.ask(t, c, preserveProxy, "acme/widgets")
				released := r.served(t, c, g, preserveProxy, nil)
				password := released.Airlock.ProxyPassword
				if path == "sibling cold" || path == "sibling warm" {
					other := r.ask(t, c, preserveProxy, "acme/gadgets")
					password = r.served(t, c, other, preserveProxy, nil).Airlock.ProxyPassword
				}
				client := r.proxyClient(t, password)
				slot := preservationSlot(t, released)
				if path == "own warm" || path == "sibling warm" {
					if answer, _ := r.call(t, client, slot, "acme/widgets"); answer.StatusCode != http.StatusOK {
						t.Fatalf("authorized warm-up = %d", answer.StatusCode)
					}
				}
				r.dispatch.SetAdmitted("ACME", []string{"acme/gadgets"})
				r.proxyRefused(t, client, slot, "acme/widgets", "GRANT_REFUSED", http.StatusForbidden)
				r.live(t, g)
				r.dispatch.SetAdmitted("ACME", []string{"acme/widgets"})
				if answer, _ := r.call(t, client, slot, "acme/widgets"); answer.StatusCode != http.StatusOK {
					t.Fatalf("same grant after readmission = %d", answer.StatusCode)
				}
			}
		})
	}
}

// TestPreservationUsesTheEffectiveLegacyForm distinguishes the profile's bare token from the
// installations object the old github_app field hands over. Both are real supported forms of the
// same one-repository grant, but the legacy response must use the effective installation form
// and read_only's permission cut. Two repositories and an outside repository still release
// nothing. A separate raw App-JWT release remains refused; no legacy request bypasses the
// existing CreateNarrowed/checkTarget rule that refuses a target on an App-JWT profile.
func TestPreservationUsesTheEffectiveLegacyForm(t *testing.T) {
	t.Run("raw App JWT is refused", func(t *testing.T) {
		profiles := policytest.KindsFile(`{"name":"PRESERVE_JWT","source":"PRESERVE_APP","tier":"agent","github":{"accounts":["acme"],"permissions":{"contents":"write","metadata":"read"},"value":"app"},"proxy":"github"}`)
		r := newPreservationRigOf(t, preservePattern, profiles, nil)
		c := r.job(t, preservePublicJob, preserveService)
		g := r.ask(t, c, "PRESERVE_JWT")
		r.refused(t, c, g, "SESSION_PRESERVE_SCOPE", http.StatusForbidden, nil)
	})
	const name = "PRESERVE_TOKEN"
	profiles := policytest.KindsFile(`{"name":"PRESERVE_TOKEN","source":"PRESERVE_APP","tier":"agent","github":{"accounts":["acme"],"permissions":{"contents":"write","metadata":"read"},"value":"token"}}`)
	r := newPreservationRigOf(t, preservePattern, profiles, nil)
	c := r.job(t, preservePublicJob, preserveService)
	g := r.ask(t, c, name, "acme/widgets")
	normal := r.served(t, c, g, name, nil)
	if normal.Airlock != nil || json.Valid([]byte(normal.Values[name])) {
		t.Fatalf("normal bare-token profile: has_airlock=%t value_is_json=%t; want the token itself outside the airlock", normal.Airlock != nil, json.Valid([]byte(normal.Values[name])))
	}
	for _, readOnly := range []bool{false, true} {
		t.Run(fmt.Sprintf("read_only=%t", readOnly), func(t *testing.T) {
			g, body := r.legacyWith(t, c, readOnly, "widgets")
			before := len(r.mints(t))
			answer := r.served(t, c, g, preserveApp, body)
			if answer.Airlock != nil {
				t.Fatal("legacy effective installation token was left behind the airlock")
			}
			var value struct {
				Installations map[string]struct {
					InstallationID int64     `json:"installation_id"`
					Token          string    `json:"token"`
					ExpiresAt      time.Time `json:"expires_at"`
				} `json:"installations"`
			}
			if err := json.Unmarshal([]byte(answer.Values[preserveApp]), &value); err != nil || len(value.Installations) != 1 {
				t.Fatalf("effective legacy value has invalid installations form (sha256=%x), %v; want the installations object of acme alone, not the profile's bare token", sha256.Sum256([]byte(answer.Values[preserveApp])), err)
			}
			if one := value.Installations["acme"]; one.InstallationID != 41 || one.Token == "" || !one.ExpiresAt.After(time.Now()) {
				t.Fatalf("effective legacy installation: id=%d has_token=%t expires_at=%s; want installation 41's token and future expiry", one.InstallationID, one.Token != "", one.ExpiresAt)
			}
			minted := r.mints(t)[before:]
			level := "write"
			if readOnly {
				level = "read"
			}
			if len(minted) != 1 || minted[0].path != "/app/installations/41/access_tokens" || !slices.Equal(minted[0].Repositories, []string{"widgets"}) || !reflect.DeepEqual(minted[0].Permissions, map[string]string{"contents": level, "metadata": "read"}) {
				t.Fatalf("effective legacy mint = %+v; want installation 41, widgets alone and contents %s/metadata read", minted, level)
			}
		})
	}
	for _, repositories := range [][]string{{"outside"}, {"gadgets", "widgets"}} {
		g, body := r.legacyWith(t, c, false, repositories...)
		r.refused(t, c, g, "SESSION_PRESERVE_SCOPE", http.StatusForbidden, body)
	}
}

// askMany creates a valid signed multi-secret request. Locations are deliberately absent: the
// production record protocol allows them only on a one-name request.
func (r *preservationRig) askMany(t *testing.T, c caller, names ...string) string {
	t.Helper()
	details := make([]record.AuthorizationDetail, len(names))
	for i, name := range names {
		details[i] = record.AuthorizationDetail{Type: record.KindAgentSecret, Identifier: name, Actions: []string{"inject"}}
	}
	signed, err := record.Sign(c.key, r.URL, details, "save the stopped session", "", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	status, body := r.session(t, c.key, c.id, http.MethodPost, "/v1/requests", map[string]any{"request": signed})
	answer := decode[wireCreateRequestResponse](t, body)
	if status != http.StatusOK || answer.State != "granted" || answer.GrantID == nil {
		t.Fatalf("multi-name request %v = %d %s; want an immediate grant before preservation checks", names, status, body)
	}
	return *answer.GrantID
}

// narrowRecordedTarget seeds release-loop coverage, following target_test.go's recorded-target
// fixture convention. The real HTTP request above already granted these names with their broad
// profile scope; this only narrows one recorded name to a repository within that scope. It does
// not claim that today's signed multi-secret protocol accepts per-name locations, change the
// policy/grant decision, or bypass the production release/mint checks.
func (r *preservationRig) narrowRecordedTarget(t *testing.T, grant, name string, target record.Target) {
	t.Helper()
	changed, err := r.Store.Pool.Exec(t.Context(), `update request_secrets
		set target_account=$3, target_repositories=$4
		where request_id=(select request_id from grants where id=$1) and name=$2`,
		grant, name, target.Account, target.Repositories)
	if err != nil {
		t.Fatalf("narrow the recorded fixture target of %s to %s: %v", name, target.String(), err)
	}
	if changed.RowsAffected() != 1 {
		t.Fatalf("narrowed %d recorded fixture targets of %s; want one", changed.RowsAffected(), name)
	}
}

// TestPreservationChecksEveryNameBeforeMinting attempts a mixed grant with a valid GitHub name
// sorted before an invalid non-GitHub name: a check inside the mint loop would mint the former
// before refusing the latter. It also drops only the non-airlock name's repository after an
// initially allowed mixed release. The proxy's cold read must check that name too, even though
// AirlockValues returns only the name held behind the airlock.
func TestPreservationChecksEveryNameBeforeMinting(t *testing.T) {
	t.Run("no earlier mint before a later invalid name", func(t *testing.T) {
		r := newPreservationRig(t, preservePattern)
		c := r.job(t, preservePublicJob, preserveService)
		g := r.askMany(t, c, preservePush, "WORKER_TOKEN")
		r.narrowRecordedTarget(t, g, preservePush, record.Target{Account: "acme", Repositories: []string{"widgets"}})
		r.refused(t, c, g, "SESSION_PRESERVE_SCOPE", http.StatusForbidden, nil)
	})
	t.Run("airlock checks the name it does not return", func(t *testing.T) {
		r := newPreservationRig(t, preservePattern)
		c := r.job(t, preservePublicJob, preserveService)
		g := r.askMany(t, c, preservePush, preserveProxy)
		r.narrowRecordedTarget(t, g, preservePush, record.Target{Account: "acme", Repositories: []string{"gadgets"}})
		r.narrowRecordedTarget(t, g, preserveProxy, record.Target{Account: "acme", Repositories: []string{"widgets"}})
		released := r.served(t, c, g, preserveProxy, nil)
		if released.Values[preservePush] == "" {
			t.Fatal("the initially allowed mixed grant returned no non-airlock value")
		}
		r.dispatch.SetAdmitted("ACME", []string{"acme/widgets"})
		client := r.proxyClient(t, released.Airlock.ProxyPassword)
		r.proxyRefused(t, client, preservationSlot(t, released), "acme/widgets", "GRANT_REFUSED", http.StatusForbidden)
		r.live(t, g)
	})
}

// TestPreservationAirlockCacheNeverSkipsTheFreshRead keeps one valid token and an unchanged policy
// while repeatedly calling through one TLS connection. Every new request must read R13 exactly
// once without minting another token. A later malformed answer starts no upstream request, and
// the same cached token works again once the answer is readable. Both cache-return branches are
// exercised by the separate cached-use regression as well.
func TestPreservationAirlockCacheNeverSkipsTheFreshRead(t *testing.T) {
	preservationAllowedCache(t)
}

func preservationAllowedCache(t *testing.T) {
	t.Helper()
	r := newPreservationRig(t, preservePattern)
	c := r.job(t, preservePublicJob, preserveService)
	g := r.ask(t, c, preserveProxy, "acme/widgets")
	released := r.served(t, c, g, preserveProxy, nil)
	client := r.proxyClient(t, released.Airlock.ProxyPassword)
	slot := preservationSlot(t, released)
	if answer, _ := r.call(t, client, slot, "acme/widgets"); answer.StatusCode != http.StatusOK {
		t.Fatalf("warm-up = %d", answer.StatusCode)
	}
	minted, reads := len(r.mints(t)), r.dispatch.AdmittedCalls()
	version := r.machine.PolicyVersion()
	upstream := r.upstream.Requests()
	token := upstream[len(upstream)-1].Header.Get("Authorization")
	for i := 1; i <= 3; i++ {
		if answer, reused := r.call(t, client, slot, "acme/widgets"); answer.StatusCode != http.StatusOK || !reused {
			t.Fatalf("cached request %d = %d, reused %t", i, answer.StatusCode, reused)
		}
		if r.dispatch.AdmittedCalls() != reads+i || len(r.mints(t)) != minted || r.machine.PolicyVersion() != version {
			t.Fatalf("cached request %d: reads=%d mints=%d version=%q; want %d, %d, %q", i, r.dispatch.AdmittedCalls(), len(r.mints(t)), r.machine.PolicyVersion(), reads+i, minted, version)
		}
		seen := r.upstream.Requests()
		if seen[len(seen)-1].Header.Get("Authorization") != token {
			t.Fatal("cached request changed the token")
		}
	}
	r.dispatch.SetAdmittedAnswer(http.StatusOK, `{"project":"ACME","repositories":null}`)
	r.proxyRefused(t, client, slot, "acme/widgets", "GRANT_UNREADABLE", http.StatusServiceUnavailable)
	r.dispatch.SetAdmittedAnswer(0, "")
	if answer, _ := r.call(t, client, slot, "acme/widgets"); answer.StatusCode != http.StatusOK || len(r.mints(t)) != minted {
		t.Fatalf("readable answer with same held token = %d, mints=%d; want 200 and %d", answer.StatusCode, len(r.mints(t)), minted)
	}
}

// preservationObservedGrants delegates to the actual broker and signals completed connection
// reads. Once the only request has reached the upstream, subsequent reads are its carried-call
// watcher. Observing the second watch read also proves the first watch check finished.
type preservationObservedGrants struct {
	proxy.GrantSource
	reads chan struct{}
}

func (g preservationObservedGrants) AirlockConnection(ctx context.Context, password string) (requests.AirlockConnection, error) {
	conn, err := g.GrantSource.AirlockConnection(ctx, password)
	g.reads <- struct{}{}
	return conn, err
}

// TestPreservationDoesNotAbortAnAuthorizedInFlightRequest keeps an upstream response streaming
// while admission is removed or R13 becomes unreadable. Three real carried-call checks run on a
// controlled clock; they must not add preservation reads or cut this already-authorized call.
// Its full tail must arrive, but the next request on the same grant must be refused before it
// reaches upstream. This is not an extension to token or grant lifetimes.
func TestPreservationDoesNotAbortAnAuthorizedInFlightRequest(t *testing.T) {
	for _, outage := range []bool{false, true} {
		t.Run(map[bool]string{false: "removed", true: "unreadable"}[outage], func(t *testing.T) {
			clk := clocktest.New(time.Now())
			reads := make(chan struct{}, 32)
			const watch = 10 * time.Second
			r := newPreservationRigOf(t, preservePattern, preservationProfiles, func(o *proxy.Options) {
				o.Clock, o.Watch = clk, watch
				o.Grants = preservationObservedGrants{o.Grants, reads}
			})
			c := r.job(t, preservePublicJob, preserveService)
			g := r.ask(t, c, preserveProxy, "acme/widgets")
			released := r.served(t, c, g, preserveProxy, nil)
			client := r.proxyClient(t, released.Airlock.ProxyPassword)
			slot := preservationSlot(t, released)
			release := make(chan struct{})
			finish := sync.OnceFunc(func() { close(release) })
			t.Cleanup(finish)
			r.upstream.AnswerWith(func(w http.ResponseWriter, request *http.Request, seen proxyrulestest.Request) bool {
				if seen.Path != "/repos/acme/widgets" {
					return false
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "authorized\n")
				w.(http.Flusher).Flush()
				select {
				case <-release:
					_, _ = io.WriteString(w, "finished\n")
				case <-request.Context().Done():
				}
				return true
			})
			req, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, "https://api.github.com/repos/acme/widgets", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+slot)
			answer, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer answer.Body.Close()
			prefix := make([]byte, len("authorized\n"))
			if _, err := io.ReadFull(answer.Body, prefix); err != nil || answer.StatusCode != http.StatusOK || string(prefix) != "authorized\n" {
				t.Fatalf("authorized stream start = %d %q, %v", answer.StatusCode, prefix, err)
			}
			for n := len(reads); n > 0; n-- {
				<-reads
			}
			before := r.dispatch.AdmittedCalls()
			if outage {
				r.dispatch.SetAdmittedAnswer(http.StatusServiceUnavailable, `{"code":"DATABASE_UNAVAILABLE"}`)
			} else {
				r.dispatch.SetAdmitted("ACME", []string{"acme/gadgets"})
			}
			for range 3 {
				clk.AwaitArmedAt(t, "the carried-call watch", clk.Now().Add(watch))
				clk.Advance(watch)
				testwait.Receive(t, "the carried-call watch's real grant read", reads)
			}
			if got := r.dispatch.AdmittedCalls(); got != before {
				t.Fatalf("periodic carried-call checks added %d preservation reads; want none", got-before)
			}
			finish()
			tail, err := io.ReadAll(answer.Body)
			if err != nil || string(tail) != "finished\n" {
				t.Fatalf("already-authorized stream tail = %q, %v; want finished with no new mid-stream abort", tail, err)
			}
			_ = answer.Body.Close()
			code, status := "GRANT_REFUSED", http.StatusForbidden
			if outage {
				code, status = "GRANT_UNREADABLE", http.StatusServiceUnavailable
			}
			r.proxyRefused(t, client, slot, "acme/widgets", code, status)
		})
	}
}
