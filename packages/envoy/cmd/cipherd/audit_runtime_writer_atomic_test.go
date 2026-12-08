//go:build multiprocess

package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

const writerBoundHost = "api.writer.test"
const writerCallMessage = "airlock proxy: a call to a bound host"

type writerAirlockRig struct {
	*writerRig
	mint     *proxyrulestest.Service
	upstream *proxyrulestest.Service
	certFile string
}

// airlockRig is a writer rig whose broker runs the airlock beside a GitHub minter and the bound
// upstream, with extra's settings beside the airlock's in the same boot: a setting changes the
// configuration the profiles file's generation is committed with, so it is given here rather than
// in a later boot of the same generation.
func (w *writerRun) airlockRig(t *testing.T, extra ...string) *writerAirlockRig {
	r := w.rig(t)
	mint := startPlainService(t, proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{Installations: map[string]int64{"acme-org": 7}, DistinctTokens: true}).Answer)
	authority, err := proxyrulestest.NewAuthority("writer upstream")
	if err != nil {
		t.Fatal(err)
	}
	upstream, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Hosts: []string{writerBoundHost}, Authority: authority})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(upstream.Close)
	upstream.AnswerWith(func(w http.ResponseWriter, r *http.Request, _ proxyrulestest.Request) bool {
		if r.Header.Get("If-None-Match") == `"writer-version"` {
			w.WriteHeader(304)
			return true
		}
		w.Header().Set("ETag", `"writer-version"`)
		w.Header().Set("Cache-Control", "private, max-age=0")
		_, _ = io.WriteString(w, "writer upstream response")
		return true
	})
	var body struct {
		Secrets []map[string]any `json:"secrets"`
	}
	data, err := os.ReadFile(r.secrets)
	if err != nil {
		t.Fatal(err)
	}
	writerDecode(t, data, &body)
	for _, proxied := range []bool{false, true} {
		name := "writer-app"
		tags := map[string]string{"owner": writerService, "tier": "agent", policy.TagType: policy.TypeGitHubApp, policy.TagGitHubOwners: "acme-org"}
		if proxied {
			name += "-proxy"
			tags[policy.TagProxy] = "github"
		}
		body.Secrets = append(body.Secrets, map[string]any{"name": testSecretsPrefix + name, "tags": tags, "value": policytest.TypeValue(policy.TypeGitHubApp)})
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	writeWhole(t, r.secrets, string(encoded))
	// Generation 1: the rig's first boot committed the policy head with no profiles file, at
	// generation 0, and a file of another configuration takes a greater one
	// (store.CommitPolicyRevision), where the release reads one (profilesAt).
	profiles := r.profilesAt(1, `{"kinds":[{"name":"github","hosts":["`+writerBoundHost+`"],"headers":["authorization"],"ways":["mint"],"allow":[{"method":"GET","pathPrefix":"/repos/"}]}],"profiles":[
		{"name":"WRITER_MINT","source":"WRITER_APP","github":{"accounts":["acme-org"],"permissions":{"contents":"read","metadata":"read"},"value":"token"}},
		{"name":"WRITER_PROXY","source":"WRITER_APP_PROXY","github":{"accounts":["acme-org"],"permissions":{"contents":"read","metadata":"read"},"value":"token"}}
	]}`)
	cert, key := airlockCAFiles(t)
	r.boot(append([]string{profiles, "BROKER_AIRLOCK_PROXY_URL=http://127.0.0.1:13381", "BROKER_AIRLOCK_LISTEN_ADDR=127.0.0.1:0", "BROKER_AIRLOCK_CA_CERT_FILE=" + cert, "BROKER_AIRLOCK_CA_KEY_FILE=" + key,
		"BROKER_AIRLOCK_TEST_GITHUB_API_BASE=" + mint.URL(), "BROKER_AIRLOCK_TEST_GITHUB_API_HOST=" + writerBoundHost,
		"BROKER_AIRLOCK_TEST_RESOLVE=" + writerBoundHost + "=" + upstream.Addr(), "BROKER_AIRLOCK_TEST_DIAL_ALLOW=" + writerBoundHost + ":443",
		"BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE=" + writeTempFile(t, "writer-upstream.crt", authority.CertificatePEM())}, extra...)...)
	return &writerAirlockRig{writerRig: r, mint: mint, upstream: upstream, certFile: cert}
}

func (r *writerAirlockRig) proxyRelease(p pod, grant string) (*http.Client, string) {
	status, data := r.call(http.MethodPost, "/v1/grants/"+grant+"/values", nil, &p, map[string]any{"command": []string{}, "reason": "writer proxy setup"})
	writerStatus(r.t, status, 200)
	var answer struct {
		Airlock *struct {
			Password string `json:"proxy_password"`
			Names    map[string]struct {
				Slots map[string]string `json:"slots"`
			} `json:"names"`
		} `json:"airlock"`
	}
	writerDecode(r.t, data, &answer)
	if answer.Airlock == nil || answer.Airlock.Password == "" {
		r.t.Fatal("proxy release returned no airlock password")
	}
	placeholder := ""
	for _, name := range answer.Airlock.Names {
		for _, value := range name.Slots {
			placeholder = value
			break
		}
	}
	if placeholder == "" {
		r.t.Fatal("proxy release returned no placeholder")
	}
	ca, err := os.ReadFile(r.certFile)
	if err != nil {
		r.t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		r.t.Fatal("read airlock CA")
	}
	proxyURL := &url.URL{Scheme: "http", Host: airlockProxyAddr(r.t, r.broker), User: url.UserPassword("agent", answer.Airlock.Password)}
	transport := &http.Transport{
		Proxy:           http.ProxyURL(proxyURL),
		TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		// The airlock proxy's own answer to the CONNECT of each new connection (proxyCall).
		OnProxyConnectResponse: func(_ context.Context, _ *url.URL, req *http.Request, res *http.Response) error {
			r.answered(writerResponse{Method: req.Method, Path: req.Host, Status: res.StatusCode}, true)
			return nil
		},
	}
	r.t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport, Timeout: 30 * time.Second}, placeholder
}

// proxyCall calls path of the bound host through the airlock proxy. While a step's action runs,
// the rig keeps the airlock proxy's own answers: its answer to the CONNECT (proxyRelease), and its
// answer inside the tunnel when the upstream service saw no request, so that no upstream answered
// it; an upstream's answer that the proxy relays is not the release's own. An exchange that does
// not complete fails the check at the proxy's own refusal of the CONNECT, when it gave one (fatalf).
func (r *writerAirlockRig) proxyCall(client *http.Client, placeholder, path string) (int, []byte) {
	r.t.Helper()
	r.forget()
	seen := len(r.upstream.Requests())
	status, data, err := writerExchange(client, http.MethodGet, "https://"+writerBoundHost+path, "", map[string]string{"Authorization": "Bearer " + placeholder}, nil)
	if err != nil {
		r.fatalf("airlock proxy exchange failed (request and credentials withheld)")
	}
	route, _, _ := strings.Cut(path, "?")
	r.answered(writerResponse{Method: http.MethodGet, Path: route, Status: status}, len(r.upstream.Requests()) == seen)
	return status, data
}

func (w *writerRun) airlockFlows(t *testing.T) {
	w.run(t, "airlock-lines", func(t *testing.T) {
		r := w.airlockRig(t)
		by := r.login(writerService, writerLoginAccount, "")
		p := r.enroll(by, "writer-airlock-pod", "", "", "", false)
		a := r.ask(p, "airlock", "WRITER_PROXY")
		if a.Grant == nil {
			t.Fatal("airlock profile did not grant")
		}
		r.step("grant-used/session-placeholders", "session POST values releases only airlock placeholders, with no stored values", writerSites("grant.used", "requests.Machine.auditGrantUsed"), func() {
			status, _ := r.call(http.MethodPost, "/v1/grants/"+*a.Grant+"/values", nil, &p, map[string]any{"command": []string{}})
			r.status(status, 200)
		})
		client, placeholder := r.proxyRelease(p, *a.Grant)
		r.step("grant-used/airlock", "actual TLS CONNECT and proxy mint -> AirlockValues -> auditGrantUsed", writerSites("grant.used", "requests.Machine.auditGrantUsed"), func() {
			status, _ := r.proxyCall(client, placeholder, "/repos/acme-org/repo?writer-query-must-not-be-logged=1")
			r.status(status, 200)
		})
		if !w.wants(writerAirlockLine) && !w.wants(writerAirlockNoRow) {
			return
		}
		if !auditWait(10*time.Second, func() bool {
			return len(recordsWith(r.broker.Log(), writerCallMessage, map[string]any{"path": "/repos/acme-org/repo", "grant": *a.Grant})) > 0
		}) {
			w.evidence.unknown(writerAirlockLine, "warm-call", true, "the completed proxy call line was not observed")
			return
		}
		// The first call populated the connection's grant values. Each following call therefore
		// adds no grant.used either: count ALL SQL audit rows, not merely a made-up call kind.
		for _, c := range []struct {
			name, path, cache string
			status, upstream  int
		}{
			{"conditional", "/repos/acme-org/repo?writer-query-must-not-be-logged=1", "revalidated", 200, 304},
			{"ordinary", "/repos/acme-org/another", "stored", 200, 200},
		} {
			beforeRows := r.count(`select count(*) from audit`)
			beforeLines := len(recordsWith(r.broker.Log(), writerCallMessage, nil))
			status, _ := r.proxyCall(client, placeholder, c.path)
			writerStatus(t, status, c.status)
			var line map[string]any
			observed := auditWait(10*time.Second, func() bool {
				lines := recordsWith(r.broker.Log(), writerCallMessage, nil)
				if len(lines) > beforeLines {
					line = lines[len(lines)-1]
					return true
				}
				return false
			})
			if !observed {
				w.evidence.unknown(writerAirlockLine, c.name, true, "the actual completed proxy call line was not observed")
				continue
			}
			encoded, _ := json.Marshal(line)
			typed := true
			for _, key := range []string{"answer_id", "enrollment", "grant", "secret", "issue", "host", "method", "path"} {
				_, ok := line[key].(string)
				typed = typed && ok
			}
			_, statusNumber := line["status"].(float64)
			_, upstreamNumber := line["upstream_status"].(float64)
			_, allowedBool := line["allowed"].(bool)
			safe := !strings.Contains(string(encoded), placeholder) && !strings.Contains(string(encoded), "writer-query-must-not-be-logged")
			ok := typed && statusNumber && upstreamNumber && allowedBool && line["status"] == float64(c.status) && line["upstream_status"] == float64(c.upstream) && line["cache"] == c.cache && line["allowed"] == true && safe
			w.evidence.judge(writerAirlockLine, c.name, ok, map[string]any{"cache": c.cache, "upstream_status": c.upstream, "safe": true}, map[string]any{"cache": line["cache"], "upstream_status": line["upstream_status"], "status": line["status"], "typed": typed && statusNumber && upstreamNumber && allowedBool, "safe": safe})
			afterRows := r.count(`select count(*) from audit`)
			w.evidence.judge(writerAirlockNoRow, c.name, afterRows == beforeRows, beforeRows, afterRows)
		}
		beforeRows := r.count(`select count(*) from audit`)
		beforeLines := len(recordsWith(r.broker.Log(), writerCallMessage, nil))
		beforeLog := len(r.broker.Log())
		status, _ := r.proxyCall(client, placeholder, "/not-allowed")
		writerStatus(t, status, 403)
		warn := false
		auditWait(10*time.Second, func() bool {
			for _, line := range strings.Split(r.broker.Log()[beforeLog:], "\n") {
				record, ok := logRecord(line)
				// The broker's log handler names slog's warn level WARNING (internal/logging).
				if ok && record["severity"] == "WARNING" && record["message"] != writerCallMessage {
					warn = true
				}
			}
			return warn
		})
		w.evidence.judge(writerAirlockLine, "refusal-is-distinct", warn && len(recordsWith(r.broker.Log(), writerCallMessage, nil)) == beforeLines, "WARN refusal, not a per-call INFO", map[string]any{"warn": warn, "extra_call_lines": len(recordsWith(r.broker.Log(), writerCallMessage, nil)) - beforeLines})
		w.evidence.judge(writerAirlockNoRow, "refusal", r.count(`select count(*) from audit`) == beforeRows, beforeRows, r.count(`select count(*) from audit`))
	})
	// An earlier agent-secrets' github_app field narrows a request for the stored App to one
	// account (requests.Machine.CreateNarrowed), which the deployment answers for its service and
	// that App: the request.created row names the narrowing.
	w.run(t, "request-created-github-narrowing", func(t *testing.T) {
		r := w.airlockRig(t, "BROKER_GITHUB_APP_FIELD_REQUESTERS="+writerService, "BROKER_GITHUB_APP_FIELD_SECRETS=WRITER_APP")
		by := r.login(writerService, writerLoginAccount, "")
		p := r.enroll(by, "writer-narrowed-pod", "", "", "", false)
		r.step("request-created/github-narrowing", "signed request for the stored App with an earlier client's github_app field", writerSites("request.created", writerInsertSite), func() {
			signed, err := record.Sign(p.key, r.front.URL, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: "WRITER_APP", Actions: []string{"inject"}}}, "writer asks github-narrowing", "", nil, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			status, data := r.call(http.MethodPost, "/v1/requests", nil, &p, map[string]any{"request": signed, "github_app": map[string]any{"owner": "acme-org"}})
			writerStatus(t, status, 200)
			r.asked(data, "github-narrowing")
		})
	})
}

func (r *writerRig) decisionSnapshot(requestID string) []byte {
	var snapshot []byte
	if err := r.db.QueryRow(context.Background(), `select jsonb_build_object(
		'request',(select to_jsonb(r) from requests r where id=$1),
		'grants',coalesce((select jsonb_agg(to_jsonb(g) order by id) from grants g where request_id=$1),'[]'),
		'events',coalesce((select jsonb_agg(to_jsonb(e) order by id) from credential_request_events e where record_id=(select record_id from requests where id=$1)),'[]'),
		'audit',coalesce((select jsonb_agg(to_jsonb(a) order by id) from audit a where request_id=$1),'[]'))`, requestID).Scan(&snapshot); err != nil {
		r.t.Fatal(err)
	}
	return snapshot
}

func (w *writerRun) atomicFlows(t *testing.T) {
	if w.wants(writerDecisionAtomic) {
		w.run(t, "decision-commit-atomic", func(t *testing.T) {
			r := w.rig(t)
			by := r.login(writerService, writerLoginAccount, "")
			p := r.enroll(by, "writer-atomic-pod", "", "", "", false)
			a := r.ask(p, "atomic-decision", "WRITER_HUMAN")
			if a.Record == nil {
				t.Fatal("atomic case has no pending record")
			}
			r.sql(`create sequence writer_decision_failure_seen;create table writer_decision_failure(id uuid primary key);create function writer_decision_failure() returns trigger language plpgsql as $$ begin
			if new.state='granted' and exists(select 1 from writer_decision_failure where id=new.id) then perform nextval('writer_decision_failure_seen');raise exception 'writer scenario deferred decision failure' using errcode='23514';end if;return null;end $$;
			create constraint trigger writer_decision_failure after update on requests deferrable initially deferred for each row execute function writer_decision_failure()`)
			r.sql(`insert into writer_decision_failure values($1)`, a.ID)
			before := r.decisionSnapshot(a.ID)
			browser := ciphertest.NewBrowser(t, r.front.URL, http.DefaultTransport, r.issuer)
			browser.SignIn(t, *a.Record, ciphertest.Person(ada))
			page := browser.Page(t, *a.Record)
			form := ciphertest.DecisionForm(t, page.Body, *a.Record)
			response := browser.FromPage(t, "/approve", ciphertest.Decision(form, "approve"))
			after := r.decisionSnapshot(a.ID)
			commitFailed := r.count(`select count(*) from writer_decision_failure_seen where is_called`) == 1
			w.evidence.judge(writerDecisionAtomic, "deferred-decision-commit", commitFailed && reflect.DeepEqual(before, after), "deferred COMMIT failure leaves request, grants, record events and audit unchanged", map[string]any{"deferred_trigger_fired": commitFailed, "unchanged": reflect.DeepEqual(before, after), "http_status": response.Status})
			r.sql(`delete from writer_decision_failure where id=$1`, a.ID)
			r.decide(a, true)
			w.evidence.judge(writerDecisionAtomic, "successful-decision-once", r.count(`select count(*) from audit where request_id=$1 and kind='request.granted'`, a.ID) == 1 && r.count(`select count(*) from grants where request_id=$1`, a.ID) == 1, "one committed grant and one committed decision row", map[string]int{"grants": r.count(`select count(*) from grants where request_id=$1`, a.ID), "audit_rows": r.count(`select count(*) from audit where request_id=$1 and kind='request.granted'`, a.ID)})
		})
	}
	for _, airlock := range []bool{false, true} {
		name := "session"
		property := writerReleaseSession
		if airlock {
			name = "airlock"
			property = writerReleaseAirlock
		}
		if !w.wants(property) {
			continue
		}
		w.run(t, "release-commit-"+name, func(t *testing.T) {
			r := w.airlockRig(t)
			by := r.login(writerService, writerLoginAccount, "")
			s := r.cliPod(by, "writer-failure-cli-"+name)
			var p pod
			// Read the CLI-created key through its existing loader, not a production bypass.
			// The airlock arm uses an HTTP-created pod; the session arm releases with the CLI.
			var a writerAsk
			var client *http.Client
			var placeholder string
			if airlock {
				p = r.enroll(by, "writer-failure-proxy", "", "", "", false)
				a = r.ask(p, "failure-proxy", "WRITER_PROXY")
				if a.Grant == nil {
					t.Fatal("no proxy grant")
				}
				client, placeholder = r.proxyRelease(p, *a.Grant)
			} else {
				a = r.askCLI(s, "failure-session", "WRITER_MINT")
				if a.Grant == nil {
					t.Fatal("no session mint grant")
				}
			}
			// Finish every setup give-back before arming the failure, so only the release under
			// test can satisfy the observed upstream revoke.
			if airlock {
				if !auditWait(20*time.Second, func() bool { return r.revokeCount() > 0 }) {
					w.evidence.unknown(property, "setup-give-back", true, "setup mint was not returned upstream")
					return
				}
			}
			beforeRevoke := r.revokeCount()
			beforeMint := r.mintCount()
			beforeUpstream := len(r.upstream.Requests())
			beforeRows := r.count(`select count(*) from audit where grant_id=$1 and kind='grant.used'`, *a.Grant)
			beforeReleased := len(recordsWith(r.broker.Log(), "broker: released a grant", map[string]any{"grant": *a.Grant}))
			r.sql(`create sequence writer_release_failure_seen;create function writer_release_failure() returns trigger language plpgsql as $$ begin if new.kind='grant.used' then perform nextval('writer_release_failure_seen');raise exception 'writer scenario deferred release failure' using errcode='23514';end if;return null;end $$;
				create constraint trigger writer_release_failure after insert on audit deferrable initially deferred for each row execute function writer_release_failure()`)
			noValue := false
			status := 0
			if airlock {
				status, _ = r.proxyCall(client, placeholder, "/repos/acme-org/repo")
				noValue = status != 200 && len(r.upstream.Requests()) == beforeUpstream
			} else {
				var out []byte
				status, out = r.cli(s, "WRITER_MINT", "--reason", "writer release COMMIT must fail", "--", "sh", "-c", "printf writer-command-ran")
				noValue = status != 0 && !strings.Contains(string(out), "writer-command-ran")
			}
			revoked := auditWait(20*time.Second, func() bool { return r.revokeCount() > beforeRevoke })
			afterRows := r.count(`select count(*) from audit where grant_id=$1 and kind='grant.used'`, *a.Grant)
			minted := r.mintCount() > beforeMint
			matched := auditWait(20*time.Second, func() bool { return r.revokeMatchesMintedHash(beforeRevoke) })
			commitFailed := r.count(`select count(*) from writer_release_failure_seen where is_called`) == 1
			noReleaseLine := len(recordsWith(r.broker.Log(), "broker: released a grant", map[string]any{"grant": *a.Grant})) == beforeReleased
			w.evidence.judge(property, "deferred-grant-used-commit", commitFailed && minted && noValue && noReleaseLine && revoked && matched && afterRows == beforeRows, "no value, no release line, no committed grant.used, actual minted-token upstream revoke", map[string]any{"deferred_trigger_fired": commitFailed, "minted": minted, "no_value": noValue, "no_release_line": noReleaseLine, "revoke_observed": revoked, "revoke_matches_mint_hash_and_refuses_use": matched, "audit_unchanged": afterRows == beforeRows, "status": status})
		})
	}
}

func (r *writerAirlockRig) mintCount() int {
	n := 0
	for _, q := range r.mint.Requests() {
		if q.Method == http.MethodPost && strings.HasSuffix(q.Path, "/access_tokens") {
			n++
		}
	}
	return n
}
func (r *writerAirlockRig) revokeCount() int {
	n := 0
	for _, q := range r.mint.Requests() {
		if q.Method == http.MethodDelete && q.Path == "/installation/token" {
			n++
		}
	}
	return n
}
func (r *writerAirlockRig) revokeMatchesMintedHash(before int) bool {
	hashes := map[string]bool{}
	for _, line := range recordsWith(r.broker.Log(), "broker: a token was minted for a call", nil) {
		if hash, ok := line["sha256"].(string); ok {
			hashes[hash] = true
		}
	}
	n := 0
	for _, q := range r.mint.Requests() {
		if q.Method == http.MethodDelete && q.Path == "/installation/token" {
			n++
			if n <= before {
				continue
			}
			value := strings.TrimPrefix(q.Header.Get("Authorization"), "Bearer ")
			sum := sha256.Sum256([]byte(value))
			if hashes[hex.EncodeToString(sum[:])] {
				status, _ := writerHTTP(r.t, http.DefaultClient, http.MethodGet, r.mint.URL()+"/repos/acme-org/repo", "", map[string]string{"Authorization": "Bearer " + value}, nil)
				if status == http.StatusUnauthorized {
					return true
				}
			}
		}
	}
	return false
}
