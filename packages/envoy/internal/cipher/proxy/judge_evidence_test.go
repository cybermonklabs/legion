package proxy

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/testwait"
)

const evidenceIncarnation = "12345678-1234-4234-8234-123456789abc"

// The policy and grant have different revisions: a call must record both, not replace the
// decision revision with the policy that happens to serve its connection.
func evidencePolicy(t *testing.T, rules proxyrules.Rules) *policy.Set {
	t.Helper()
	source := policytest.Secret("EVIDENCE_SOURCE", "owner@example.com", policy.TierHuman, "fixture-value")
	if rules.Names[0].Way == proxyrules.WayExchange {
		source = policytest.TypeSecret("EVIDENCE_SOURCE", "owner@example.com", policy.TierHuman, policy.TypeAzureLogin, policytest.TypeValue(policy.TypeAzureLogin))
	}
	source.Tags[policy.TagProxy] = rules.Kinds[0].Name
	source.Tags[policy.TagProxyNarrowed] = "true"
	kinds, err := json.Marshal(rules.Kinds)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := json.Marshal(struct {
		Name   string             `json:"name"`
		Source string             `json:"source"`
		Allow  []proxyrules.Allow `json:"allow,omitempty"`
	}{rules.Names[0].Name, "EVIDENCE_SOURCE", rules.Names[0].Allow})
	if err != nil {
		t.Fatal(err)
	}
	set := policytest.ProfiledCurrent(t, memory.New(source), policytest.KindsFileOf(string(kinds), string(profile))).Get()
	if _, served := set.Secrets[rules.Names[0].Name]; !served {
		t.Fatalf("the evidence policy does not serve %s", rules.Names[0].Name)
	}
	set.Head = policyrev.Head{Revision: 42, SnapshotDigest: "sha256:" + strings.Repeat("a", 64),
		ProfileGeneration: 3, ProfileFileDigest: strings.Repeat("b", 64), ConfigurationDigest: "sha256:" + strings.Repeat("c", 64), DescriptorVersion: 1}
	return set
}

func evidenceGrant(r *rig, password string, target *proxyrules.Target, judged bool) {
	conn, err := r.grants.AirlockConnection(context.Background(), password)
	if err != nil {
		r.t.Fatal(err)
	}
	conn.Judged, conn.GrantRevision = judged, "37"
	for name, entry := range conn.Names {
		if target != nil {
			entry.TargetKind, entry.TargetResources = target.Kind, audit.TargetResourcesOf(target.Resources)
		}
		conn.Names[name] = entry
	}
	r.grants.setConnection(password, conn)
}

func newEvidenceRig(t *testing.T, kind, host string, allow []proxyrules.Allow, target *proxyrules.Target, options Options) (*rig, *policy.Set) {
	t.Helper()
	rules := proxyrules.Rules{Kinds: []proxyrules.Kind{swapKind(kind, []string{host}, "Authorization")},
		Names: []proxyrules.Binding{{Name: workerName, Kind: kind, Way: proxyrules.WaySwap, Allow: allow}}}
	set := evidencePolicy(t, rules)
	options.Incarnation, options.Policy = evidenceIncarnation, func() *policy.Set { return set }
	// The process marks run on the clock the row hands the rig, so a row that moves it moves
	// them (TestTheSequenceHasNoGap); a row that hands none has them on the real clock.
	options.evidenceClock = options.Clock
	r := newServedRig(t, []string{host}, set.ProxyRules(), options)
	evidenceGrant(r, workerPlaceholder, target, true)
	r.grants.setValues(testGrantID, map[string]requests.AirlockSecret{workerName: {
		Slots: map[string]string{requests.SlotValue: workerValue}, Target: target,
	}})
	return r, set
}

func evidenceOf(t *testing.T, line logLine) audit.CallEvidence {
	t.Helper()
	member, ok := line.fields["judge_evidence"]
	if !ok {
		t.Fatalf("%s has no judge_evidence: %+v", line.message, line.fields)
	}
	raw, err := json.Marshal(member)
	if err != nil {
		t.Fatal(err)
	}
	var evidence audit.CallEvidence
	if err := json.Unmarshal(raw, &evidence); err != nil {
		t.Fatal(err)
	}
	return evidence
}

func TestAJudgedCallRecordHoldsServerFacts(t *testing.T) {
	const api = "api.github.com"
	target := &proxyrules.Target{Kind: proxyrules.TargetGitHubRepository, Resources: []string{"O/Z", "O/A", "o/a"}}
	allow := []proxyrules.Allow{{Method: "POST", Host: "API.GitHub.com", PathPrefix: "/repos"},
		{Method: "POST", Host: "API.GitHub.com", PathPrefix: "/repos/o/a"}}
	for _, row := range []struct {
		name, path, method, resolved, route, code, forwarded string
		outcome                                              audit.CallOutcome
		status, upstream                                     int
		noAllow, noJudge                                     bool
		failure                                              string
	}{
		{name: "forwarded and longest allow", path: "/repos/o/a/statuses/1", method: "POST", resolved: "o/a", route: "api.github.com/repos/{}/{}", forwarded: "true", outcome: audit.OutcomeForwarded, status: 200, upstream: 200},
		{name: "refusal line ignores caller classification", path: "/repos/o/b/statuses/1", method: "POST", resolved: "o/b", route: "api.github.com/repos/{}/{}", code: codeTargetMismatch, forwarded: "false", outcome: audit.OutcomeRefused, status: 403},
		{name: "no allow row", path: "/repos/o/a/statuses/1", method: "DELETE", resolved: "o/a", route: "api.github.com/repos/{}/{}", code: codeNotAllowed, forwarded: "false", outcome: audit.OutcomeRefused, status: 403, noAllow: true},
		{name: "path names no resource", path: "/graphql", method: "POST", code: codeTargetNoResource, forwarded: "false", outcome: audit.OutcomeRefused, status: 403},
		{name: "unconfined route", path: "/repos/o/a/forks", method: "POST", resolved: "o/a", code: codeRouteNotConfined, forwarded: "false", outcome: audit.OutcomeRefused, status: 403},
		{name: "method outside closed list", path: "/repos/o/a", method: "PROPFIND", resolved: "o/a", code: codeRouteNotConfined, forwarded: "false", outcome: audit.OutcomeRefused, status: 403},
		{name: "failed dial", path: "/repos/o/a/statuses/1", method: "POST", resolved: "o/a", route: "api.github.com/repos/{}/{}", code: codeUpstream, forwarded: "false", outcome: audit.OutcomeFailed, status: 502, failure: "dial"},
		{name: "failed TLS handshake", path: "/repos/o/a/statuses/1", method: "POST", resolved: "o/a", route: "api.github.com/repos/{}/{}", code: codeUpstream, forwarded: "false", outcome: audit.OutcomeFailed, status: 502, failure: "tls"},
		{name: "no judge decided a name", path: "/repos/o/a/statuses/1", method: "POST", forwarded: "true", status: 200, noJudge: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			rows := allow
			if row.path == "/graphql" || row.method == "PROPFIND" {
				rows = []proxyrules.Allow{{Method: row.method, PathPrefix: "/"}}
			}
			r, set := newEvidenceRig(t, "github", api, rows, target, Options{})
			if row.noJudge {
				evidenceGrant(r, workerPlaceholder, nil, false)
			}
			switch row.failure {
			case "dial":
				r.proxy.dial = func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("fixture dial failed") }
			case "tls":
				r.proxy.upstream.TLSClientConfig.RootCAs = x509.NewCertPool()
			}
			response, _ := r.do(r.client(workerPlaceholder), row.method, "https://"+api+row.path+"?class=caller&resource=o/evil", `{"target":"o/evil","outcome":"answered","code":"CALLER"}`,
				"Authorization", "Bearer "+workerPlaceholder, "X-Route-Class", "caller", "Cipher-Proxy-Code", "CALLER", "Cipher-Proxy-Forwarded", "unknown")
			if response.StatusCode != row.status || response.Header.Get(forwardedHeader) != row.forwarded {
				t.Fatalf("answer = %d %s; want %d %s", response.StatusCode, response.Header.Get(forwardedHeader), row.status, row.forwarded)
			}
			message := callMessage
			if answer.Refused(row.status, row.code) {
				message = answer.RefusalMessage
			}
			line := r.logs.linesAtLeast(t, message, 1)[0]
			if row.noJudge {
				if _, exists := line.fields["judge_evidence"]; exists {
					t.Fatal("an unjudged grant has judge_evidence")
				}
				return
			}
			e := evidenceOf(t, line)
			head := policy.NewHeadIdentity(set.Head)
			wantPolicy := audit.PolicyIdentity{Revision: head.Revision, SnapshotDigest: head.SnapshotDigest, ProfileGeneration: head.ProfileGeneration,
				ProfileFileDigest: head.ProfileFileDigest, ConfigurationDigest: head.ConfigurationDigest, DescriptorVersion: head.DescriptorVersion}
			if e.Version != audit.EvidenceVersion || e.Incarnation != evidenceIncarnation || e.Seq != 1 || e.GrantID != testGrantID || e.Name != workerName ||
				e.Fingerprint != set.Secrets[workerName].ProfileDigest || e.Policy != wantPolicy || e.GrantRevision != "37" || e.Host != api ||
				e.TargetKind != target.Kind || !reflect.DeepEqual(e.TargetResources, audit.TargetResources{"o/a", "o/z"}) || e.ResolvedResource != row.resolved ||
				e.ConfinedRoute != row.route || e.Outcome != row.outcome || e.Code != row.code || e.Status != row.status || e.UpstreamStatus != row.upstream {
				t.Errorf("server evidence = %+v; want resource %q, route %q, outcome %s, code %s, status %d, upstream %d, policy %+v", e, row.resolved, row.route, row.outcome, row.code, row.status, row.upstream, wantPolicy)
			}
			method := audit.CallMethod(row.method)
			if row.method == "PROPFIND" {
				method = audit.MethodOther
			}
			if e.Method != method {
				t.Errorf("method = %s; want %s", e.Method, method)
			}
			var wantAllow *audit.AllowRow
			if !row.noAllow {
				selected := rows[0]
				if strings.HasPrefix(row.path, "/repos/o/a") && len(rows) > 1 {
					selected = rows[1]
				}
				wantAllow = &audit.AllowRow{Method: selected.Method, Host: selected.Host, PathPrefix: selected.PathPrefix}
			}
			if !reflect.DeepEqual(e.Allow, wantAllow) {
				t.Errorf("allow = %+v; want server row %+v", e.Allow, wantAllow)
			}
		})
	}

	t.Run("early refusal retains the proved grant facts", func(t *testing.T) {
		r, _ := newEvidenceRig(t, "github", api, allow, target, Options{})
		client := r.client(workerPlaceholder)
		r.do(client, "POST", "https://"+api+"/repos/o/a/statuses/1", "{}")
		r.logs.callsAtLeast(t, 1)
		r.grants.refuseConnection(workerPlaceholder, requests.ErrGrantNotLive)
		response, _ := r.do(client, "POST", "https://"+api+"/repos/o/a/statuses/1?class=caller", `{"target":"o/evil"}`, "X-Route-Class", "caller")
		e := evidenceOf(t, r.logs.linesAtLeast(t, answer.RefusalMessage, 1)[0])
		if response.StatusCode != 407 || e.Seq != 2 || e.Name != workerName || e.GrantRevision != "37" ||
			e.ResolvedResource != "o/a" || e.Allow == nil || e.Allow.PathPrefix != "/repos/o/a" || e.Outcome != audit.OutcomeRefused || e.Code != codeGrantNotLive {
			t.Fatalf("early refusal = %d %+v", response.StatusCode, e)
		}
		outer, _, _ := r.connectRaw(api+":443", basic(workerPlaceholder))
		if outer.StatusCode != 407 {
			t.Fatalf("outer refusal = %d", outer.StatusCode)
		}
		if _, exists := r.logs.linesAtLeast(t, answer.RefusalMessage, 2)[1].fields["judge_evidence"]; exists {
			t.Fatal("a CONNECT refusal was recorded as a bound call")
		}
	})

	t.Run("path names two resources", func(t *testing.T) {
		target := &proxyrules.Target{Kind: proxyrules.TargetGoogleProject, Resources: []string{"project-one"}}
		r, _ := newEvidenceRig(t, "google", "compute.googleapis.com", []proxyrules.Allow{{Method: "GET", PathPrefix: "/compute"}}, target, Options{})
		response, _ := r.get(r.client(workerPlaceholder), "https://compute.googleapis.com/compute/v1/projects/project-one/projects/project-two?class=caller", "X-Route-Class", "caller")
		e := evidenceOf(t, r.logs.linesAtLeast(t, answer.RefusalMessage, 1)[0])
		if response.StatusCode != 403 || e.ResolvedResource != "" || e.ConfinedRoute != "" || e.Outcome != audit.OutcomeRefused || e.Code != codeTargetMismatch {
			t.Fatalf("two-resource call = %d %+v", response.StatusCode, e)
		}
	})

	t.Run("cut after the request reached the transport", func(t *testing.T) {
		r, _ := newEvidenceRig(t, "github", api, allow, target, Options{Clock: fakeClock()})
		r.answerWith(func(_ http.ResponseWriter, request *http.Request, _ proxyrulestest.Request) bool {
			<-request.Context().Done()
			return true
		})
		done := r.callInBackground(r.client(workerPlaceholder), "POST", "https://"+api+"/repos/o/a/statuses/1?class=caller", `{"target":"o/evil"}`, "X-Route-Class", "caller")
		r.awaitSent(t, "the judged call to reach the service")
		r.grants.refuseConnection(workerPlaceholder, requests.ErrGrantNotLive)
		r.watchTick(t)
		got := testwait.Receive(t, "the cut call's answer", done)
		if got.err != nil {
			t.Fatal(got.err)
		}
		e := evidenceOf(t, r.logs.linesAtLeast(t, answer.RefusalMessage, 1)[0])
		if got.answer.Header.Get(forwardedHeader) != "unknown" || e.Outcome != audit.OutcomeUnknown || e.Code != codeGrantNotLive || e.Status != 407 || e.ResolvedResource != "o/a" || e.Allow == nil || e.Allow.PathPrefix != "/repos/o/a" {
			t.Fatalf("cut answer %v; evidence %+v", got.answer.Header, e)
		}
	})

	t.Run("Azure token exchange is answered under a no-target probe", func(t *testing.T) {
		rules := azureRules()
		rules.Names[0].Name = "AIRLOCK_JUDGE_PROBE"
		rules.Names[0].Allow = []proxyrules.Allow{{Method: "POST", PathPrefix: "/" + azureTenantID}}
		set := evidencePolicy(t, rules)
		r, _ := newAzureRuledRig(t, rules, Options{Incarnation: evidenceIncarnation, Policy: func() *policy.Set { return set }})
		conn, _ := r.grants.AirlockConnection(t.Context(), azureFederatedPlaceholder)
		conn.Names = map[string]requests.AirlockGrantName{"AIRLOCK_JUDGE_PROBE": conn.Names[azureName]}
		r.grants.setConnection(azureFederatedPlaceholder, conn)
		r.grants.mu.Lock()
		value := r.grants.values[testGrantID][azureName]
		r.grants.mu.Unlock()
		r.grants.setValues(testGrantID, map[string]requests.AirlockSecret{"AIRLOCK_JUDGE_PROBE": value})
		evidenceGrant(r, azureFederatedPlaceholder, nil, true)
		form := tokenForm(azureFederatedPlaceholder)
		form.Set("target", "o/evil")
		response, _ := r.do(r.client(azureFederatedPlaceholder), "POST", "https://"+boundHost+azureTokenPath+"?class=caller", form.Encode(), "Content-Type", "application/x-www-form-urlencoded", "X-Route-Class", "caller")
		e := evidenceOf(t, r.logs.callsAtLeast(t, 1)[0])
		if response.StatusCode != 200 || response.Header.Get(forwardedHeader) != "" || e.Outcome != audit.OutcomeAnswered || e.Status != 200 || e.UpstreamStatus != 200 || e.Code != "" || e.TargetKind != "" || len(e.TargetResources) != 0 || e.ResolvedResource != "" || e.ConfinedRoute != "" || e.Allow == nil || e.Allow.PathPrefix != "/"+azureTenantID {
			t.Fatalf("own answer = %d %v; evidence %+v", response.StatusCode, response.Header, e)
		}
	})
}

func TestTheSequenceHasNoGap(t *testing.T) {
	clk := fakeClock()
	target := &proxyrules.Target{Kind: proxyrules.TargetGitHubRepository, Resources: []string{"o/a"}}
	r, _ := newEvidenceRig(t, "github", "api.github.com", []proxyrules.Allow{{Method: "POST", PathPrefix: "/repos"}}, target, Options{Clock: clk})
	start := r.logs.linesAtLeast(t, audit.EvidenceStartMessage, 1)
	assertProcessEvidence(t, start, 0)
	for tick := 1; tick <= 2; tick++ {
		at := clk.Now().Add(time.Minute)
		clk.AwaitArmedAt(t, "the next evidence mark", at)
		clk.Advance(time.Minute)
		assertProcessEvidence(t, r.logs.linesAtLeast(t, audit.EvidenceMarkMessage, tick), 0)
	}
	var workers sync.WaitGroup
	for worker := range 8 {
		workers.Go(func() {
			client := r.client(workerPlaceholder)
			for n := worker; n < 100; n += 8 {
				resource, status := "a", 200
				if n%3 == 0 {
					resource, status = "b", 403
				}
				response, err := client.Do(mustEvidenceRequest(t, fmt.Sprintf("https://api.github.com/repos/o/%s/statuses/1", resource)))
				if err != nil {
					t.Error(err)
					return
				}
				bodyOf(t, response)
				if response.StatusCode != status {
					t.Errorf("call %d answered %d; want %d", n, response.StatusCode, status)
				}
			}
		})
	}
	workers.Wait()
	r.logs.callsAtLeast(t, 66)
	r.logs.linesAtLeast(t, answer.RefusalMessage, 34)
	seen := map[int64]int{}
	for _, message := range []string{callMessage, answer.RefusalMessage} {
		for _, line := range r.logs.lines(message) {
			seen[evidenceOf(t, line).Seq]++
		}
	}
	for seq := int64(1); seq <= 100; seq++ {
		if seen[seq] != 1 {
			t.Errorf("seq %d occurs %d times; want once", seq, seen[seq])
		}
	}
	if len(seen) != 100 {
		t.Errorf("sequence has %d distinct values; want 100", len(seen))
	}
	at := clk.Now().Add(time.Minute)
	clk.AwaitArmedAt(t, "the evidence mark after the calls", at)
	clk.Advance(time.Minute)
	marks := r.logs.linesAtLeast(t, audit.EvidenceMarkMessage, 3)
	assertProcessEvidence(t, marks[2:], 100)
	if err := r.proxy.Shutdown(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	assertProcessEvidence(t, r.logs.linesAtLeast(t, audit.EvidenceStopMessage, 1), 100)
	clk.Advance(2 * time.Minute)
	if marks := r.logs.lines(audit.EvidenceMarkMessage); len(marks) != 3 {
		t.Errorf("stopped process wrote %d marks; want 3", len(marks))
	}
}

func mustEvidenceRequest(t *testing.T, target string) *http.Request {
	t.Helper()
	r, err := newRequest(testwait.Context(t), "POST", target, "{}", "Authorization", "Bearer "+workerPlaceholder)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func assertProcessEvidence(t *testing.T, lines []logLine, seq int64) {
	t.Helper()
	for _, line := range lines {
		raw, err := json.Marshal(line.fields["judge_evidence"])
		if err != nil {
			t.Fatal(err)
		}
		var got audit.ProcessEvidence
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		want := audit.ProcessEvidence{Version: audit.EvidenceVersion, Incarnation: evidenceIncarnation, Seq: seq}
		if got != want {
			t.Errorf("%s = %+v; want %+v", line.message, got, want)
		}
	}
}
