//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

// TestGitHubSessionRenewsOnUse runs `agent-secrets github-session` against a real broker whose
// grant values releases end each grant a few seconds after the release. The session renews its
// grant for a request alone: a successor for a request after the grant's half-life, a fresh grant
// for a request after the grant ended, and nothing for a session no request reaches. A successor
// the broker refuses for a grant it no longer holds stops the session when the try began more
// than githubSessionTry before the grant's end, and leaves the grant serving until its end when
// the try began later.
func TestGitHubSessionRenewsOnUse(t *testing.T) {
	t.Parallel()
	t.Run("a request after the half-life asks a successor and is served at once", func(t *testing.T) {
		t.Parallel()
		release := make(chan struct{})
		stand, ledger, session := startGitHubSessionLedger(t, 8*time.Second, func(r *http.Request, replaces string) {
			if replaces != "" {
				select {
				case <-release:
				case <-r.Context().Done():
				}
			}
		})
		first := ledger.released(0)
		if status, err := session.read(t.Context(), false); status != http.StatusOK || err != nil {
			t.Fatalf("first grant did not carry a read: %d, %v", status, err)
		}
		sleepUntil(first.pastHalfLife())
		if seen := ledger.counts(stand); seen.fresh != 1 || seen.replacing != 0 {
			t.Fatalf("before any request after the half-life the session sent %d fresh and %d successor requests, want the start's one", seen.fresh, seen.replacing)
		}
		asked := time.Now()
		if status, err := session.read(t.Context(), false); status != http.StatusOK || err != nil {
			t.Fatalf("a read after the half-life while the successor request was held: %d, %v", status, err)
		}
		successor := ledger.waitAsk(t, 2)
		if successor.replaces != first.grant || successor.at.Before(asked) {
			t.Fatal("the read after the half-life did not start one successor request that names the current grant")
		}
		close(release)
		ledger.waitReleases(t, 2)
		sleepUntil(first.expires.Add(300 * time.Millisecond))
		if status, err := session.read(t.Context(), false); status != http.StatusOK || err != nil {
			t.Fatalf("the successor did not carry a read after the first grant ended: %d, %v", status, err)
		}
		if seen := ledger.counts(stand); seen.fresh != 1 || seen.replacing != 1 || seen.releases != 2 {
			t.Fatalf("after the first grant ended: %d fresh requests, %d successor requests, %d releases; want the start's, one successor and their two releases", seen.fresh, seen.replacing, seen.releases)
		}
		session.stopAndWait(t)
	})
	t.Run("an idle session asks for no grant and keeps running", func(t *testing.T) {
		t.Parallel()
		stand, ledger, session := startGitHubSessionLedger(t, 4*time.Second, nil)
		first := ledger.released(0)
		sleepUntil(first.expires.Add(2 * time.Second))
		if seen := ledger.counts(stand); seen.fresh != 1 || seen.replacing != 0 || seen.releases != 1 {
			t.Fatalf("an idle session sent %d fresh and %d successor requests and %d releases across its grant's end, want the start's request and release", seen.fresh, seen.replacing, seen.releases)
		}
		if !session.running() {
			t.Fatalf("the idle session exited %d after its grant ended: %s", session.exitCode, session.diagnostics)
		}
		session.stopAndWait(t)
	})
	t.Run("the reads after the end take one fresh grant", func(t *testing.T) {
		t.Parallel()
		var fresh atomic.Int32
		stand, ledger, session := startGitHubSessionLedger(t, 4*time.Second, func(r *http.Request, replaces string) {
			if replaces == "" && fresh.Add(1) == 2 {
				select {
				case <-time.After(time.Second):
				case <-r.Context().Done():
				}
			}
		})
		first := ledger.released(0)
		sleepUntil(first.expires.Add(300 * time.Millisecond))
		if seen := ledger.counts(stand); seen.fresh != 1 || seen.replacing != 0 {
			t.Fatalf("before any read after the grant's end the session sent %d fresh and %d successor requests, want the start's one", seen.fresh, seen.replacing)
		}
		statuses := make(chan int, 4)
		var reads sync.WaitGroup
		for range cap(statuses) {
			reads.Go(func() {
				status, err := session.read(t.Context(), false)
				if err != nil {
					t.Errorf("a read after the grant's end: %v", err)
				}
				statuses <- status
			})
		}
		reads.Wait()
		close(statuses)
		for status := range statuses {
			if status != http.StatusOK {
				t.Fatalf("a read after the grant's end answered %d, want 200 under a fresh grant", status)
			}
		}
		if seen := ledger.counts(stand); seen.fresh != 2 || seen.replacing != 0 || seen.releases != 2 {
			t.Fatalf("four reads at once after the grant's end sent %d fresh and %d successor requests and %d releases; want one fresh request and its release after the start's", seen.fresh, seen.replacing, seen.releases)
		}
		session.stopAndWait(t)
	})
	t.Run("a grant revoked before its half-life stops the session before its end", func(t *testing.T) {
		t.Parallel()
		stand, ledger, session := startGitHubSessionLedger(t, 46*time.Second, nil)
		first := ledger.released(0)
		if status, err := session.read(t.Context(), false); status != http.StatusOK || err != nil {
			t.Fatalf("first grant did not carry a read: %d, %v", status, err)
		}
		c := newClient(cipheraddr.New(stand.rig.URL))
		if _, err := c.doProof(t.Context(), session.signer, http.MethodPost, "/v1/grants/"+first.grant+"/revoke", []byte(`{"session_id":"receiver-test-session"}`)); err != nil {
			t.Fatalf("revoke the session's grant: %v", err)
		}
		if status, err := session.read(t.Context(), false); status != http.StatusBadGateway || err != nil || len(githubSessionReads(stand.upstream)) != 1 {
			t.Fatalf("revoked read: status=%d, error=%v; want 502 and no added stand request", status, err)
		}
		sleepUntil(first.beforeHalfLife())
		if !session.running() {
			t.Fatalf("the session exited %d before its grant's half-life", session.exitCode)
		}
		sleepUntil(first.asked.Add(first.expires.Sub(first.asked)/2 + time.Second))
		if session.running() {
			live, cancel := context.WithDeadline(t.Context(), first.expires)
			_, _ = session.read(live, false)
			cancel()
		}
		select {
		case <-session.done:
		case <-time.After(time.Until(first.expires)):
			t.Fatal("the session did not stop on the refused successor before its grant ended")
		}
		if session.exitCode != 1 || !session.exitAt.Before(first.expires) {
			t.Fatalf("refused session exit=%d, %s before the grant's end; want 1 before the end", session.exitCode, first.expires.Sub(session.exitAt))
		}
		if seen := ledger.counts(stand); seen.replacing != 1 || ledger.waitAsk(t, 2).replaces != first.grant || !strings.Contains(session.diagnostics.String(), "refused the pilot grant successor") {
			t.Fatalf("the session stopped after %d successor requests without reporting the refusal of a successor of the revoked grant: %s", seen.replacing, session.diagnostics)
		}
	})
	t.Run("a successor refused near the grant's end leaves the grant serving until its end", func(t *testing.T) {
		t.Parallel()
		stand, ledger, session := startGitHubSessionLedger(t, 8*time.Second, nil)
		first := ledger.released(0)
		if status, err := session.read(t.Context(), false); status != http.StatusOK || err != nil {
			t.Fatalf("first grant did not carry a read: %d, %v", status, err)
		}
		if _, err := stand.rig.Store.Pool.Exec(t.Context(), "update grants set expires_at = clock_timestamp() where id = $1", first.grant); err != nil {
			t.Fatalf("end the session's grant in the broker: %v", err)
		}
		sleepUntil(first.pastHalfLife())
		live, cancel := context.WithDeadline(t.Context(), first.expires)
		_, _ = session.read(live, false)
		cancel()
		if successor := ledger.waitAsk(t, 2); successor.replaces != first.grant {
			t.Fatal("the read after the half-life did not start a successor request that names the current grant")
		}
		sleepUntil(first.expires.Add(-300 * time.Millisecond))
		if !session.running() {
			t.Fatalf("the session exited %d before its grant's end on a successor refused less than githubSessionTry before the end: %s", session.exitCode, session.diagnostics)
		}
		sleepUntil(first.expires.Add(300 * time.Millisecond))
		if status, err := session.read(t.Context(), false); status != http.StatusOK || err != nil {
			t.Fatalf("a read after the grant's end did not take a fresh grant: %d, %v", status, err)
		}
		if seen := ledger.counts(stand); seen.fresh != 2 || seen.replacing != 1 || seen.releases != 2 {
			t.Fatalf("after the end: %d fresh and %d successor requests, %d releases; want one fresh request after the refused successor", seen.fresh, seen.replacing, seen.releases)
		}
		session.stopAndWait(t)
		if diagnostics := session.diagnostics.String(); !strings.Contains(diagnostics, "could not renew the pilot grant; keeping the current grant until its deadline") || strings.Contains(diagnostics, "refused") {
			t.Fatalf("the successor refused near the end was not reported as a failed renewal: %s", diagnostics)
		}
	})
	t.Run("a successor that hangs leaves the grant serving until its end", func(t *testing.T) {
		t.Parallel()
		stand, ledger, session := startGitHubSessionLedger(t, 6*time.Second, func(r *http.Request, replaces string) {
			if replaces != "" {
				<-r.Context().Done()
			}
		})
		first := ledger.released(0)
		if status, err := session.read(t.Context(), false); status != http.StatusOK || err != nil {
			t.Fatalf("first grant did not carry a read: %d, %v", status, err)
		}
		sleepUntil(first.pastHalfLife())
		if seen := ledger.counts(stand); seen.fresh != 1 || seen.replacing != 0 {
			t.Fatalf("before any request after the half-life the session sent %d fresh and %d successor requests, want the start's one", seen.fresh, seen.replacing)
		}
		for range 2 {
			live, cancel := context.WithDeadline(t.Context(), first.expires)
			status, err := session.read(live, false)
			cancel()
			if status != http.StatusOK || err != nil || !time.Now().Before(first.expires) {
				t.Fatalf("the current grant did not carry a read before its end while the successor request hung: %d, %v", status, err)
			}
		}
		if successor := ledger.waitAsk(t, 2); successor.replaces != first.grant {
			t.Fatal("the successor request did not name the current grant")
		}
		if seen := ledger.counts(stand); seen.replacing != 1 {
			t.Fatalf("two reads after the half-life sent %d successor requests, want one while it runs", seen.replacing)
		}
		sleepUntil(first.expires.Add(300 * time.Millisecond))
		if status, err := session.read(t.Context(), false); status != http.StatusOK || err != nil {
			t.Fatalf("a read after the grant's end did not take a fresh grant: %d, %v", status, err)
		}
		if seen := ledger.counts(stand); seen.fresh != 2 || seen.replacing != 1 || seen.releases != 2 {
			t.Fatalf("after the end: %d fresh and %d successor requests, %d releases; want one fresh request after the hung successor", seen.fresh, seen.replacing, seen.releases)
		}
		session.stopAndWait(t)
		if !strings.Contains(session.diagnostics.String(), "could not renew the pilot grant; keeping the current grant until its deadline") {
			t.Fatalf("the hung successor was not reported: %s", session.diagnostics)
		}
	})
}

// TestGitHubSessionRequestEvidence counts, on three paths of a session whose grants each last
// four seconds, the grant requests and values releases the session sends the broker, the broker's
// GitHub App calls (installation listings and token mints) and the reads that reach
// api.github.com. It logs one REQUEST-EVIDENCE line per path, then holds the counts to the bounds
// of renewal on use: an idle session makes no broker request and no GitHub call after its start; an
// active one, read every eighth of a life across two lives, asks no fresh grant and at most one
// successor per half of a grant's life, as the timer on main does; a session idle across its
// grant's end takes one fresh grant for its next call. The active reads fall midway between the
// eighths of a life, so no read comes at a half-life boundary of the bound.
func TestGitHubSessionRequestEvidence(t *testing.T) {
	t.Parallel()
	const life = 4 * time.Second
	t.Run("idle", func(t *testing.T) {
		t.Parallel()
		stand, ledger, session := startGitHubSessionLedger(t, life, nil)
		first := ledger.released(0)
		start := ledger.counts(stand)
		sleepUntil(first.asked.Add(2 * life))
		end := ledger.counts(stand)
		logGitHubSessionEvidence(t, "idle", life, time.Since(first.asked), start, end, 0)
		after := end.minus(start)
		if after.fresh+after.replacing != 0 || after.releases != 0 || after.mintTotal != 0 || after.upstream != 0 {
			t.Errorf("an idle session made %d broker requests, %d releases and %d broker GitHub calls after its start, want none", after.fresh+after.replacing, after.releases, after.mintTotal)
		}
		if !session.running() {
			t.Fatalf("the idle session exited %d: %s", session.exitCode, session.diagnostics)
		}
		session.stopAndWait(t)
	})
	t.Run("active", func(t *testing.T) {
		t.Parallel()
		stand, ledger, session := startGitHubSessionLedger(t, life, nil)
		first := ledger.released(0)
		start := ledger.counts(stand)
		validator := false
		var last time.Time
		for step := range 16 {
			sleepUntil(first.asked.Add(time.Duration(2*step+1) * life / 16))
			last = time.Now()
			status, err := session.read(t.Context(), validator)
			if err != nil || status != http.StatusOK && status != http.StatusNotModified {
				t.Fatalf("read %d of the active session: %d, %v", step+1, status, err)
			}
			validator = true
		}
		sleepUntil(last.Add(100 * time.Millisecond))
		span := last.Sub(first.asked)
		end := ledger.counts(stand)
		logGitHubSessionEvidence(t, "active", life, span, start, end, 16)
		after := end.minus(start)
		bound := int(span / (life / 2))
		if after.fresh != 0 || after.replacing > bound {
			t.Errorf("an active session read for %s made %d fresh and %d successor requests; want no fresh grant and at most %d successors, one per half of a %s life", span, after.fresh, after.replacing, bound, life)
		}
		session.stopAndWait(t)
	})
	t.Run("idle then call", func(t *testing.T) {
		t.Parallel()
		stand, ledger, session := startGitHubSessionLedger(t, life, nil)
		first := ledger.released(0)
		start := ledger.counts(stand)
		sleepUntil(first.expires.Add(500 * time.Millisecond))
		status, err := session.read(t.Context(), false)
		end := ledger.counts(stand)
		logGitHubSessionEvidence(t, "idle_then_call", life, time.Since(first.asked), start, end, 1)
		if status != http.StatusOK || err != nil {
			t.Fatalf("the call after the grant's end: %d, %v", status, err)
		}
		if after := end.minus(start); after.fresh != 1 || after.replacing != 0 || after.releases != 1 {
			t.Errorf("one call after an idle grant's end made %d fresh and %d successor requests and %d releases after the start; want exactly one fresh grant", after.fresh, after.replacing, after.releases)
		}
		session.stopAndWait(t)
	})
}

// logGitHubSessionEvidence logs the REQUEST-EVIDENCE line of one path: the counts at its end,
// start included, and the broker requests, releases and GitHub calls made after the start.
// github_total is every request that reached a GitHub stand-in (the broker's App calls and the
// session's reads of api.github.com); github_charged leaves out the 304 answers.
func logGitHubSessionEvidence(t *testing.T, path string, life, span time.Duration, start, end githubSessionCounts, reads int) {
	t.Helper()
	after := end.minus(start)
	routes := make([]string, 0, len(end.mint))
	for route, n := range end.mint {
		routes = append(routes, strings.ReplaceAll(route, " ", ":")+":"+fmt.Sprint(n))
	}
	slices.Sort(routes)
	if len(routes) == 0 {
		routes = []string{"none"}
	}
	total := end.mintTotal + end.upstream
	t.Logf("REQUEST-EVIDENCE part=E1 path=%s github_total=%d github_charged=%d grant_life_s=%g span_s=%.1f reads=%d"+
		" broker_requests=%d broker_requests_fresh=%d broker_requests_replaces=%d grant_releases=%d"+
		" mint_total=%d mint_app_listings=%d mint_token_mints=%d mint_routes=%s upstream_requests=%d upstream_304=%d"+
		" after_start_broker_requests=%d after_start_grant_releases=%d after_start_github=%d",
		path, total, total-end.notModified, life.Seconds(), span.Seconds(), reads,
		end.fresh+end.replacing, end.fresh, end.replacing, end.releases,
		end.mintTotal, end.mint["GET /app/installations"], end.tokenMints(), strings.Join(routes, ","), end.upstream, end.notModified,
		after.fresh+after.replacing, after.releases, after.mintTotal+after.upstream)
}

// githubSessionStand is the broker rig of the GitHub session tests and the two stand-ins it
// reaches: mint, the GitHub App API that lists the App's installations and mints their tokens, and
// upstream, api.github.com and the signed-log host behind the broker's Airlock proxy. ca is the
// file of upstream's CA certificate; notModified counts upstream's 304 answers.
type githubSessionStand struct {
	rig         *ciphertest.Rig
	mint        *proxyrulestest.Service
	upstream    *proxyrulestest.Service
	ca          string
	notModified atomic.Int32
}

// newGitHubSessionStand starts a githubSessionStand whose broker serves the PILOT_READ and
// PILOT_WRITE_CONTROL profiles of one App source each. observe, when not nil, sees each broker
// request before the broker handles it.
func newGitHubSessionStand(t *testing.T, observe func(*http.Request)) *githubSessionStand {
	t.Helper()
	return newGitHubSessionStandWithRole(t, observe, "", nil)
}

// newGitHubSessionStandWithRole is newGitHubSessionStand, with the minter stand-in the GitHub App
// minter asks for installations and tokens. With role, a profiles file of a role profile, its
// broker serves that file instead of the pilot's, and githubSessionRoleSource beside the pilot's
// Apps. grantSource, when not nil, wraps the grants the Airlock proxy reads.
func newGitHubSessionStandWithRole(t *testing.T, observe func(*http.Request), role string, grantSource func(*requests.Machine) proxy.GrantSource) *githubSessionStand {
	t.Helper()
	standOptions := proxyrulestest.GitHubOptions{
		Installations:  map[string]int64{"example-org": 7},
		Repositories:   map[string][]string{"example-org": {"example-repo"}},
		Permissions:    map[string]map[string]string{"example-org": {"actions": "read", "metadata": "read", "statuses": "write"}},
		DistinctTokens: true,
	}
	github := proxyrulestest.NewGitHubStand(standOptions)
	mint, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mint.Close)
	mint.AnswerWith(github.Answer)
	upstream, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Hosts: []string{"api.github.com", pilotSignedHost}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(upstream.Close)
	stand := &githubSessionStand{mint: mint, upstream: upstream}
	var firstAuth atomic.Pointer[string]
	upstream.AnswerWith(func(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
		auth := seen.Header.Get("Authorization")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == pilotWritePath:
			if auth == "Bearer "+pilotDirectToken {
				w.WriteHeader(http.StatusCreated)
			} else {
				return github.Answer(w, r, seen)
			}
		case r.Method == http.MethodGet && r.URL.Path == pilotPath && strings.HasPrefix(auth, "Bearer ghs_standin_"):
			firstAuth.CompareAndSwap(nil, &auth)
			if auth == *firstAuth.Load() && r.Header.Get("If-None-Match") == `"pilot-etag"` {
				stand.notModified.Add(1)
				w.WriteHeader(http.StatusNotModified)
				return true
			}
			w.Header().Set("ETag", `"pilot-etag"`)
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"marker":"pilot read"}`)
		case r.Method == http.MethodGet && r.URL.Path == pilotPath+"/actions/jobs/1/logs" && strings.HasPrefix(auth, "Bearer ghs_standin_"):
			w.Header().Set("Location", "https://"+pilotSignedHost+"/fixture/log?signature=fixture")
			w.WriteHeader(http.StatusFound)
		case r.Method == http.MethodGet && r.Host == pilotSignedHost && r.URL.RequestURI() == "/fixture/log?signature=fixture" && auth == "":
			io.WriteString(w, "signed log body")
		default:
			http.Error(w, "the stand refused the request", http.StatusForbidden)
		}
		return true
	})
	stand.ca, _, err = upstream.Authority().WriteFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const source = "PILOT_APP"
	const controlSource = "PILOT_CONTROL_APP"
	profiles := policytest.KindsFileOf(`[{"name":"github","hosts":["api.github.com"],"ways":["mint"]}]`,
		`{"name":"PILOT_READ","source":"`+source+`","github":{"value":"token","accounts":["example-org"],"repositories":["`+pilotRepo+`"],"permissions":{"actions":"read","metadata":"read"}},"allow":[{"method":"GET","pathPrefix":"`+pilotPath+`"},{"method":"HEAD","pathPrefix":"`+pilotPath+`"}]}`,
		`{"name":"PILOT_WRITE_CONTROL","source":"`+controlSource+`","github":{"value":"token","accounts":["example-org"],"repositories":["`+pilotRepo+`"],"permissions":{"statuses":"write","metadata":"read"}},"allow":[{"method":"POST","pathPrefix":"`+pilotWritePath+`"}]}`)
	if role != "" {
		profiles = role
	}
	var observers []ciphertest.Option
	if observe != nil {
		observers = append(observers, ciphertest.WithObserver(observe))
	}
	if role != "" {
		observers = append(observers, ciphertest.WithPolicyServices("legion-daemon"))
	}
	app := secrets.GitHubApp{Base: mint.URL()}
	installations := secrets.GitHubInstallations{}
	stand.rig = ciphertest.NewRig(t, append(observers, ciphertest.WithProfiles(profiles), ciphertest.WithMinters(map[string]requests.TypeMinter{
		policy.TypeGitHubApp:           {Mint: app.Mint, Metadata: app.Metadata},
		policy.TypeGitHubInstallations: {Mint: installations.Mint, Metadata: installations.Metadata},
	}), ciphertest.WithAirlock(func(machine *requests.Machine) {
		if role != "" {
			machine.ServicesByAccount = map[string]string{ciphertest.WorkerAccount: "legion-daemon"}
		}
		authority, err := proxyrulestest.NewAuthority("test broker CA")
		if err != nil {
			t.Fatal(err)
		}
		cert, key, err := authority.WriteFiles(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		ca, err := proxy.NewAuthority(cert, key, proxy.AuthorityOptions{})
		if err != nil {
			t.Fatal(err)
		}
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		machine.AirlockProxyURL, machine.ProxyRoots = "http://"+listener.Addr().String(), ca.ReleaseRoots
		var source proxy.GrantSource = machine
		if grantSource != nil {
			source = grantSource(machine)
		}
		server := proxy.New(proxy.Options{Grants: source, CA: ca, UpstreamRoots: upstream.Authority().Pool(),
			Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
				if host != "api.github.com" && host != pilotSignedHost {
					return nil, &net.DNSError{Err: "not in the test stand", Name: host}
				}
				return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
			},
			Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, upstream.Addr())
			},
		})
		go func() { _ = server.Serve(listener) }()
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = server.Shutdown(ctx)
		})
	}))...)
	owner := stand.rig.Operator
	if role != "" {
		owner = policy.OwnerShared
	}
	for _, name := range []string{source, controlSource} {
		app := policytest.Narrowed(policytest.Proxied(policytest.TypeSecret(name, owner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)), "github"))
		app.Tags[policy.TagGitHubOwners] = "example-org"
		stand.rig.Secrets.Put(app)
		if status, body := stand.rig.Reread(t, name); status != http.StatusOK {
			t.Fatalf("read test profile source: %d %s", status, body)
		}
	}
	if role != "" {
		stored, err := json.Marshal(map[string]any{"shapeVersion": 1, "app_id": githubSessionRoleAppID, "installations": map[string]any{"example-org": map[string]any{
			"installation_id": 7, "token": "ghs_standin_stored_role_token", "expires_at": time.Now().Add(50 * time.Minute).UTC().Format(time.RFC3339),
			"permissions": map[string]string{"actions": "read", "metadata": "read"}, "repository_selection": "all",
		}}})
		if err != nil {
			t.Fatal(err)
		}
		installs := policytest.Narrowed(policytest.Proxied(policytest.TypeSecret(githubSessionRoleSource, owner, policy.TierAgent, policy.TypeGitHubInstallations, string(stored)), "github"))
		installs.Tags[policy.TagGitHubOwners] = "example-org"
		stand.rig.Secrets.Put(installs)
		if status, body := stand.rig.Reread(t, githubSessionRoleSource); status != http.StatusOK {
			t.Fatalf("read the role profile's installations source: %d %s", status, body)
		}
	}
	return stand
}

// githubSessionLedger is the broker observer of a renewal test. It records each grant request a
// session sends, with the grant it replaces, and each grant values release, whose grant it ends
// life after the release. hold, when not nil, runs on each grant request before the broker
// handles it.
type githubSessionLedger struct {
	t    *testing.T
	life time.Duration
	hold func(r *http.Request, replaces string)
	rig  atomic.Pointer[ciphertest.Rig]

	mu       sync.Mutex
	asks     []githubSessionAsk
	releases []githubSessionReleased
}

// githubSessionAsk is one grant request the broker received: when, and the grant it replaces (""
// for a fresh grant).
type githubSessionAsk struct {
	at       time.Time
	replaces string
}

// githubSessionReleased is one grant values release: the grant, when the request for it reached
// the broker, and the end the ledger gave it.
type githubSessionReleased struct {
	grant   string
	asked   time.Time
	expires time.Time
}

// pastHalfLife is five eighths of the way from the broker's receipt of the request for the grant
// to the grant's end. The session took its clock reading for the grant before the broker received
// the request, so the session's half-life of the grant has passed by then.
func (g githubSessionReleased) pastHalfLife() time.Time {
	return g.asked.Add(g.expires.Sub(g.asked) * 5 / 8)
}

// beforeHalfLife is three eighths of the way from the broker's receipt of the request for the
// grant to the grant's end: before the session's half-life of the grant unless the request took a
// quarter of the grant's life to reach the broker.
func (g githubSessionReleased) beforeHalfLife() time.Time {
	return g.asked.Add(g.expires.Sub(g.asked) * 3 / 8)
}

// startGitHubSessionLedger starts a broker whose releases end each grant life after the release,
// with a ledger as its observer, and a session against it that is ready and holds one grant.
func startGitHubSessionLedger(t *testing.T, life time.Duration, hold func(*http.Request, string)) (*githubSessionStand, *githubSessionLedger, *githubSessionProcess) {
	t.Helper()
	ledger := &githubSessionLedger{t: t, life: life, hold: hold}
	stand := newGitHubSessionStand(t, ledger.observe)
	ledger.rig.Store(stand.rig)
	session := startRenewingGitHubSession(t, stand)
	if seen := ledger.counts(stand); seen.fresh != 1 || seen.replacing != 0 || seen.releases != 1 {
		t.Fatalf("the session signalled readiness after %d fresh requests, %d successor requests and %d releases, want one request and its release", seen.fresh, seen.replacing, seen.releases)
	}
	return stand, ledger, session
}

// observe records each grant request, then runs hold on it, and shortens each grant at its values
// release.
func (l *githubSessionLedger) observe(r *http.Request) {
	if r.Method != http.MethodPost {
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, "/v1/grants/"); ok {
		if grant, ok := strings.CutSuffix(rest, "/values"); ok {
			l.shorten(r.Context(), grant)
		}
		return
	}
	if r.URL.Path != "/v1/requests" {
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		l.t.Error(err)
	}
	r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(body))
	var ask struct {
		Replaces string `json:"replaces"`
	}
	if err := json.Unmarshal(body, &ask); err != nil {
		l.t.Error(err)
	}
	l.mu.Lock()
	l.asks = append(l.asks, githubSessionAsk{at: time.Now(), replaces: ask.Replaces})
	l.mu.Unlock()
	if l.hold != nil {
		l.hold(r, ask.Replaces)
	}
}

// shorten ends grant life from now in the broker's store, before the broker reads the grant for
// its values release, and records the release.
func (l *githubSessionLedger) shorten(ctx context.Context, grant string) {
	var held *time.Time
	var expires time.Time
	if err := l.rig.Load().Store.Pool.QueryRow(ctx,
		`with held as (select expires_at from grants where id = $1)
		update grants set expires_at = now() + make_interval(secs => $2) where id = $1
		returning (select expires_at from held), expires_at`, grant, l.life.Seconds()).Scan(&held, &expires); err != nil {
		l.t.Errorf("shorten the session's grant: %v", err)
		return
	}
	if held == nil {
		l.t.Error("the broker gave the session's grant no end")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var asked time.Time
	if n := len(l.asks); n > 0 {
		asked = l.asks[n-1].at
	}
	l.releases = append(l.releases, githubSessionReleased{grant: grant, asked: asked, expires: expires})
}

// released answers the ledger's release n, counting from 0, and fails the test where it has none.
func (l *githubSessionLedger) released(n int) githubSessionReleased {
	l.mu.Lock()
	defer l.mu.Unlock()
	if n >= len(l.releases) {
		l.t.Fatalf("the ledger holds %d releases, not release %d", len(l.releases), n+1)
	}
	return l.releases[n]
}

// waitAsk waits up to 3 s for the ledger's nth grant request and answers it.
func (l *githubSessionLedger) waitAsk(t *testing.T, n int) githubSessionAsk {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		l.mu.Lock()
		if len(l.asks) >= n {
			ask := l.asks[n-1]
			l.mu.Unlock()
			return ask
		}
		l.mu.Unlock()
		if time.Now().After(deadline) {
			t.Fatalf("the broker received no grant request %d within 3 s", n)
		}
	}
}

// waitReleases waits up to 3 s for the ledger to hold n grant values releases.
func (l *githubSessionLedger) waitReleases(t *testing.T, n int) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		l.mu.Lock()
		held := len(l.releases)
		l.mu.Unlock()
		if held >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the broker released %d grants within 3 s, want %d", held, n)
		}
	}
}

// githubSessionCounts is what a ledger and its stand-ins had seen at one moment: grant requests
// with no replaced grant (fresh) and with one (replacing), grant values releases, the mint
// stand-in's requests by "METHOD path", and the reads of api.github.com and its 304 answers.
type githubSessionCounts struct {
	fresh, replacing, releases int
	mint                       map[string]int
	mintTotal                  int
	upstream, notModified      int
}

// counts answers what the ledger and stand's stand-ins have seen so far.
func (l *githubSessionLedger) counts(stand *githubSessionStand) githubSessionCounts {
	l.mu.Lock()
	defer l.mu.Unlock()
	seen := githubSessionCounts{releases: len(l.releases), mint: make(map[string]int)}
	for _, ask := range l.asks {
		if ask.replaces == "" {
			seen.fresh++
		} else {
			seen.replacing++
		}
	}
	for _, call := range stand.mint.Requests() {
		seen.mint[call.Method+" "+call.Path]++
		seen.mintTotal++
	}
	seen.upstream = len(githubSessionReads(stand.upstream))
	seen.notModified = int(stand.notModified.Load())
	return seen
}

// minus answers the counts c adds to earlier, without the mint requests by route.
func (c githubSessionCounts) minus(earlier githubSessionCounts) githubSessionCounts {
	return githubSessionCounts{
		fresh: c.fresh - earlier.fresh, replacing: c.replacing - earlier.replacing, releases: c.releases - earlier.releases,
		mintTotal: c.mintTotal - earlier.mintTotal, upstream: c.upstream - earlier.upstream, notModified: c.notModified - earlier.notModified,
	}
}

// tokenMints is the number of installation token mints among the mint requests.
func (c githubSessionCounts) tokenMints() int {
	n := 0
	for route, calls := range c.mint {
		if strings.HasPrefix(route, "POST ") && strings.HasSuffix(route, "/access_tokens") {
			n += calls
		}
	}
	return n
}

// githubSessionReads is the requests upstream received for api.github.com.
func githubSessionReads(upstream *proxyrulestest.Service) []proxyrulestest.Request {
	var reads []proxyrulestest.Request
	for _, seen := range upstream.Requests() {
		if seen.Host == "api.github.com" {
			reads = append(reads, seen)
		}
	}
	return reads
}

// githubSessionProcess is one running `agent-secrets github-session` of a test: the client of its
// socket, the sentinel its CLI configuration holds, the signer of its session, and, once done is
// closed, when it exited and with what code.
type githubSessionProcess struct {
	stop        *os.File
	diagnostics *bytes.Buffer
	client      *http.Client
	sentinel    string
	signer      *fileSigner
	done        chan struct{}
	exitAt      time.Time
	exitCode    int
}

// startRenewingGitHubSession starts a session against stand's broker under a new enrollment and
// waits for its readiness.
func startRenewingGitHubSession(t *testing.T, stand *githubSessionStand) *githubSessionProcess {
	t.Helper()
	id, key := stand.rig.NewSession(t, stand.rig.Operator)
	dir := githubSessionTestDir(t)
	cmd, ready, stop, diagnostics := startGitHubSession(t, stand.rig.URL, writeKeyDir(t, key, id), dir, pilotReadProfile, "SSL_CERT_FILE="+stand.ca)
	if line, err := io.ReadAll(ready); err != nil || string(line) != "ready\n" {
		_ = cmd.Wait()
		t.Fatalf("not ready: %q, %v: %s", line, err, diagnostics)
	}
	hosts, err := os.ReadFile(filepath.Join(dir, "hosts.yml"))
	if err != nil {
		t.Fatal(err)
	}
	_, sentinel, ok := strings.Cut(string(hosts), "oauth_token: ")
	if !ok {
		t.Fatal("the CLI config has no sentinel")
	}
	session := &githubSessionProcess{stop: stop, diagnostics: diagnostics, client: socketGitHubSessionClient(dir),
		sentinel: strings.TrimSpace(sentinel), signer: &fileSigner{key: key, enrollmentID: id}, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		session.exitAt, session.exitCode = time.Now(), cmd.ProcessState.ExitCode()
		close(session.done)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-session.done
	})
	return session
}

// read sends one GitHub CLI read of the pilot repository through the session's socket, with the
// stand's ETag as its validator when validator is true, and answers the status.
func (s *githubSessionProcess) read(ctx context.Context, validator bool) (int, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://api.github.com"+pilotPath, nil)
	if err != nil {
		return 0, err
	}
	r.Header.Set("Authorization", "token "+s.sentinel)
	if validator {
		r.Header.Set("If-None-Match", `"pilot-etag"`)
	}
	got, err := s.client.Do(r)
	if err != nil {
		return 0, err
	}
	_, _ = io.Copy(io.Discard, got.Body)
	got.Body.Close()
	return got.StatusCode, nil
}

// running reports whether the session has not exited.
func (s *githubSessionProcess) running() bool {
	select {
	case <-s.done:
		return false
	default:
		return true
	}
}

// stopAndWait closes the session's stdin, as its launcher does, and requires it to exit 0
// within 5 s.
func (s *githubSessionProcess) stopAndWait(t *testing.T) {
	t.Helper()
	if err := s.stop.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the session did not stop within 5 s of its stdin closing")
	}
	if s.exitCode != 0 {
		t.Fatalf("session exit=%d, want 0: %s", s.exitCode, s.diagnostics)
	}
}

// sleepUntil returns at time at, or at once when at has passed.
func sleepUntil(at time.Time) {
	if wait := time.Until(at); wait > 0 {
		time.Sleep(wait)
	}
}
