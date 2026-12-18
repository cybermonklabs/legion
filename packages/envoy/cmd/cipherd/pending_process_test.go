//go:build hotreadsprocess

package main

//ci:reads docs/site/src/content/docs/broker/guides/approve-a-request.md TestCipherdPendingProcess executes the marked authorized paging procedure
//ci:reads docs/site/src/content/docs/broker/guides/run-locally.md TestCipherdPendingProcess executes the marked authorized paging procedure
//ci:reads packages/envoy/scripts/judge-check.sh TestCipherdPendingProcess extracts and executes the actual listed function
//ci:reads packages/envoy/scripts/dev-stack.sh TestCipherdPendingProcess starts the existing supplied-binary stack
//ci:reads packages/dispatch/e2e/broker-approval.e2e.ts TestCipherdPendingProcess drives the named browser row against its owned processes

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/podclient"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/cmdtest"
	dispatchcipher "github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/testwait"
)

var pendingRequired = map[string][]string{
	"pending": {
		"stack/identities",
		"corpus/251-ties",
		"explicit/sizes",
		"explicit/251",
		"legacy/complete",
		"legacy/sizes",
		"go-client/251",
		"dispatch/v1",
		"dispatch/v2",
		"scope/canonical",
		"scope/refusals",
		"scope/other-approver",
		"visibility/hidden-candidates",
		"visibility/provider-refusal",
		"scope/anyone",
		"scope/group",
		"states/pending-expired",
		"shell/page-three",
		"guide/approve-a-request",
		"guide/run-locally",
		"listener/refused",
		"browser/required-row",
		"browser/fake/ids-urls",
		"browser/fake/needs-you",
		"browser/real/ids-urls",
		"browser/real/needs-you",
		"browser/envoy/credentialPending-inbox",
		"browser/approval/100-151-current-once",
	},
	"skew": {
		"stack/identities",
		"corpus/251-ties",
		"baseline/identity",
		"old_complete",
		"new_new_new",
		"new_then_old_complete",
		"dispatch/old_complete",
		"dispatch/new_new_new",
		"dispatch/new_then_old_complete",
		"full_terminal_100",
		"later_failure",
		"dispatch/later_failure",
		"caller_cancellation",
		"corpus/frozen",
	},
}

type pendingEvidence struct {
	file                *os.File
	mode, label         string
	seen                map[string]string
	fail                []string
	manifest            pendingManifest
	completed, unjudged bool
	setup               pendingSetup
}

// pendingSetup is the last setup step a run entered, from a fixed list, so the terminal
// summary of an incomplete run names where it stopped without keeping child output. Status
// and Kind belong to that step's own HTTP request, and only when it failed where this driver
// reads its answer: the status, when the request was answered, and "transport", "status" or
// "answer". No answer body, error text or credential is kept.
type pendingSetup struct {
	Phase  string `json:"phase"`
	Status int    `json:"status,omitempty"`
	Kind   string `json:"kind,omitempty"`
}

// enter starts setup step phase and drops the previous step's request outcome.
func (e *pendingEvidence) enter(phase string) { e.setup = pendingSetup{Phase: phase} }

// answered reports whether the current setup step's own request answered want. Otherwise it
// records that request's status and the kind "transport", for no complete answer, or "status".
func (e *pendingEvidence) answered(status int, err error, want int) bool {
	if err == nil && status == want {
		return true
	}
	e.setup.Status, e.setup.Kind = status, "status"
	if err != nil {
		e.setup.Kind = "transport"
	}
	return false
}

func (e *pendingEvidence) row(t *testing.T, id string, ok bool, observed any) {
	t.Helper()
	if _, exists := e.seen[id]; exists {
		t.Fatal("duplicate pending assertion: ", id)
	}
	verdict := "PASS"
	if !ok {
		verdict = "FAIL"
		e.fail = append(e.fail, id)
	}
	e.seen[id] = verdict
	e.write(t, map[string]any{"row": id, "verdict": verdict, "observed": observed})
}

func (e *pendingEvidence) unknown(t *testing.T, id string, observed any) {
	t.Helper()
	if _, exists := e.seen[id]; exists {
		t.Fatal("duplicate pending assertion: ", id)
	}
	e.seen[id] = "UNKNOWN"
	e.write(t, map[string]any{"row": id, "verdict": "UNKNOWN", "observed": observed})
	t.Errorf("UNKNOWN %s (see safe evidence)", id)
}

func (e *pendingEvidence) write(t *testing.T, body map[string]any) {
	t.Helper()
	body["mode"], body["label"], body["at"] = e.mode, e.label, time.Now().UTC().Format(time.RFC3339Nano)
	if err := json.NewEncoder(e.file).Encode(body); err != nil {
		t.Fatal("write pending evidence")
	}
	if err := e.file.Sync(); err != nil {
		t.Fatal("sync pending evidence")
	}
}

func (e *pendingEvidence) finish(t *testing.T) {
	defer e.file.Close()
	missing := []string{}
	for _, name := range pendingRequired[e.mode] {
		if _, ok := e.seen[name]; !ok {
			missing = append(missing, name)
		}
	}
	verdict := "PASS"
	if len(e.fail) != 0 {
		verdict = "FAIL"
	}
	// Measured failures mark the Go test only here. Any earlier test failure is
	// unrelated setup/teardown evidence and must never count as a caught control.
	if !e.completed || e.unjudged || len(missing) != 0 || t.Failed() {
		verdict = "UNKNOWN"
	}
	for _, result := range e.seen {
		if result == "UNKNOWN" {
			verdict = "UNKNOWN"
		}
	}
	want := append([]string(nil), e.manifest.MustFail[e.mode]...)
	got := append([]string(nil), e.fail...)
	slices.Sort(want)
	slices.Sort(got)
	control := "not-a-control"
	if e.label != "head" {
		control = "UNJUDGED"
		if verdict != "UNKNOWN" && slices.Equal(want, got) {
			control = "CAUGHT"
		} else {
			verdict = "UNKNOWN"
		}
	}
	e.write(t, map[string]any{"row": "summary", "verdict": verdict, "failed": got, "missing": missing,
		"control": control, "must_fail": want, "must_pass": pendingMustPass(e.mode, want), "setup": e.setup})
	if verdict == "FAIL" {
		t.Error("pending proof measured failures; see exact failed rows in evidence.jsonl")
	}
	if verdict == "UNKNOWN" {
		t.Error("pending proof incomplete; a build/start error, missing row, or missing terminal event is not a caught control")
	}
}

func pendingMustPass(mode string, failures []string) []string {
	var result []string
	for _, name := range pendingRequired[mode] {
		if !slices.Contains(failures, name) {
			result = append(result, name)
		}
	}
	return result
}

// Invoke each process driver by name, never a package/suite run in an issue pod.
func TestCipherdPendingProcess(t *testing.T) {
	// Not parallel: pendingBuild calls t.Setenv to select ENVOY_TEST_GO_OVERLAY in build mode.
	pendingProcess(t, "pending")
}

func TestCipherdPendingSkewProcess(t *testing.T) {
	// Not parallel: pendingStopGroup holds owned process shutdown to stopGrace on the wall clock.
	pendingProcess(t, "skew")
}

func pendingProcess(t *testing.T, mode string) {
	root, capture := os.Getenv("PENDING_SOURCE_ROOT"), os.Getenv("PENDING_CAPTURE")
	if !filepath.IsAbs(root) || !filepath.IsAbs(capture) || !filepath.IsAbs(os.Getenv("TMPDIR")) {
		t.Fatal("PENDING_SOURCE_ROOT, PENDING_CAPTURE and TMPDIR must be absolute")
	}
	if err := os.MkdirAll(capture, 0o700); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("PENDING_ACTION") == "build" {
		if mode != "pending" || os.Getenv("PENDING_INPUTS") != "" {
			t.Fatal("build only through TestCipherdPendingProcess without PENDING_INPUTS")
		}
		pendingBuildAll(t, root, capture)
		return
	}
	if os.Getenv("PENDING_ACTION") != "run" {
		t.Fatal("PENDING_ACTION must be build or run")
	}
	file, err := os.OpenFile(filepath.Join(capture, "evidence.jsonl"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	e := &pendingEvidence{file: file, mode: mode, label: os.Getenv("PENDING_LABEL"), seen: map[string]string{}, setup: pendingSetup{Phase: "inputs"}}
	t.Cleanup(func() { e.finish(t) })
	inputs := os.Getenv("PENDING_INPUTS")
	e.manifest = pendingLoadInputs(t, root, inputs)
	e.write(t, map[string]any{"row": "inputs", "verdict": "PASS", "manifest": e.manifest,
		"command": os.Args, "driver_sha256": pendingDigest(t, filepath.Join(inputs, "bin/driver"))})
	e.enter("stack")
	front := pendingNewFront(t)
	stack := pendingStartStack(t, root, inputs, front, &e.unjudged)
	_, projectAccessURLSet := stack.brokerEnv["BROKER_PROJECT_ACCESS_URL"]
	_, projectAccessTokenSet := stack.brokerEnv["BROKER_PROJECT_ACCESS_TOKEN_FILE"]
	e.row(t, "stack/identities", !projectAccessURLSet && !projectAccessTokenSet && stack.dispatchEnv["DISPATCH_AGENT_SECRETS_URL"] == front.server.URL && stack.brokerEnv["BROKER_SIGNIN_ISSUER"] == stack.exports["DEV_STACK_ISSUER_URL"] && stack.brokerEnv["BROKER_K8S_OIDC_ISSUER"] == stack.exports["DEV_STACK_ISSUER_URL"], map[string]any{
		"broker": stack.exports["AGENT_SECRETS_URL"], "dispatch": stack.exports["DISPATCH_URL"], "issuer": stack.exports["DEV_STACK_ISSUER_URL"], "router": front.server.URL,
		"broker_pid": stack.exports["DEV_STACK_BROKER_PID"], "dispatch_pid": stack.exports["DEV_STACK_DISPATCH_PID"], "web_assets": pendingAssets(t, stack.dispatchEnv["DISPATCH_WEB_DIST"]),
		"project_access_url_set": projectAccessURLSet, "project_access_token_file_set": projectAccessTokenSet})
	// Establish the actual Dispatch identities used by the readers. The browser's
	// existing "alice" login is a separate dev identity.
	for i, login := range []string{"alice@example.com", "bob@example.com", "carol@example.com"} {
		e.enter(fmt.Sprintf("sign-in/%d", i+1))
		if _, status, err := pendingSignInAnswer(t, stack.exports["DISPATCH_URL"], login); !e.answered(status, err, 302) {
			t.Fatal("actual local Dispatch sign-in failed")
		}
	}
	pods, pod := pendingSeedPod(t, stack, e, "seed", "legion-daemon", "system:serviceaccount:example-ns:example-daemon", "pending-process-pod")
	e.enter("seed/ask")
	request := pods.Ask(pod, "DEMO_API_KEY")
	e.enter("seed/shape")
	if request.State != "pending" || request.RecordID == nil || request.ApproveURL == "" {
		t.Fatal("authentic seed did not produce a valid pending record")
	}
	e.enter("seed/clone")
	ids := storetest.ClonePendingRecords(t, stack.store, *request.RecordID, 251)
	e.enter("seed/corpus-facts")
	var distinctTimes, rows int
	if err := stack.store.Pool.QueryRow(t.Context(), `select count(*),count(distinct created_at) from credential_requests where id=any($1::text[])`, ids).Scan(&rows, &distinctTimes); err != nil {
		t.Fatal("read canonical corpus facts")
	}
	e.row(t, "corpus/251-ties", rows == 251 && distinctTimes == 1 && len(slices.Compact(append([]string(nil), ids...))) == 251,
		map[string]any{"expected_ids": ids, "count": rows, "distinct_timestamps": distinctTimes, "producer": "podclient.Pods.LogIn/Enroll/Ask -> storetest.ClonePendingRecords"})
	e.enter("done")
	if mode == "skew" {
		pendingSkew(t, stack, ids, e)
	} else {
		pendingReaders(t, stack, pods, pod, ids, e, capture)
	}
	e.completed = true
}

// pendingSeedPod enrols the pod an authentic seed asks from as `agent-secrets enroll --pod` does:
// the pod logs service in with its own projected token for account, then enrols itself under that
// login with a token of the same account bound to the same pod, runtimeID. A pod's own token login
// enrols that pod alone (enroll.Service.podUnderTokenLogin). Pods.LogIn asks for a token bound to
// no pod, which the stack's issuer binds to a random pod, so the login's token names runtimeID
// here. Each step enters its setup phase under scope, and each token mint its "/mint" sub-step.
func pendingSeedPod(t *testing.T, stack *pendingStack, e *pendingEvidence, scope, service, account, runtimeID string) (podclient.Pods, podclient.Pod) {
	t.Helper()
	pods := podclient.Pods{T: t, Base: stack.exports["AGENT_SECRETS_URL"], Token: func(subject, podUID string) string {
		if podUID == "" {
			podUID = runtimeID
		}
		step := e.setup.Phase
		e.enter(step + "/mint")
		body, _ := json.Marshal(map[string]string{"subject": subject, "audience": "legion-broker-pod", "pod_uid": podUID})
		status, raw, err := pendingFetch(t.Context(), http.DefaultClient, "POST", stack.exports["DEV_STACK_ISSUER_URL"]+"/_dev/mint", "", bytes.NewReader(body))
		var minted struct {
			Token string `json:"token"`
		}
		if !e.answered(status, err, 200) || json.Unmarshal(raw, &minted) != nil || minted.Token == "" {
			if e.setup.Kind == "" {
				e.setup.Status, e.setup.Kind = status, "answer"
			}
			t.Fatal("synthetic local issuer refused enrollment token (answer omitted)")
		}
		e.enter(step)
		return minted.Token
	}}
	e.enter(scope + "/launcher-login")
	launcher := pods.LogIn(service, account)
	e.enter(scope + "/enroll")
	return pods, pods.Enroll(launcher, runtimeID, account)
}

func pendingWalk(t *testing.T, stack *pendingStack, approver string, states []string, limit string) ([]wire.PendingEntry, []wire.PendingResponse, bool) {
	t.Helper()
	query, _ := url.ParseQuery(pendingQuery(approver, states, limit))
	var all []wire.PendingEntry
	var pages []wire.PendingResponse
	seen := map[string]bool{}
	var previous struct {
		At      time.Time `json:"at"`
		ID      string    `json:"id"`
		Expired bool      `json:"expired"`
	}
	for {
		status, answer, _ := pendingDirect(t, stack, query.Encode())
		pages = append(pages, answer)
		if status != 200 || answer.NextAfter == nil || len(answer.Pending) > 100 {
			return all, pages, false
		}
		all = append(all, answer.Pending...)
		after := *answer.NextAfter
		if after == "" {
			return all, pages, true
		}
		if seen[after] || len(pages) >= 256 {
			return all, pages, false
		}
		var cursor struct {
			Key struct {
				At      time.Time `json:"at"`
				ID      string    `json:"id"`
				Expired bool      `json:"expired"`
			} `json:"key"`
		}
		raw, err := base64.RawURLEncoding.DecodeString(after)
		if err != nil || json.Unmarshal(raw, &cursor) != nil || cursor.Key.At.IsZero() || cursor.Key.ID == "" {
			return all, pages, false
		}
		key := cursor.Key
		if previous.ID != "" && (previous.Expired && !key.Expired ||
			previous.Expired == key.Expired && !(key.At.Before(previous.At) || key.At.Equal(previous.At) && key.ID < previous.ID)) {
			return all, pages, false
		}
		seen[after] = true
		previous = key
		query.Set("after", after)
	}
}

// pendingPagingRequired accepts only a truthful unmarked overflow refusal. Membership
// checks reject null members too, which a zero-valued PendingResponse cannot distinguish.
func pendingPagingRequired(status int, raw []byte) bool {
	var answer map[string]json.RawMessage
	if status != http.StatusConflict || json.Unmarshal(raw, &answer) != nil {
		return false
	}
	_, listed := answer["pending"]
	_, cursor := answer["next_after"]
	var code string
	return !listed && !cursor && json.Unmarshal(answer["code"], &code) == nil && code == "PENDING_PAGING_REQUIRED"
}

func pendingReaders(t *testing.T, stack *pendingStack, pods podclient.Pods, pod podclient.Pod, ids []string, e *pendingEvidence, capture string) {
	origin := stack.exports["AGENT_SECRETS_URL"]
	pendingSizes(t, stack, ids, e)
	all, pages, ok := pendingWalk(t, stack, "alice@example.com", []string{"pending", "expired"}, "1000")
	e.row(t, "explicit/251", ok && len(pages) == 3 && pendingSame(all, ids, origin, true), pages)
	legacyOK := true
	var legacyAnswers []map[string]any
	for _, states := range [][]string{nil, {"pending", "expired"}} {
		status, _, raw := pendingDirect(t, stack, pendingQuery("alice@example.com", states, ""))
		refused := pendingPagingRequired(status, raw)
		legacyOK = legacyOK && refused
		legacyAnswers = append(legacyAnswers, map[string]any{"states": states, "status": status, "paging_required": refused})
	}
	e.row(t, "legacy/complete", legacyOK, legacyAnswers)
	client := dispatchcipher.New(stack.front.server.URL, stack.exports["AGENT_SECRETS_ACCOUNT_TOKEN_FILE"])
	stack.front.selectMode("head")
	raw, _, err := client.Pending(t.Context(), "alice@example.com")
	var complete wire.PendingResponse
	decoded := json.Unmarshal(raw, &complete) == nil
	e.row(t, "go-client/251", err == nil && decoded && pendingSame(complete.Pending, ids, origin, true) && len(stack.front.observations()) == 3,
		map[string]any{"answer": complete, "hops": stack.front.observations(), "error": err != nil})
	person := pendingSignIn(t, stack.exports["DISPATCH_URL"], "alice")
	status, raw, err := pendingFetch(t.Context(), person, "GET", stack.exports["DISPATCH_URL"]+"/api/v1/credential-requests?approver=me", "", nil)
	var v1 wire.PendingResponse
	decoded = json.Unmarshal(raw, &v1) == nil
	e.row(t, "dispatch/v1", err == nil && status == 200 && decoded && v1.NextAfter == nil && pendingSame(v1.Pending, ids, origin, true), v1)
	var relayed []wire.PendingEntry
	var envelopes []json.RawMessage
	v2OK := true
	for offset := 0; offset < 251; offset += 100 {
		status, raw, err := pendingFetch(t.Context(), person, "GET", fmt.Sprintf("%s/api/v2/credential-requests?limit=100&offset=%d", stack.exports["DISPATCH_URL"], offset), "", nil)
		var answer struct {
			Items                []wire.PendingEntry `json:"items"`
			Total, Limit, Offset int
		}
		if err != nil || status != 200 || json.Unmarshal(raw, &answer) != nil {
			v2OK = false
			break
		}
		v2OK = v2OK && answer.Total == 251 && answer.Limit == 100 && answer.Offset == offset
		relayed = append(relayed, answer.Items...)
		envelopes = append(envelopes, raw)
	}
	e.row(t, "dispatch/v2", v2OK && pendingSame(relayed, ids, origin, true), envelopes)
	firstStatus, first, _ := pendingDirect(t, stack, pendingQuery("alice@example.com", []string{"expired", "pending", "pending"}, "100"))
	canonicalOK, refusalsOK := firstStatus == 200 && first.NextAfter != nil, true
	if canonicalOK {
		cursor := url.QueryEscape(*first.NextAfter)
		status, next, _ := pendingDirect(t, stack, "approver=ALICE%40EXAMPLE.COM&state=pending&state=expired&limit=100&after="+cursor)
		canonicalOK = status == 200 && pendingSame(next.Pending, ids[100:200], origin, true)
		for _, scope := range []string{"approver=bob@example.com&state=pending&state=expired", "approver=alice@example.com&state=pending", "approver=alice@example.com"} {
			status, _, raw := pendingDirect(t, stack, scope+"&limit=100&after="+cursor)
			var refusal struct {
				Code string `json:"code"`
			}
			_ = json.Unmarshal(raw, &refusal)
			refusalsOK = refusalsOK && status == 400 && refusal.Code == "PAGE_INVALID"
		}
	} else {
		refusalsOK = false
	}
	for _, query := range []string{"limit=-1", "limit=abc", "after=cursor", "after=", "limit=100&after=broken"} {
		status, _, raw := pendingDirect(t, stack, "approver=alice@example.com&"+query)
		var refusal struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(raw, &refusal)
		refusalsOK = refusalsOK && status == 400 && refusal.Code == "PAGE_INVALID"
	}
	e.row(t, "scope/canonical", canonicalOK, first)
	e.row(t, "scope/refusals", refusalsOK, "malformed/negative/nonnumeric/unmarked/cross-approver/cross-filter cursors refuse PAGE_INVALID")
	other := pods.Ask(pod, "OTHER_KEY")
	if other.RecordID == nil || other.State != "pending" {
		t.Fatal("other-approver authentic seed failed")
	}
	_, bob, _ := pendingDirect(t, stack, pendingQuery("bob@example.com", []string{"pending"}, "100"))
	_, alice, _ := pendingDirect(t, stack, pendingQuery("alice@example.com", []string{"pending"}, "100"))
	e.row(t, "scope/other-approver", len(bob.Pending) == 1 && bob.Pending[0].RecordID == *other.RecordID && !slices.Contains(pendingIDs(alice.Pending), *other.RecordID), bob)
	pods.Cancel(pod, other.RequestID)
	pendingHidden(t, stack, ids, e)
	// Shell and guides use their existing source extraction boundaries, never a
	// copied traversal. The target really is on page three in this tied corpus.
	listed, shellOK := pendingShell(t, stack, ids[len(ids)-1])
	e.row(t, "shell/page-three", shellOK && listed == "yes\nno", map[string]any{"target": ids[len(ids)-1], "answer": listed})
	for _, guide := range []string{"approve-a-request", "run-locally"} {
		entries, ok := pendingGuide(t, stack, guide)
		e.row(t, "guide/"+guide, ok && pendingSame(entries, ids, origin, true), entries)
	}
	refused := true
	for _, suffix := range []string{"", "&limit=100"} {
		status, raw, err := pendingFetch(t.Context(), http.DefaultClient, "GET", origin+"/v1/pending?approver=alice@example.com"+suffix, pendingToken(t, stack.exports["DEV_STACK_LISTENER_TOKEN_FILE"]), nil)
		var refusal struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(raw, &refusal)
		refused = refused && err == nil && status == 403 && refusal.Code == "ACCOUNT_LACKS_POWER"
	}
	e.row(t, "listener/refused", refused, "403 ACCOUNT_LACKS_POWER, unmarked and explicit")
	pendingBrowser(t, stack, ids, e, capture)
	shared := pods.Ask(pod, "SHARED_KEY")
	if shared.RecordID == nil || shared.State != "pending" {
		t.Fatal("shared authentic seed failed")
	}
	_, sharedPage, _ := pendingDirect(t, stack, pendingQuery("alice@example.com", []string{"pending"}, "100"))
	e.row(t, "scope/anyone", slices.Contains(pendingIDs(sharedPage.Pending), *shared.RecordID), sharedPage)
	pods.Cancel(pod, shared.RequestID)
	pendingGroupPaging(t, stack, pods, pod, e)
	// These are fixture clock facts, following pending_page_test's state boundary.
	// No new state writer is used to claim a production transition or notification.
	if _, err := stack.store.Pool.Exec(t.Context(), `update requests set pending_expires_at=now()-interval '1 hour' where record_id=any($1::text[])`, ids[:151]); err != nil {
		t.Fatal("set frozen expiry fixture")
	}
	pending, _, pOK := pendingWalk(t, stack, "alice@example.com", []string{"pending"}, "100")
	expired, _, xOK := pendingWalk(t, stack, "alice@example.com", []string{"expired"}, "100")
	both, _, bOK := pendingWalk(t, stack, "alice@example.com", []string{"pending", "expired"}, "100")
	unfiltered, _, unfilteredOK := pendingWalk(t, stack, "alice@example.com", nil, "100")
	want := append(append([]string(nil), ids[151:]...), ids[:151]...)
	e.row(t, "states/pending-expired", pOK && xOK && bOK && unfilteredOK && pendingSame(pending, ids[151:], origin, true) && pendingSame(expired, ids[:151], origin, true) && pendingSame(both, want, origin, true) && pendingSame(unfiltered, ids, origin, true),
		map[string]any{"pending": pending, "expired": expired, "both": both, "unfiltered": unfiltered})
}

func pendingSignIn(t *testing.T, base, login string) *http.Client {
	t.Helper()
	client, status, err := pendingSignInAnswer(t, base, login)
	if err != nil || status != 302 {
		t.Fatal("actual local Dispatch sign-in failed")
	}
	return client
}

// pendingSignInAnswer is one actual local Dispatch sign-in as login with its HTTP status and
// transport error unjudged, so setup can record a refused sign-in's own status.
func pendingSignInAnswer(t *testing.T, base, login string) (*http.Client, int, error) {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	status, _, err := pendingFetch(t.Context(), client, "GET", base+"/auth/_dev/signin?login="+url.QueryEscape(login), "", nil)
	return client, status, err
}

func pendingHidden(t *testing.T, stack *pendingStack, ids []string, e *pendingEvidence) {
	t.Helper()
	// Only these extra brokers use synthetic visibility facts. No released Dispatch
	// serves the access APIs yet; the ordinary broker and all its readers keep
	// project access unset. Every pending answer still comes from an actual binary.
	e.enter("private-seed/project")
	access := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		"PRIV": {Visibility: "private", Owner: "carol@example.com"},
	}, map[string]string{"alice@example.com": "full", "carol@example.com": "full"})
	tokenFile := filepath.Join(t.TempDir(), "project-access-token")
	if err := os.WriteFile(tokenFile, []byte(access.Token+"\n"), 0o600); err != nil {
		t.Fatal("write private synthetic visibility bearer")
	}
	settings := []string{"BROKER_PROJECT_ACCESS_URL=" + access.URL, "BROKER_PROJECT_ACCESS_TOKEN_FILE=" + tokenFile}
	checked := *stack
	e.enter("private-seed/broker")
	checked.pendingURL = pendingExtraBroker(t, stack, filepath.Join(stack.inputs, "bin/broker"), settings...)
	dependency := map[string]any{
		"provider":        "projectaccesstest HTTP stand-in",
		"scope":           "synthetic visibility facts only; no released Dispatch serves access/person or access/projects",
		"public_audience": stack.exports["AGENT_SECRETS_URL"],
	}
	pods, pod := pendingSeedPod(t, stack, e, "private-seed", "legion-priv", "system:serviceaccount:legion-priv:legion-priv-worker", "private-pending-process")
	e.enter("private-seed/ask")
	hidden := pods.Ask(pod, "DEMO_API_KEY")
	e.enter("private-seed/shape")
	if hidden.RecordID == nil || hidden.State != "pending" {
		t.Fatal("authentic private-project seed did not pend")
	}
	e.enter("private-seed/clone")
	hiddenIDs := storetest.ClonePendingRecords(t, stack.store, *hidden.RecordID, 151)
	e.enter("done")
	before := access.ProjectCalls()
	visible := true
	var answers []map[string]any
	for _, states := range [][]string{nil, {"pending", "expired"}} {
		all, pages, ok := pendingWalk(t, &checked, "alice@example.com", states, "100")
		status, _, raw := pendingDirect(t, &checked, pendingQuery("alice@example.com", states, ""))
		refused := pendingPagingRequired(status, raw)
		continuedHidden := false
		for _, page := range pages {
			continuedHidden = continuedHidden || page.NextAfter != nil && *page.NextAfter != "" && len(page.Pending) < 100
		}
		visible = visible && ok && continuedHidden &&
			pendingSame(all, ids, stack.exports["AGENT_SECRETS_URL"], true) &&
			refused
		answers = append(answers, map[string]any{"states": states, "pages": pages, "legacy_status": status, "paging_required": refused})
	}
	e.row(t, "visibility/hidden-candidates", visible && access.ProjectCalls() > before,
		map[string]any{"dependency": dependency, "physical_destination": checked.pendingURL, "hidden_ids": hiddenIDs, "answers": answers})
	// A fresh process has no cached successful visibility answer. Its kept answer
	// hides PRIV from alice, which the production client refuses to serve during an
	// outage rather than turning the failed read into an empty terminal page.
	access.SetProjectsDown(true)
	e.enter("private-seed/refusal-broker")
	checked.pendingURL = pendingExtraBroker(t, stack, filepath.Join(stack.inputs, "bin/broker"), settings...)
	e.enter("done")
	before = access.ProjectCalls()
	refused := true
	var refusals []map[string]any
	for _, states := range [][]string{nil, {"pending", "expired"}} {
		status, _, raw := pendingDirect(t, &checked, pendingQuery("alice@example.com", states, "100"))
		var refusal struct {
			Code      string          `json:"code"`
			Pending   json.RawMessage `json:"pending"`
			NextAfter json.RawMessage `json:"next_after"`
		}
		decoded := json.Unmarshal(raw, &refusal) == nil
		empty := len(refusal.Pending) == 0 && len(refusal.NextAfter) == 0
		refused = refused && status == http.StatusInternalServerError && decoded && refusal.Code == "INTERNAL" && empty
		refusals = append(refusals, map[string]any{"states": states, "status": status, "code": refusal.Code, "no_pending_or_cursor": empty})
	}
	e.row(t, "visibility/provider-refusal", refused && access.ProjectCalls() > before,
		map[string]any{"dependency": dependency, "physical_destination": checked.pendingURL, "answers": refusals})
	// The ordinary broker deliberately has no visibility filter. Withdraw the
	// extra candidates through their authentic pod before its remaining readers,
	// especially the approval page's exact 100-shown/151-unshown assertion, run.
	e.enter("private-seed/cancel")
	rows, err := stack.store.Pool.Query(t.Context(), `select id from requests where record_id=any($1::text[])`, hiddenIDs)
	if err != nil {
		t.Fatal("read private candidate request identities")
	}
	var requestIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			t.Fatal("read private candidate request identity")
		}
		requestIDs = append(requestIDs, id)
	}
	readErr := rows.Err()
	rows.Close()
	if readErr != nil || len(requestIDs) != len(hiddenIDs) {
		t.Fatal("private candidate request identities are incomplete")
	}
	for _, id := range requestIDs {
		pods.Cancel(pod, id)
	}
	e.enter("done")
}

func pendingExtract(t *testing.T, path, start, end string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_, rest, found := strings.Cut(string(raw), start)
	body, _, closed := strings.Cut(rest, end)
	if !found || !closed {
		t.Fatal("existing extraction boundary missing: ", path)
	}
	return body
}

func pendingShell(t *testing.T, stack *pendingStack, target string) (string, bool) {
	t.Helper()
	// Match declarations at the line start: listed is also a suffix of await_listed.
	definition := "listed() {" + pendingExtract(t, filepath.Join(stack.root, "packages/envoy/scripts/judge-check.sh"), "\nlisted() {", "\n}") + "\n}"
	getter := "account_get() {" + pendingExtract(t, filepath.Join(stack.root, "packages/envoy/scripts/judge-check.sh"), "\naccount_get() {", "\n}") + "\n}"
	body := getter + "\n" + definition + "\nlisted \"$1\" && listed definitely-absent"
	cmd := exec.CommandContext(t.Context(), "bash", "-c", body, "actual-listed", target)
	cmd.Dir, cmd.Env = stack.root, append(pendingEnv(t), "AGENT_SECRETS_URL="+stack.exports["AGENT_SECRETS_URL"], "AGENT_SECRETS_ACCOUNT_TOKEN_FILE="+stack.exports["AGENT_SECRETS_ACCOUNT_TOKEN_FILE"], "AIRLOCK_APPROVER=alice@example.com")
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err == nil
}

func pendingGuide(t *testing.T, stack *pendingStack, name string) ([]wire.PendingEntry, bool) {
	t.Helper()
	body := pendingExtract(t, filepath.Join(stack.root, "docs/site/src/content/docs/broker/guides", name+".md"), "# pending-pages:start\n", "# pending-pages:end")
	cmd := exec.CommandContext(t.Context(), "bash", "-c", body)
	cmd.Dir, cmd.Env = stack.root, append(pendingEnv(t), "AGENT_SECRETS_URL="+stack.exports["AGENT_SECRETS_URL"], "AGENT_SECRETS_ACCOUNT_TOKEN_FILE="+stack.exports["AGENT_SECRETS_ACCOUNT_TOKEN_FILE"], "AGENT_SECRETS_APPROVER=alice@example.com")
	out, err := cmd.Output()
	if err != nil {
		return nil, false
	}
	decoder := json.NewDecoder(bytes.NewReader(out))
	var entries []wire.PendingEntry
	for {
		var entry wire.PendingEntry
		err := decoder.Decode(&entry)
		if err == io.EOF {
			return entries, true
		}
		if err != nil {
			return entries, false
		}
		entries = append(entries, entry)
	}
}

func pendingSkew(t *testing.T, stack *pendingStack, ids []string, e *pendingEvidence) {
	origin := stack.exports["AGENT_SECRETS_URL"]
	base := pendingExtraBroker(t, stack, filepath.Join(stack.inputs, "bin/baseline-broker"))
	stack.front.mu.Lock()
	stack.front.base = base
	stack.front.mu.Unlock()
	e.row(t, "baseline/identity", base != origin && e.manifest.Baseline != "" && e.manifest.Candidate != "", map[string]any{"physical_destination": base, "public_audience": origin, "baseline": e.manifest.Baseline, "source_parent_commit": e.manifest.Parent, "candidate_sha256": e.manifest.Candidate, "binary": e.manifest.Binaries["baseline-broker"]})
	client := dispatchcipher.New(stack.front.server.URL, stack.exports["AGENT_SECRETS_ACCOUNT_TOKEN_FILE"])
	person := pendingSignIn(t, stack.exports["DISPATCH_URL"], "alice")
	frozenBefore := pendingFrozen(t, stack, ids)
	for _, row := range []struct {
		name, mode   string
		destinations []string
		sizes        []int
	}{
		{"old_complete", "base", []string{base}, []int{251}},
		{"new_new_new", "head", []string{origin, origin, origin}, []int{100, 100, 51}},
		{"new_then_old_complete", "mixed", []string{origin, base}, []int{100, 251}},
	} {
		for _, relay := range []bool{false, true} {
			stack.front.selectMode(row.mode)
			name, status := row.name, 200
			var raw json.RawMessage
			var err error
			if relay {
				name = "dispatch/" + name
				status, raw, err = pendingFetch(t.Context(), person, "GET", stack.exports["DISPATCH_URL"]+"/api/v1/credential-requests?approver=me", "", nil)
			} else {
				raw, _, err = client.Pending(t.Context(), "alice@example.com")
			}
			var answer wire.PendingResponse
			ok := err == nil && status == 200 && json.Unmarshal(raw, &answer) == nil && pendingSame(answer.Pending, ids, origin, row.mode == "head")
			hops := stack.front.observations()
			ok = ok && len(hops) == len(row.destinations)
			for i, hop := range hops {
				if i >= len(row.destinations) {
					ok = false
					continue
				}
				var page wire.PendingResponse
				valid := json.Unmarshal(hop.Answer, &page) == nil
				ok = ok && valid && hop.Status == 200 && hop.Destination == row.destinations[i] && len(page.Pending) == row.sizes[i]
				query, _ := url.ParseQuery(hop.Query)
				ok = ok && query.Get("limit") == "100" && query.Get("approver") == "alice@example.com" && slices.Equal(query["state"], []string{"pending", "expired"})
				if i > 0 {
					ok = ok && query.Get("after") != ""
				}
				if hop.Destination == base {
					ok = ok && page.NextAfter == nil
				} else {
					ok = ok && page.NextAfter != nil
				}
			}
			e.row(t, name, ok, map[string]any{"answer": answer, "hops": hops, "error": err != nil})
		}
	}
	stack.front.selectMode("failure")
	raw, _, err := client.Pending(t.Context(), "alice@example.com")
	e.row(t, "later_failure", err != nil && raw == nil && len(stack.front.observations()) == 2, map[string]any{"partial": raw != nil, "error": err != nil, "hops": stack.front.observations()})
	stack.front.selectMode("failure")
	status, failedBody, failedErr := pendingFetch(t.Context(), person, "GET", stack.exports["DISPATCH_URL"]+"/api/v1/credential-requests?approver=me", "", nil)
	var failedAnswer map[string]json.RawMessage
	validFailure := json.Unmarshal(failedBody, &failedAnswer) == nil
	_, partial := failedAnswer["pending"]
	e.row(t, "dispatch/later_failure", failedErr == nil && status >= 400 && validFailure && !partial && len(stack.front.observations()) == 2, map[string]any{"status": status, "answer": failedAnswer, "hops": stack.front.observations()})
	stack.front.selectMode("cancel")
	ctx, cancel := context.WithCancel(t.Context())
	type result struct {
		raw json.RawMessage
		err error
	}
	finished := make(chan result, 1)
	go func() { raw, _, err := client.Pending(ctx, "alice@example.com"); finished <- result{raw, err} }()
	var answer result
	entered := false
	select {
	case <-stack.front.entered:
		entered = true
		cancel()
		answer = testwait.Receive(t, "cancelled actual client", finished)
	case answer = <-finished:
		cancel()
	case <-t.Context().Done():
		cancel()
		t.Fatal("client cancellation setup incomplete (unjudged)")
	}
	cancelHops := stack.front.observations()
	if entered {
		cancelHops = testwait.Until(t, "router observes continuation cancellation", func() ([]pendingHop, bool) {
			hops := stack.front.observations()
			return hops, len(hops) == 2 && hops[1].Error == "caller cancelled continuation"
		})
	}
	e.row(t, "caller_cancellation", entered && answer.raw == nil && errors.Is(answer.err, context.Canceled), map[string]any{"continuation_entered": entered, "partial": answer.raw != nil, "cancelled": errors.Is(answer.err, context.Canceled), "hops": cancelHops})
	// All compatibility reads above share one immutable database snapshot of ids.
	// Check it before the separate exact-full-terminal corpus is installed.
	var frozen []string
	rows, err := stack.store.Pool.Query(t.Context(), `select id from credential_requests where id=any($1::text[]) order by created_at desc,id desc`, ids)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		frozen = append(frozen, id)
	}
	scanErr := rows.Err()
	rows.Close()
	frozenAfter := pendingFrozen(t, stack, ids)
	e.row(t, "corpus/frozen", scanErr == nil && slices.Equal(frozen, ids) && frozenBefore == frozenAfter, map[string]any{"ids": frozen, "before_sha256": frozenBefore, "after_sha256": frozenAfter})
	// Canonical fixture state only; both real brokers now see the same exactly 100
	// pending records. Cancelled rows are excluded by the ordinary production read.
	if _, err := stack.store.Pool.Exec(t.Context(), `update requests set state='cancelled' where record_id=any($1::text[])`, ids[100:]); err != nil {
		t.Fatal(err)
	}
	stack.front.selectMode("head")
	raw, _, err = client.Pending(t.Context(), "alice@example.com")
	var terminal wire.PendingResponse
	ok := err == nil && json.Unmarshal(raw, &terminal) == nil && pendingSame(terminal.Pending, ids[:100], origin, true)
	hops := stack.front.observations()
	var page wire.PendingResponse
	ok = ok && len(hops) == 1
	if len(hops) == 1 {
		ok = ok && json.Unmarshal(hops[0].Answer, &page) == nil && page.NextAfter != nil && *page.NextAfter == "" && len(page.Pending) == 100
	}
	e.row(t, "full_terminal_100", ok, map[string]any{"answer": terminal, "hops": hops})
}

func pendingBrowser(t *testing.T, stack *pendingStack, ids []string, e *pendingEvidence, capture string) {
	t.Helper()
	// Start only the existing fake broker transport, never a second actual broker,
	// issuer or Dispatch. The real browser uses this driver's already-running stack.
	cmd := exec.Command("bun", filepath.Join(stack.root, "packages/dispatch/e2e/fake-broker.ts"))
	cmd.Dir, cmd.Env = filepath.Join(stack.root, "packages/dispatch"), pendingEnv(t)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	fake := cmdtest.Start(t, "existing fake pending transport", cmd)
	pendingStopGroup(t, fake, cmd, stack.unjudged)
	fakeURL := testwait.Until(t, "existing fake broker's actual bound address", func() (string, bool) {
		select {
		case <-fake.Exited:
			t.Fatal("fake transport failed before readiness (unjudged)")
		default:
		}
		for line := range strings.Lines(fake.Output.String()) {
			if value, ok := strings.CutPrefix(line, "fake broker listener on "); ok {
				return "http://" + strings.TrimSpace(value), true
			}
		}
		return "", false
	})
	// Seed the existing fixture with the actual safe row fields. The real mode
	// bypasses this fixture entirely and forwards HTTP to the head process.
	// Read actual explicit pages independently of Client.Pending, so neither a
	// truncated client nor a capped legacy/in-process control shrinks this corpus.
	rows, _, valid := pendingWalk(t, stack, "alice@example.com", []string{"pending", "expired"}, "100")
	if !valid || !pendingSame(rows, ids, stack.exports["AGENT_SECRETS_URL"], true) {
		t.Fatal("actual browser corpus preparation incomplete (unjudged)")
	}
	var seed []map[string]any
	for _, row := range rows {
		raw, _ := json.Marshal(row)
		var item map[string]any
		if json.Unmarshal(raw, &item) != nil {
			t.Fatal("encode actual safe browser row")
		}
		item["approver"] = "alice@example.com"
		seed = append(seed, item)
	}
	body, _ := json.Marshal(seed)
	status, _, err := pendingFetch(t.Context(), http.DefaultClient, "PUT", fakeURL+"/__fixture/pending", "", bytes.NewReader(body))
	if err != nil || status != 200 {
		t.Fatal("existing fake transport seeding failed")
	}
	stack.front.mu.Lock()
	stack.front.fake, stack.front.browser = fakeURL, true
	stack.front.mu.Unlock()
	defer func() {
		stack.front.mu.Lock()
		stack.front.browser = false
		stack.front.mu.Unlock()
		stack.front.selectMode("head")
	}()
	type seeded struct {
		RecordID   string `json:"record_id"`
		ApproveURL string `json:"approve_url"`
		RequestID  string `json:"request_id"`
	}
	requestIDs := map[string]string{}
	idRows, readErr := stack.store.Pool.Query(t.Context(), `select record_id,id from requests where record_id=any($1::text[])`, ids)
	if readErr != nil {
		t.Fatal("read authentic browser request identities")
	}
	defer idRows.Close()
	for idRows.Next() {
		var recordID, requestID string
		if err := idRows.Scan(&recordID, &requestID); err != nil {
			t.Fatal(err)
		}
		requestIDs[recordID] = requestID
	}
	idErr := idRows.Err()
	idRows.Close()
	if idErr != nil || len(requestIDs) != 251 {
		t.Fatal("browser canonical request identities are incomplete")
	}
	var requests []seeded
	for _, id := range ids {
		requests = append(requests, seeded{id, stack.exports["AGENT_SECRETS_URL"] + "/approve/" + id, requestIDs[id]})
	}
	// The Inbox assertion runs the installed dispatch command that pendingLoadInputs
	// verified before the stack started, never the repository entry. Its child restores
	// the driver's validated PATH from this private input even if Playwright changes PATH.
	cli := filepath.Join(stack.inputs, pendingCLIWrapper)
	input := filepath.Join(t.TempDir(), "browser.json")
	pendingJSON(t, input, map[string]any{"driver": "hotreadsprocess", "control_url": stack.front.server.URL, "requests": requests, "dispatch_url": stack.exports["DISPATCH_URL"], "broker_url": stack.exports["AGENT_SECRETS_URL"], "dispatch_cli": cli, "dispatch_cli_path": os.Getenv("PATH")})
	browserOut := filepath.Join(capture, "browser")
	if err := os.MkdirAll(browserOut, 0o700); err != nil {
		t.Fatal(err)
	}
	privateOutput := filepath.Join(t.TempDir(), "test-results")
	browser := exec.CommandContext(t.Context(), "bun", "x", "--no-install", "playwright", "test", "--config", "e2e/playwright.config.ts", "--project=chromium", "--workers=1", "e2e/broker-approval.e2e.ts", "--grep", "complete pending traversal preserves 251 requests", "--output", privateOutput, "--trace=off", "--retries=0", "--reporter=json")
	brokerURL, _ := url.Parse(stack.exports["AGENT_SECRETS_URL"])
	issuerURL, _ := url.Parse(stack.exports["DEV_STACK_ISSUER_URL"])
	browser.Dir = filepath.Join(stack.root, "packages/dispatch")
	browser.Env = append(pendingEnv(t), "DISPATCH_E2E_REUSE_SERVERS=1", "PLAYWRIGHT_BASE_URL="+stack.exports["DISPATCH_URL"],
		"DISPATCH_E2E_AGENT_SECRETS_URL="+stack.exports["AGENT_SECRETS_URL"], "DISPATCH_E2E_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="+stack.exports["AGENT_SECRETS_ACCOUNT_TOKEN_FILE"],
		"REAL_BROKER_PORT="+brokerURL.Port(), "DEV_OIDC_ISSUER_PORT="+issuerURL.Port(), "DISPATCH_E2E_PENDING_PROCESS_INPUT="+input,
		"DISPATCH_E2E_PENDING_PROCESS_RESULT="+filepath.Join(browserOut, "assertions.json"),
		"PLAYWRIGHT_JSON_OUTPUT_FILE="+filepath.Join(filepath.Dir(privateOutput), "playwright.json"))
	// Unrestricted child output is discarded. Only safe caller JSON, required
	// terminal assertions and screenshots are retained; traces are disabled.
	browser.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	browser.Cancel = func() error { return syscall.Kill(-browser.Process.Pid, syscall.SIGTERM) }
	browser.WaitDelay = stopGrace
	browser.Stdout, browser.Stderr = io.Discard, io.Discard
	err = browser.Run()
	var result struct {
		Verdict    string `json:"verdict"`
		Assertions []struct {
			ID      string `json:"id"`
			Verdict string `json:"verdict"`
		} `json:"assertions"`
	}
	resultRaw, readErr := os.ReadFile(filepath.Join(browserOut, "assertions.json"))
	decoded := readErr == nil && json.Unmarshal(resultRaw, &result) == nil
	required := []string{"fake/ids-urls", "fake/needs-you", "real/ids-urls", "real/needs-you", "envoy/credentialPending-inbox", "approval/100-151-current-once"}
	artifacts := pendingBrowserArtifacts(t, privateOutput, browserOut)
	terminal := artifacts && decoded && (result.Verdict == "PASS" || result.Verdict == "FAIL") && len(result.Assertions) == len(required)
	for i, row := range result.Assertions {
		if i >= len(required) || row.ID != required[i] || row.Verdict != "PASS" && row.Verdict != "FAIL" {
			terminal = false
		}
	}
	assertionFailure := false
	for _, row := range result.Assertions {
		assertionFailure = assertionFailure || row.Verdict == "FAIL"
	}
	terminal = terminal && (result.Verdict == "FAIL") == assertionFailure
	var failedIDs []string
	for _, row := range result.Assertions {
		if row.Verdict == "FAIL" {
			failedIDs = append(failedIDs, row.ID)
		}
	}
	terminal = terminal && pendingBrowserReport(t, filepath.Join(filepath.Dir(privateOutput), "playwright.json"), failedIDs)
	if !terminal {
		e.unknown(t, "browser/required-row", map[string]any{"command": browser.Args, "dispatch_cli": cli, "terminal": result, "result_present": decoded, "artifacts_complete": artifacts, "process_exited_zero": err == nil})
		return
	}
	failed := result.Verdict == "FAIL"
	consistent := err == nil && !failed || err != nil && failed
	if !consistent {
		e.unknown(t, "browser/required-row", "browser exit and measured terminal verdict disagree")
		return
	}
	e.row(t, "browser/required-row", true, map[string]any{"command": browser.Args, "dispatch_cli": cli, "terminal": result, "process_exited_zero": err == nil, "trace": "off: traces can contain authentication headers"})
	for _, row := range result.Assertions {
		e.row(t, "browser/"+row.ID, row.Verdict == "PASS", map[string]string{"result": "browser/assertions.json"})
	}
}

// Keep only named screenshots and projected caller JSON. Playwright diagnostics,
// snapshots and unrestricted command output remain private and are removed at teardown.
func pendingBrowserArtifacts(t *testing.T, from, to string) bool {
	t.Helper()
	required := []string{"pending-fake.png", "pending-real.png", "approval-100-151.png",
		"pending-fake.json", "pending-real.json", "installed-envoy-inbox.json"}
	seen := map[string]bool{}
	err := filepath.WalkDir(from, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !slices.Contains(required, entry.Name()) {
			return nil
		}
		if !entry.Type().IsRegular() || seen[entry.Name()] {
			return errors.New("duplicate or non-regular browser artifact")
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if len(raw) == 0 {
			return errors.New("empty browser artifact")
		}
		if err := os.WriteFile(filepath.Join(to, entry.Name()), raw, 0o600); err != nil {
			return err
		}
		seen[entry.Name()] = true
		return nil
	})
	return err == nil && len(seen) == len(required)
}

// Native Playwright results rule out skips, retries, worker/global errors and
// unrelated row failures after the row wrote its own terminal assertion event.
// Raw errors and their attached diagnostics never leave the private run directory.
func pendingBrowserReport(t *testing.T, path string, failedIDs []string) bool {
	t.Helper()
	type result struct {
		Status string `json:"status"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	type suite struct {
		Suites []suite `json:"suites"`
		Specs  []struct {
			Title string `json:"title"`
			Tests []struct {
				ExpectedStatus string   `json:"expectedStatus"`
				Results        []result `json:"results"`
			} `json:"tests"`
		} `json:"specs"`
	}
	var report struct {
		Suites []suite                                            `json:"suites"`
		Errors []json.RawMessage                                  `json:"errors"`
		Stats  struct{ Expected, Unexpected, Flaky, Skipped int } `json:"stats"`
	}
	raw, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, &report) != nil || len(report.Errors) != 0 || report.Stats.Flaky != 0 || report.Stats.Skipped != 0 {
		return false
	}
	status := "passed"
	if len(failedIDs) == 0 {
		if report.Stats.Expected != 1 || report.Stats.Unexpected != 0 {
			return false
		}
	} else {
		status = "failed"
		if report.Stats.Expected != 0 || report.Stats.Unexpected != 1 {
			return false
		}
	}
	count, valid := 0, true
	var visit func([]suite)
	visit = func(suites []suite) {
		for _, suite := range suites {
			visit(suite.Suites)
			for _, spec := range suite.Specs {
				for _, test := range spec.Tests {
					count++
					if spec.Title != "complete pending traversal preserves 251 requests" || test.ExpectedStatus != "passed" || len(test.Results) != 1 {
						valid = false
						continue
					}
					result := test.Results[0]
					if result.Status != status || len(result.Errors) != len(failedIDs) {
						valid = false
						continue
					}
					for i, id := range failedIDs {
						valid = valid && strings.Contains(result.Errors[i].Message, id)
					}
				}
			}
		}
	}
	visit(report.Suites)
	return valid && count == 1
}

func pendingSizes(t *testing.T, stack *pendingStack, ids []string, e *pendingEvidence) {
	t.Helper()
	ok := true
	unmarkedOK := true
	var unmarked []map[string]any
	type sizeAnswer struct {
		Count  int                    `json:"count"`
		Limit  string                 `json:"requested_limit"`
		States []string               `json:"states"`
		Pages  []wire.PendingResponse `json:"pages"`
	}
	var observed []sizeAnswer
	for _, count := range []int{0, 1, 99, 100, 101, 251} {
		if _, err := stack.store.Pool.Exec(t.Context(), `update requests set state=case when record_id=any($1::text[]) then 'pending' else 'cancelled' end where record_id=any($2::text[])`, ids[:count], ids); err != nil {
			t.Fatal("set canonical size fixture")
		}
		for _, states := range [][]string{nil, {"pending", "expired"}} {
			status, answer, raw := pendingDirect(t, stack, pendingQuery("alice@example.com", states, ""))
			valid := false
			if count <= 100 {
				var fields map[string]json.RawMessage
				decoded := json.Unmarshal(raw, &fields) == nil
				_, cursor := fields["next_after"]
				valid = status == 200 && decoded && !cursor && answer.NextAfter == nil &&
					pendingSame(answer.Pending, ids[:count], stack.exports["AGENT_SECRETS_URL"], true)
			} else {
				valid = pendingPagingRequired(status, raw)
			}
			unmarkedOK = unmarkedOK && valid
			unmarked = append(unmarked, map[string]any{"count": count, "states": states, "status": status, "answer": answer, "valid": valid})
		}
		for _, limit := range []string{"0", "1000"} {
			for _, states := range [][]string{nil, {"pending", "expired"}} {
				all, pages, complete := pendingWalk(t, stack, "alice@example.com", states, limit)
				ok = ok && complete && pendingSame(all, ids[:count], stack.exports["AGENT_SECRETS_URL"], true)
				if count == 100 {
					ok = ok && len(pages) == 1 && pages[0].NextAfter != nil && *pages[0].NextAfter == ""
				}
				observed = append(observed, sizeAnswer{count, limit, states, pages})
			}
		}
	}
	e.row(t, "explicit/sizes", ok, observed)
	e.row(t, "legacy/sizes", unmarkedOK, unmarked)
}
