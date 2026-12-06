package api_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestPreservationCarriedCacheMissDoesNotAbort uses the shipped reread path to invalidate a held
// value without changing policy, the grant or its valid installation token. The real carried-call
// watcher must reach release preflight under the withdrawn/unreadable R13 condition. Its broker
// observation, not the reread acknowledgement, releases the upstream response barrier. The
// original client receives the complete response with no replacement request or additional mint.
// These HTTP/API regressions do not substitute for Verification's separate-process observations.
func TestPreservationCarriedCacheMissDoesNotAbort(t *testing.T) {
	for _, outage := range []bool{false, true} {
		t.Run(map[bool]string{false: "removed", true: "unreadable"}[outage], func(t *testing.T) {
			preservationCarriedCacheMiss(t, outage)
		})
	}
}

func preservationCarriedCacheMiss(t *testing.T, outage bool) {
	t.Helper()
	clk := clocktest.New(time.Now())
	var logs logtest.Buffer
	const watch = 10 * time.Second
	r := newPreservationRigOf(t, preservePattern, preservationProfiles, func(o *proxy.Options) {
		o.Clock, o.Watch = clk, watch
		o.Log = slog.New(slog.NewJSONHandler(&logs, nil))
	})
	c := r.job(t, preservePublicJob, preserveService)
	g := r.ask(t, c, preserveProxy, "acme/widgets")
	released := r.served(t, c, g, preserveProxy, nil)
	client := r.proxyClient(t, released.Airlock.ProxyPassword)
	slot := preservationSlot(t, released)

	release := make(chan struct{})
	finish := sync.OnceFunc(func() { close(release) })
	t.Cleanup(finish)
	type upstreamEnd struct {
		premature bool
		err       error
	}
	ended := make(chan upstreamEnd, 1)
	r.upstream.AnswerWith(func(w http.ResponseWriter, request *http.Request, seen proxyrulestest.Request) bool {
		if seen.Path != "/repos/acme/widgets" {
			return false
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "authorized\n")
		w.(http.Flusher).Flush()
		select {
		case <-release:
			_, err := io.WriteString(w, "finished\n")
			ended <- upstreamEnd{err: err}
		case <-request.Context().Done():
			ended <- upstreamEnd{premature: true, err: request.Context().Err()}
		}
		return true
	})
	req, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, "https://api.github.com/repos/acme/widgets", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+slot)
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	prefix := make([]byte, len("authorized\n"))
	if _, err := io.ReadFull(response.Body, prefix); err != nil || response.StatusCode != http.StatusOK || string(prefix) != "authorized\n" {
		t.Fatalf("authorized stream start = %d %q, %v", response.StatusCode, prefix, err)
	}
	answerID := response.Header.Get("X-Broker-Answer-Id")
	if answerID == "" {
		t.Fatal("the actual proxy response names no answer id for the carried-call observation")
	}
	version := r.machine.PolicyVersion()
	valueVersion := r.machine.Policy.Get().ValueVersion(preserveProxy)
	minted := len(r.mints(t))
	if seen := r.upstream.Requests(); len(seen) != 1 {
		t.Fatalf("authorized stream started %d upstream requests; want one", len(seen))
	}
	reads := r.dispatch.AdmittedCalls()
	result := "scope_refused"
	if outage {
		r.dispatch.SetAdmittedAnswer(http.StatusServiceUnavailable, `{"code":"DATABASE_UNAVAILABLE"}`)
		result = "unavailable"
	} else {
		r.dispatch.SetAdmitted("ACME", []string{"acme/gadgets"})
	}

	// Only the stored value's bytes change. JSON whitespace leaves the same App/key in force,
	// but memory.Store numbers the new value, and the shipped signed reread invalidates its
	// profiles' held values. NewSet's policy hash does not include that value version.
	source, found := r.Secrets.Get(policytest.ID(preserveApp))
	if !found || !json.Valid([]byte(source.Value)) {
		t.Fatal("the fixture's real github-app source is absent or malformed")
	}
	source.Value += "\n"
	r.Secrets.Put(source)
	status, raw := r.session(t, c.key, c.id, http.MethodPost, "/v1/secrets/"+preserveApp+"/reread", nil)
	if status != http.StatusOK {
		t.Fatalf("native signed reread = %d %s", status, raw)
	}
	if r.machine.PolicyVersion() != version || r.machine.Policy.Get().ValueVersion(preserveProxy) == valueVersion {
		t.Fatal("the native reread did not move only the value version while retaining the policy version")
	}
	r.live(t, g)
	clk.AwaitArmedAt(t, "the active carried-call watcher", clk.Now().Add(watch))
	clk.Advance(watch)
	line := testwait.Next(t, "the broker's actual carried cache-miss release preflight", logs.Stream(), func(line string) bool {
		return strings.Contains(line, `"msg":"airlock proxy: a carried value-cache miss reached preservation preflight"`)
	})
	var observed struct {
		AnswerID           string `json:"answer_id"`
		Grant              string `json:"grant"`
		Cache              string `json:"cache"`
		ReleasePreflight   string `json:"release_preflight"`
		PreservationResult string `json:"preservation_result"`
		PolicyVersion      string `json:"policy_version"`
		Continued          bool   `json:"continued"`
	}
	if err := json.Unmarshal([]byte(line), &observed); err != nil || observed.AnswerID != answerID || observed.Grant != g || observed.Cache != "miss" || observed.ReleasePreflight != "preservation" || observed.PreservationResult != result || observed.PolicyVersion != version {
		t.Fatalf("carried-call observation = %s, %v; want this call/grant, value-cache miss and %s preflight under unchanged policy", line, err, result)
	}
	if r.dispatch.AdmittedCalls() != reads+1 || len(r.mints(t)) != minted {
		t.Fatalf("carried cache-miss preflight: R13 reads=%d mints=%d; want %d and unchanged %d", r.dispatch.AdmittedCalls(), len(r.mints(t)), reads+1, minted)
	}
	if !observed.Continued {
		// The deliberately wrong carried-call build ends this same call. Keep the response
		// barrier closed until the real upstream observes that cut; metadata alone is not the
		// negative-control evidence.
		end := testwait.Receive(t, "the actual upstream's premature-cut observation", ended)
		if !end.premature {
			t.Fatalf("the broker ended its carried check, but upstream ended without the required premature cut: %+v", end)
		}
		t.Fatalf("actual upstream observed premature cut of answer %s after its carried cache-miss R13 %s preflight, before the response barrier opened: %v", answerID, result, end.err)
	}
	finish()
	tail, err := io.ReadAll(response.Body)
	end := testwait.Receive(t, "the original upstream's completed response", ended)
	if end.premature {
		t.Fatalf("actual upstream observed premature cut of answer %s during carried cache-miss R13 %s: %v", answerID, result, end.err)
	}
	if err != nil || end.err != nil || string(tail) != "finished\n" {
		t.Fatalf("original client's carried response = %q, read=%v upstream=%v; want the complete response without retry or replacement", tail, err, end.err)
	}
	if len(r.upstream.Requests()) != 1 || len(r.mints(t)) != minted || r.machine.PolicyVersion() != version {
		t.Fatal("carried response completion retried/replaced the upstream call, minted another token or changed policy")
	}
	r.live(t, g)
}
