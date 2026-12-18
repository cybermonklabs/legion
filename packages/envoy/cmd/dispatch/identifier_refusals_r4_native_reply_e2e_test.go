//go:build e2e

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/testnatsstream"
)

func init() {
	registerR4Case(r4Case{
		Name:  "target-read/reply-role-holder",
		PRow:  "P03",
		DRows: []string{"D05"},
		Run:   r4NativeCaseTargetReadReplyRoleHolder,
	})
	registerR4Case(r4Case{
		Name:  "native/slot-d/role-publish-attempt",
		PRow:  "P03",
		DRows: []string{"D05", "D33"},
		Run:   r4NativeCaseSlotDRolePublishAttempt,
	})
}

// r4NativePostKind is one of the two posts Dispatch delivers to a role through publishForRole: a
// comment's mention and a targeted message, with the attempt table, receipt and reply route of each.
type r4NativePostKind struct {
	name, path, table, idColumn, receipt, reply, source string
}

var r4NativePostKinds = []r4NativePostKind{
	{name: "comment", path: "comments", table: "comment_deliveries", idColumn: "comment_id", receipt: "comment.delivery", reply: "/api/v1/comments/%s/reply", source: "comments.id"},
	{name: "message", path: "messages", table: "message_deliveries", idColumn: "message_id", receipt: "message.delivery", reply: "/api/v1/messages/%s/reply", source: "messages.id"},
}

// r4NativeRoleClaimRead matches the listener's bus read of role's claim record
// (store.Registry.RoleClaim): a direct get of its key, or a stream message get of the key's last
// value. Every resolution of the role's holder makes it before it reads the holder's session.
func r4NativeRoleClaimRead(role string) func(subject string, payload []byte) bool {
	key := "$KV.envoy_roles." + role
	return func(subject string, payload []byte) bool {
		if subject == "$JS.API.DIRECT.GET.KV_envoy_roles."+key {
			return true
		}
		if subject != "$JS.API.STREAM.MSG.GET.KV_envoy_roles" {
			return false
		}
		var req struct {
			LastBySubj string `json:"last_by_subj"`
		}
		return json.Unmarshal(payload, &req) == nil && req.LastBySubj == key
	}
}

// r4NativeReadRefreshFailed reports whether text carries the listener's failed session read of a
// role's holder (session.SessionRegistry.Refresh, under roles.ReadError) on a bus that was already
// reconnecting, rather than a read the cut overtook, which ends on a bare deadline.
func r4NativeReadRefreshFailed(text string) bool {
	return strings.Contains(text, "read role holder session: read session ") &&
		strings.Contains(text, " from the bucket: bus: NATS is reconnecting:")
}

// r4NativeRoleRig is one build's stack for a role case, with role's claim naming holder, and what
// its fault proxy does with the listener calls Dispatch makes for that role.
type r4NativeRoleRig struct {
	eph    *r4NativeEphemeralStack
	role   string
	holder string
	issue  string

	mu sync.Mutex
	// answering adds answering to the listener's 404 of a role read, which sends Dispatch's
	// delivery to publishForRole (unheldRoleTarget): no Legion project answers for the role on
	// these stacks, so this is staged as native/slot-d/publish's Dispatch subcase stages it.
	answering bool
	// The listener's bus is cut after the claim read of the cutOnRead-th role read since arm, or
	// of the next publish when cutOnPublish is set.
	cutOnRead    int
	cutOnPublish bool
	// native404, when set, answers each publish in place of the listener.
	native404 []byte
	reads     int
	publishes int
	fired     <-chan struct{}
}

// r4NativeStartRoleRig starts build input's stack for a role case under name: its own NATS, its
// listener's bus behind the proxy a case cuts (Probes.ListenerNATS), role's claim naming holder,
// and an issue. The delivery sweep is held off so that no sweep send claims an attempt the case
// compares, and the take-over window is shorter than the first retry's wait, so Dispatch tries a
// failed publish once (retryableDeliveryFailure).
func r4NativeStartRoleRig(t *testing.T, h *identifierRefusalsHarness, name string, input identifierRoleInput, role, holder string) *r4NativeRoleRig {
	t.Helper()
	_, directNATS := testnats.Start(t)
	bustest.ProvisionStream(t, []string{directNATS}, testnatsstream.Settings{})
	bustest.ProvisionURL(t, directNATS, 1)
	eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
		Role:    name,
		Input:   input,
		Rig:     h.Rig,
		NATSURL: directNATS,
		ExtraEnv: map[string]string{
			"DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW":   "200ms",
			"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": "1h",
		},
	})
	rr := &r4NativeRoleRig{eph: eph, role: role, holder: holder}
	rr.putClaim(t)
	rr.issue = r4NativeCreateIssue(t, eph.Stack, "R4 role case")
	eph.ListenerProxy.SetIntercept(rr.intercept)
	return rr
}

func (rr *r4NativeRoleRig) putClaim(t *testing.T) {
	t.Helper()
	r4NativePutKVJSON(t, rr.eph.Stack.Probes.NATSJetStream, "envoy_roles", rr.role, map[string]any{
		"holder_session_id":   rr.holder,
		"claimed_at":          time.Now().UnixMilli(),
		"previous_session_id": "",
	})
}

func (rr *r4NativeRoleRig) setAnswering(answering bool) {
	rr.mu.Lock()
	rr.answering = answering
	rr.mu.Unlock()
}

func (rr *r4NativeRoleRig) setNative404(body []byte) {
	rr.mu.Lock()
	rr.native404 = body
	rr.mu.Unlock()
}

// arm starts a count of the role reads and publishes Dispatch makes, cutting the listener's bus
// after the claim read of role read cutOnRead (none for 0), or of the next publish.
func (rr *r4NativeRoleRig) arm(cutOnRead int, cutOnPublish bool) {
	rr.mu.Lock()
	defer rr.mu.Unlock()
	rr.reads, rr.publishes, rr.fired = 0, 0, nil
	rr.cutOnRead, rr.cutOnPublish = cutOnRead, cutOnPublish
}

// counts is the role reads and publishes Dispatch made since arm, and whether the cut fired.
func (rr *r4NativeRoleRig) counts() (reads, publishes int, cut bool) {
	rr.mu.Lock()
	reads, publishes, fired := rr.reads, rr.publishes, rr.fired
	rr.mu.Unlock()
	if fired != nil {
		select {
		case <-fired:
			cut = true
		default:
		}
	}
	return reads, publishes, cut
}

// intercept runs on the fault proxy's goroutine, so it reports a failed listener call as a 502 to
// Dispatch rather than failing the test there.
func (rr *r4NativeRoleRig) intercept(w http.ResponseWriter, r *http.Request) bool {
	s := rr.eph.Stack
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/"+rr.role:
		rr.mu.Lock()
		rr.reads++
		if rr.reads == rr.cutOnRead {
			rr.fired = s.Probes.ListenerNATS.ArmCutAfter(r4NativeRoleClaimRead(rr.role), 1)
		}
		answering := rr.answering
		rr.mu.Unlock()
		if !answering {
			return false
		}
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, s.Listener.url(r.URL.RequestURI()), nil)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return true
		}
		req.Header.Set("Authorization", "Bearer "+idRefListenerAPIToken)
		resp, err := s.DirectHTTP.Do(req)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return true
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return true
		}
		if resp.StatusCode == http.StatusNotFound {
			var refusal map[string]any
			if json.Unmarshal(body, &refusal) == nil {
				refusal["answering"] = true
				body, _ = json.Marshal(refusal)
			}
		}
		maps.Copy(w.Header(), resp.Header)
		w.Header().Del("Content-Length")
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(body)
		return true
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/publish":
		rr.mu.Lock()
		rr.publishes++
		if rr.cutOnPublish {
			rr.cutOnPublish = false
			rr.fired = s.Probes.ListenerNATS.ArmCutAfter(r4NativeRoleClaimRead(rr.role), 1)
		}
		native404 := rr.native404
		rr.mu.Unlock()
		if native404 == nil {
			return false
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write(native404)
		return true
	}
	return false
}

// reconnect restores the listener's bus and waits until its read of the role answers from the bus
// again: the lapsed holder's 404, not the 503 of a read that did not answer.
func (rr *r4NativeRoleRig) reconnect(t *testing.T) {
	t.Helper()
	s := rr.eph.Stack
	s.Probes.ListenerNATS.Restore()
	r4NativeWaitUntil(t, 10*time.Second, s.Role+" listener reads role "+rr.role+" from its bus again", func() bool {
		ans := r4NativeListenerCall(t, s.DirectHTTP, http.MethodGet, s.Listener.url("/v1/roles/"+rr.role), idRefListenerAPIToken, nil)
		return ans.status == http.StatusNotFound || ans.status == http.StatusOK
	})
}

// post posts kind on rr's issue to rr's role in aside mode, as a person, and returns the post's id
// and the Dispatch lines its request logged.
func (rr *r4NativeRoleRig) post(t *testing.T, h *identifierRefusalsHarness, kind r4NativePostKind, text string) (string, []string) {
	t.Helper()
	s := rr.eph.Stack
	body := map[string]any{"body": text, "delivery": "aside"}
	if kind.name == "comment" {
		body["mentions"] = []map[string]any{{"target": "role:" + rr.role}}
	} else {
		body["target"] = "role:" + rr.role
	}
	encoded, _ := json.Marshal(body)
	ans, _, lines := s.sendBuilt(t, identifierBuiltRequest{
		Method:     http.MethodPost,
		Path:       "/api/v1/issues/" + rr.issue + "/" + kind.path,
		Body:       string(encoded),
		Credential: credPersonCookie,
		UserAgent:  h.nextUserAgent("r4-role-" + kind.name + "-" + s.Role),
	})
	if ans.status != http.StatusCreated {
		t.Fatalf("%s create %s to role %s status=%d", s.Role, kind.name, rr.role, ans.status)
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.ID == "" {
		t.Fatalf("%s decode created %s id: err=%v", s.Role, kind.name, err)
	}
	return out.ID, lines
}

// settled waits for attempt 1 of kind's post id to leave pending, and returns its state, session
// and error.
func (rr *r4NativeRoleRig) settled(t *testing.T, kind r4NativePostKind, id string) (state, session, failure string) {
	t.Helper()
	s := rr.eph.Stack
	query := fmt.Sprintf(`SELECT state, coalesce(session_id, ''), coalesce(error, '') FROM %s WHERE %s = $1 AND attempt = 1`, kind.table, kind.idColumn)
	r4NativeWaitUntil(t, 20*time.Second, s.Role+" "+kind.name+" attempt 1 settles", func() bool {
		return s.Pool.QueryRow(context.Background(), query, id).Scan(&state, &session, &failure) == nil && state != "pending"
	})
	return state, session, failure
}

// receiptError is the payload.error of the first receipt of kind's post id.
func (rr *r4NativeRoleRig) receiptError(t *testing.T, kind r4NativePostKind, id string) string {
	t.Helper()
	s := rr.eph.Stack
	var got *string
	r4NativeWaitUntil(t, 10*time.Second, s.Role+" "+kind.receipt+" payload.error", func() bool {
		return s.Pool.QueryRow(context.Background(),
			`SELECT payload->>'error' FROM events WHERE type = $1 AND payload->>$2 = $3 ORDER BY id ASC LIMIT 1`,
			kind.receipt, kind.idColumn, id).Scan(&got) == nil && got != nil && *got != ""
	})
	return *got
}

// slotDRefusal is the 404 rr's own listener answers a publish to rr's role that asks for no keep:
// its slot D refusal of the role's lapsed holder (roleHolderRefusal). A native listener answers
// Dispatch's own publish this 404 only when its keep fails, so each build's case replays its own
// listener's refusal to its Dispatch, as native/slot-d/publish's Dispatch subcase does.
func (rr *r4NativeRoleRig) slotDRefusal(t *testing.T) []byte {
	t.Helper()
	s := rr.eph.Stack
	keepFalse := false
	ans := r4NativeListenerCall(t, s.DirectHTTP, http.MethodPost, s.Listener.url("/v1/messages/publish"), idRefListenerAPIToken, map[string]any{
		"source":  "envoy",
		"topic":   "notifications.role." + rr.role,
		"message": "slot D refusal of the role's lapsed holder",
		"keep":    &keepFalse,
	})
	if ans.status != http.StatusNotFound {
		t.Fatalf("%s listener publish to role %s with keep:false status=%d, want 404", s.Role, rr.role, ans.status)
	}
	return ans.body
}

// r4NativeRequestKeyRows counts the request_keys rows that hold key.
func r4NativeRequestKeyRows(t *testing.T, s *identifierRoleStack, key string) int64 {
	t.Helper()
	var n int64
	if err := s.Pool.QueryRow(context.Background(), `SELECT count(*) FROM request_keys WHERE idempotency_key = $1`, key).Scan(&n); err != nil {
		t.Fatalf("%s count request_keys rows of %s: %v", s.Role, key, err)
	}
	return n
}

// r4NativeServed is an answer's status, code and error as a case records it beside the other
// builds': an error that holds a lone CR by its digest and length alone, any other in full too.
func r4NativeServed(ans identifierObservedAnswer) string {
	var body struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(ans.Body, &body)
	served := fmt.Sprintf("status=%d code=%q error_sha256=%s error_len=%d", ans.Status, body.Code, sha256HexString(body.Error)[:16], len(body.Error))
	if r4NativeHoldsLoneCR(body.Error) {
		return served + " error=(holds a lone carriage return)"
	}
	return served + fmt.Sprintf(" error=%q", body.Error)
}

func r4NativeCaseTargetReadReplyRoleHolder(t *testing.T, h *identifierRefusalsHarness) {
	for _, form := range r4NativeIdentifierForms("TRRPL") {
		t.Run(form.name, func(t *testing.T) { r4NativeTargetReadReplyRoleHolderForm(t, h, form) })
	}
}

// r4NativeReplySide is what one build served the reply routes of one role case, by reply
// (<post kind>_reply), with the ids of the posts they answered and the Idempotency-Key each reply's
// counted try sent, which its answer names back.
type r4NativeReplySide struct {
	role     string
	absent   bool
	ids      map[string]string
	keys     map[string]string
	answers  map[string]identifierObservedAnswer
	lines    map[string][]string
	reqLogs  map[string]r4OutputsRequestLog
	logs     map[string]r4NativeLogs
	probes   map[string]int64
	attempts r4NativeAttemptSet
	window   identifierTimeWindow
}

func (side r4NativeReplySide) observation() r4Observation {
	obs := r4Observation{Role: side.role, Answers: side.answers, Probes: side.probes, Window: side.window}
	r4OutputsObserveRequestLogs(&obs, side.reqLogs)
	return obs
}

// r4NativeReplyBinder binds the comment and message ids left's and right's replies name, and the
// Idempotency-Key each side's counted try sent: a missed try is retried under a key of its own, so
// the two sides' counted tries can differ.
func r4NativeReplyBinder(t *testing.T, left, right r4NativeReplySide) *identifierIDBinder {
	t.Helper()
	binder := newIdentifierIDBinder()
	for _, kind := range r4NativePostKinds {
		if err := binder.BindPair(left.ids[kind.name], right.ids[kind.name], kind.source); err != nil {
			t.Fatalf("bind %s: %v", kind.source, err)
		}
		name := kind.name + "_reply"
		if err := binder.BindPair(left.keys[name], right.keys[name], name+" request Idempotency-Key"); err != nil {
			t.Fatalf("bind %s's Idempotency-Key: %v", name, err)
		}
	}
	return binder
}

// r4NativeReplyReadRefresh reports whether a reply's answer is keptRoleHolder's 503 for the read
// this case targets: the listener's role read failing in Refresh on a reconnecting bus. The reply's
// earlier role read (lookUpRoleHolderReply) answers a failure in words of its own.
func r4NativeReplyReadRefresh(t *testing.T, ans httpAnswer) bool {
	t.Helper()
	code, msg := r4NativeJSONErrorField(t, ans.body)
	return ans.status == http.StatusServiceUnavailable && code == "ENVOY_UNAVAILABLE" &&
		!strings.HasPrefix(msg, "the Envoy listener did not say who holds ") && r4NativeReadRefreshFailed(msg)
}

// r4NativeReplyHolderChecks is what H's answer to a reply whose kept-role holder read failed must
// hold: the 503 ENVOY_UNAVAILABLE whose error names the failed session read with the holder as R4
// shows it (form.shown), and holds no lone CR and no part of a lone-CR holder.
func r4NativeReplyHolderChecks(form r4NativeIdentifierForm, ans identifierObservedAnswer) []string {
	var problems []string
	if ans.Status != http.StatusServiceUnavailable {
		problems = append(problems, fmt.Sprintf("status=%d, want 503", ans.Status))
	}
	var body struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(ans.Body, &body); err != nil {
		return append(problems, fmt.Sprintf("refusal body does not decode: %v", err))
	}
	if body.Code != "ENVOY_UNAVAILABLE" {
		problems = append(problems, fmt.Sprintf("code=%q, want ENVOY_UNAVAILABLE", body.Code))
	}
	if !strings.Contains(body.Error, "read role holder session: read session "+form.shown()+" from the bucket: bus: NATS is reconnecting:") {
		problems = append(problems, "error does not name the failed session read of the holder as R4 shows it")
	}
	if r4NativeHoldsLoneCR(form.value) && (r4NativeHoldsLoneCR(body.Error) || strings.Contains(body.Error, form.left) || strings.Contains(body.Error, form.right)) {
		problems = append(problems, fmt.Sprintf("error holds a lone CR or a part of the lone-CR holder (sha256=%s len=%d)", sha256HexString(body.Error)[:16], len(body.Error)))
	}
	return problems
}

// r4NativeReplyWithError is ans with its refusal's error replaced by text, for a control to check.
func r4NativeReplyWithError(ans identifierObservedAnswer, text string) identifierObservedAnswer {
	var body map[string]any
	if json.Unmarshal(ans.Body, &body) != nil || body == nil {
		body = map[string]any{}
	}
	body["error"] = text
	ans.Body, _ = json.Marshal(body)
	return ans
}

// r4NativeReplyByteChanged is obs with one byte of answer's error changed outside the holder: the
// f of the "from the bucket" that follows the holder's slot. The body keeps its length, so its
// Content-Length and its access line's bytes still bind.
func r4NativeReplyByteChanged(obs r4Observation, answer string) (r4Observation, bool) {
	ans := obs.Answers[answer]
	body := bytes.Replace(ans.Body, []byte(" from the bucket:"), []byte(" From the bucket:"), 1)
	if bytes.Equal(body, ans.Body) {
		return obs, false
	}
	ans.Body = body
	obs.Answers = maps.Clone(obs.Answers)
	obs.Answers[answer] = ans
	return obs, true
}

func r4NativeTargetReadReplyRoleHolderForm(t *testing.T, h *identifierRefusalsHarness, form r4NativeIdentifierForm) {
	const (
		caseID  = "r4/target-read/reply-role-holder"
		role    = "r4-d05-reply-role"
		replier = "r4-d05-replier"
	)
	holderID := form.value
	tokens := []identifierSideTokenPair{{FieldID: "holder_session_id", Left: form.left, Right: form.right}}
	complete := h.Inputs.Mode == idRefModeComplete

	probe := func(t *testing.T, side string, input identifierRoleInput) r4NativeReplySide {
		t.Helper()
		rr := r4NativeStartRoleRig(t, h, side+"-d05-reply", input, role, holderID)
		defer rr.eph.stop(t)
		s := rr.eph.Stack
		out := r4NativeReplySide{
			role: side, ids: map[string]string{}, keys: map[string]string{}, answers: map[string]identifierObservedAnswer{},
			lines: map[string][]string{}, reqLogs: map[string]r4OutputsRequestLog{},
			logs: map[string]r4NativeLogs{}, probes: map[string]int64{},
		}
		start := time.Now().UTC()
		sendsBefore := s.Probes.ListenerProxy.sendRequests.Load()

		rr.setAnswering(true)
		kept := true
		var states []string
		posts := map[string]*identifierRequestEffectDelta{}
		for _, kind := range r4NativePostKinds {
			window := beginR4Window(t, s.Pool, side+" role post")
			id, _ := rr.post(t, h, kind, "kept for the role's next holder")
			state, session, _ := rr.settled(t, kind, id)
			posts[kind.name] = r4WindowRoute(window.end(t), http.MethodPost, "/api/v1/issues/"+rr.issue+"/"+kind.path)
			out.ids[kind.name] = id
			states = append(states, fmt.Sprintf("%s=%s", kind.name, state))
			kept = kept && state == "queued" && session == ""
		}
		rr.setAnswering(false)
		if !kept && side != "W" {
			t.Fatalf("%s recorded no attempt kept for role %s on both posts (%s)", side, role, strings.Join(states, " "))
		}

		// A reply to a kept attempt reads the role twice before its transaction: lookUpRoleHolderReply's
		// read answers, and keptRoleHolder's, the second, is the target read.
		cutOnRead, tries := 2, 10
		if !kept {
			cutOnRead, tries = 0, 1
		}
		for _, kind := range r4NativePostKinds {
			name := kind.name + "_reply"
			for try := range tries {
				rr.reconnect(t)
				rr.arm(cutOnRead, false)
				mark := r4NativeLogMarkOf(s)
				key := fmt.Sprintf("r4-d05-%s-%s-%d", name, form.name, try)
				body, _ := json.Marshal(map[string]any{
					"actor":   map[string]string{"kind": "session", "id": replier},
					"attempt": 1,
					"body":    "reply to the attempt kept for the role",
				})
				req := identifierBuiltRequest{
					Method:         http.MethodPost,
					Path:           fmt.Sprintf(kind.reply, out.ids[kind.name]),
					Body:           string(body),
					Credential:     credSharedAgent,
					UserAgent:      h.nextUserAgent("d05-" + name + "-" + side),
					IdempotencyKey: key,
				}
				ans, observed, lines, reqLog := r4OutputsSendLogged(t, s, req)
				observed.Sent = s.sentRequest(req, "/api/v1/"+kind.path+"/{id}/reply")
				reads, _, cut := rr.counts()
				if kept && !(cut && reads == 2 && r4NativeReplyReadRefresh(t, ans)) {
					code, _ := r4NativeJSONErrorField(t, ans.body)
					t.Logf("%s %s/%s try %d missed the target read (status=%d code=%q role_reads=%d cut=%v); trying again",
						side, form.name, name, try, ans.status, code, reads, cut)
					continue
				}
				out.answers[name], out.lines[name], out.reqLogs[name] = observed, lines, reqLog
				out.keys[name] = key
				out.logs[name] = mark.collect(t, nil, r4NativeLogRoleLines(role)...)
				out.probes["role_reads/"+name] = int64(reads)
				out.probes["request_keys/"+name] = r4NativeRequestKeyRows(t, s, key)
				break
			}
			if _, ok := out.answers[name]; !ok {
				t.Fatalf("%s %s/%s: no try of %d failed keptRoleHolder's role read in Refresh on a reconnecting bus", side, form.name, name, tries)
			}
		}
		s.Probes.ListenerNATS.Restore()
		out.attempts = r4NativeCaptureAttemptSet(t, s, out.ids["comment"], out.ids["message"], start, sendsBefore)
		for kind, effects := range posts {
			r4ObserveWindow(&out.attempts.obs, "post_"+kind, effects)
		}
		out.window = identifierTimeWindow{Start: start, End: time.Now().UTC()}
		if !kept {
			out.absent = true
			for _, kind := range r4NativePostKinds {
				name := kind.name + "_reply"
				t.Logf("w-absent: %s/%s/%s W kept no attempt for the role (%s), so its reply reads no kept-role holder: W predates publishForRole and keptRoleHolder (internal/dispatch/api/comment_delivery.go at 6cece6d2 has neither, and internal/dispatch/envoy/client.go there has no PublishToRole) (%s)",
					caseID, form.name, name, strings.Join(states, " "), r4NativeServed(out.answers[name]))
			}
		}
		return out
	}

	wSide := probe(t, "W", h.Inputs.Warning)
	var bSide *r4NativeReplySide
	if complete {
		b := probe(t, "B", h.Inputs.Base)
		bSide = &b
	}
	hSide := probe(t, "H", h.Inputs.Head)

	for _, kind := range r4NativePostKinds {
		name := kind.name + "_reply"
		label := caseID + "/" + form.name + "/" + name
		served := []string{"W{" + r4NativeServed(wSide.answers[name]) + "}"}
		if bSide != nil {
			served = append(served, "B{"+r4NativeServed(bSide.answers[name])+"}")
		}
		served = append(served, "H{"+r4NativeServed(hSide.answers[name])+"}")
		t.Logf("r4-served case=%s %s", label, strings.Join(served, " "))

		for _, problem := range r4NativeReplyHolderChecks(form, hSide.answers[name]) {
			t.Errorf("H %s: %s", label, problem)
		}
		// An outage answer is no key's answer (storedStatus): only a run that kept its failure
		// (keepKeyedFailure) stores a 5xx, and this reply keeps none.
		if n := hSide.probes["request_keys/"+name]; n != 0 {
			t.Errorf("H %s: %d request_keys rows hold the key of the reply its 503 answered, want none", label, n)
		}
		if r4NativeHoldsLoneCR(holderID) {
			ans := hSide.answers[name]
			r4NativeAssertNoLeakOnH(t, label, ans.Body, ans.Header, hSide.lines[name], tokens, nil)
			// Without the listener's Refresh protection the error reads one of two ways: with the raw
			// holder at its slot, or, where the client's reason view (listenerReasonView) meets that
			// lone CR, with the client's wording before the whole listener reason as LoneCRWords.
			_, hErr := r4NativeJSONErrorField(t, ans.Body)
			const reasonFrom = "listener returned 503: "
			at := strings.Index(hErr, reasonFrom)
			if at < 0 || !strings.Contains(hErr, r4NativeLoneCRWords) {
				t.Errorf("H %s: its error holds no %q or no LoneCRWords to build the unprotected controls from", label, reasonFrom)
			} else {
				for control, text := range map[string]string{
					"the raw holder at its slot":   strings.ReplaceAll(hErr, r4NativeLoneCRWords, holderID),
					"the client's opaque fallback": hErr[:at+len(reasonFrom)] + r4NativeLoneCRWords,
				} {
					if len(r4NativeReplyHolderChecks(form, r4NativeReplyWithError(ans, text))) == 0 {
						t.Errorf("%s control failed: H's checks pass its error with %s", label, control)
					}
				}
			}
		}
	}
	if bSide == nil && wSide.absent {
		r4NativeHeadUncompared(t, caseID+"/"+form.name, "W predates publishForRole and keptRoleHolder and production mode runs no B")
		return
	}
	// The head is compared with B, or in production mode, which runs no B, with W.
	left := wSide
	if bSide != nil {
		left = *bSide
	}
	var wObs *r4Observation
	var wb r4ComparisonConfig
	var wAttempts *r4NativeAttemptSet
	if !wSide.absent {
		obs := wSide.observation()
		wObs, wAttempts = &obs, &wSide.attempts
		if bSide != nil {
			wb = r4ComparisonConfig{IDBinder: r4NativeReplyBinder(t, wSide, *bSide)}
			r4OutputsRequestLogConfig(&wb, wSide.reqLogs, bSide.reqLogs, false)
		}
	}
	binder := r4NativeReplyBinder(t, left, hSide)
	bh := r4ComparisonConfig{IDBinder: binder}
	r4OutputsRequestLogConfig(&bh, left.reqLogs, hSide.reqLogs, true)
	if r4NativeHoldsLoneCR(holderID) {
		for _, kind := range r4NativePostKinds {
			bh.Permitted = append(bh.Permitted, r4PermittedTransform{
				RuleID: "D05", Location: r4JSONLocation(kind.name+"_reply", "$.error"), Kind: r4TransformWholeIdentifier, Slot: holderID,
			})
		}
	}
	leftObs, hObs := left.observation(), hSide.observation()
	var bObs *r4Observation
	var bAttempts *r4NativeAttemptSet
	if bSide != nil {
		bObs, bAttempts = &leftObs, &bSide.attempts
	}
	r4NativeAssertCompareTriple(t, caseID+"/"+form.name, wObs, bObs, hObs, wb, bh)
	r4OutputsLogControls(t, caseID+"/"+form.name, left.reqLogs, hSide.reqLogs, binder)
	r4NativeCompareAttemptSets(t, caseID+"/"+form.name+"/attempts", wAttempts, bAttempts, hSide.attempts, "", "", "")
	for _, kind := range r4NativePostKinds {
		name := kind.name + "_reply"
		if changed, ok := r4NativeReplyByteChanged(hObs, name); !ok {
			t.Errorf("%s/%s/%s: H's error holds no %q to change a byte of", caseID, form.name, name, " from the bucket:")
		} else if compareR4BToH(leftObs, changed, bh).Equal {
			t.Errorf("%s/%s/%s comparator control failed: H's error with one byte outside the holder changed was not rejected", caseID, form.name, name)
		}
		var wLogs, bLogs *r4NativeLogs
		if !wSide.absent {
			logs := wSide.logs[name]
			wLogs = &logs
		}
		if bSide != nil {
			logs := bSide.logs[name]
			bLogs = &logs
		}
		r4NativeLogCompare(t, caseID+"/"+form.name+"/"+name, wLogs, bLogs, hSide.logs[name], nil)
	}
}

// r4NativePublishFailure is a listener refusal of Dispatch's role publish that carries the role's
// holder, under the R4 rule that owns it.
type r4NativePublishFailure struct {
	name, ruleID string
	refresh      bool
}

var r4NativePublishFailures = []r4NativePublishFailure{
	{name: "slot-d-404", ruleID: "D33"},
	{name: "refresh", ruleID: "D05", refresh: true},
}

func r4NativeCaseSlotDRolePublishAttempt(t *testing.T, h *identifierRefusalsHarness) {
	for _, failure := range r4NativePublishFailures {
		t.Run(failure.name, func(t *testing.T) {
			for _, form := range r4NativeIdentifierForms("SLDRP") {
				t.Run(form.name, func(t *testing.T) { r4NativeRolePublishAttemptForm(t, h, failure, form) })
			}
		})
	}
}

// r4NativePublishSide is what one build recorded of its failed role publishes, by post kind.
type r4NativePublishSide struct {
	absent   map[string]bool
	errors   map[string]string
	receipts map[string]string
	lines    map[string][]string
	attempts map[string]r4NativeAttemptSet
	logs     map[string]r4NativeLogs
}

// r4NativePublishAttemptChecks is what H's recorded failure of a role publish must hold, and what
// the case's negative control requires B's raw text to break: the holder at its slot as R4 shows it
// (form.shown), and no lone CR or part of a lone-CR holder.
func r4NativePublishAttemptChecks(failure r4NativePublishFailure, form r4NativeIdentifierForm, text string) []string {
	var problems []string
	switch {
	case failure.refresh && !strings.HasPrefix(text, "envoy listener: "):
		problems = append(problems, "does not open with the prefix a listener outage records (listenerUnreachablePrefix)")
	case failure.refresh && !strings.Contains(text, "read session "+form.shown()+" from the bucket: bus: NATS is reconnecting:"):
		problems = append(problems, "does not name the failed session read of the holder as R4 shows it")
	case !failure.refresh && !strings.Contains(text, "holder "+form.shown()+" lapsed; claim retained"):
		problems = append(problems, "does not name the lapsed holder as R4 shows it")
	}
	if r4NativeHoldsLoneCR(form.value) && (r4NativeHoldsLoneCR(text) || strings.Contains(text, form.left) || strings.Contains(text, form.right)) {
		problems = append(problems, "holds a lone CR or a part of the lone-CR holder")
	}
	return problems
}

// r4NativeAttemptsHolderPutBack is set with each LoneCRWords its rows' error fields and receipts'
// payload.error hold put back as holder, the raw value B's producer formats, and how many it put
// back.
func r4NativeAttemptsHolderPutBack(set r4NativeAttemptSet, holder string) (r4NativeAttemptSet, int) {
	out := set
	out.obs.Tables = map[string][]r4TableRow{}
	n := 0
	putBack := func(values map[string]any, field string) {
		if value, ok := values[field].(string); ok && strings.Contains(value, r4NativeLoneCRWords) {
			values[field] = strings.ReplaceAll(value, r4NativeLoneCRWords, holder)
			n++
		}
	}
	for table, rows := range set.obs.Tables {
		copied := make([]r4TableRow, len(rows))
		for i, row := range rows {
			columns := maps.Clone(row.Columns)
			putBack(columns, "error")
			putBack(columns, "resolve_error")
			if payload, ok := columns["payload"].(map[string]any); ok {
				payload = maps.Clone(payload)
				putBack(payload, "error")
				columns["payload"] = payload
			}
			copied[i] = r4TableRow{Key: row.Key, Columns: columns}
		}
		out.obs.Tables[table] = copied
	}
	return out, n
}

func r4NativeRolePublishAttemptForm(t *testing.T, h *identifierRefusalsHarness, failure r4NativePublishFailure, form r4NativeIdentifierForm) {
	const role = "r4-slotd-rpa-role"
	caseID := "r4/native/slot-d/role-publish-attempt/" + failure.name + "/" + form.name
	holderID := form.value
	tokens := []identifierSideTokenPair{{FieldID: "holder_session_id", Left: form.left, Right: form.right}}
	complete := h.Inputs.Mode == idRefModeComplete

	probe := func(t *testing.T, side string, input identifierRoleInput) r4NativePublishSide {
		t.Helper()
		out := r4NativePublishSide{
			absent: map[string]bool{}, errors: map[string]string{}, receipts: map[string]string{},
			lines: map[string][]string{}, attempts: map[string]r4NativeAttemptSet{}, logs: map[string]r4NativeLogs{},
		}
		for _, kind := range r4NativePostKinds {
			for try := range 10 {
				// Each try runs on a rig of its own: a try that misses the target read leaves its
				// post, its attempt and their events behind, and W, B and H can win the race on
				// different tries, so a try kept on a used rig starts where the other sides' does not.
				rr := r4NativeStartRoleRig(t, h, side+"-slotd-rpa", input, role, holderID)
				s := rr.eph.Stack
				rr.setAnswering(true)
				mark := r4NativeLogMarkOf(s)
				rr.arm(0, failure.refresh)
				if !failure.refresh {
					rr.setNative404(rr.slotDRefusal(t))
				}
				start := time.Now().UTC()
				sendsBefore := s.Probes.ListenerProxy.sendRequests.Load()
				window := beginR4Window(t, s.Pool, side+" role publish post")
				id, lines := rr.post(t, h, kind, "role publish attempt")
				state, _, failed := rr.settled(t, kind, id)
				_, publishes, cut := rr.counts()
				stop := func() {
					s.Probes.ListenerNATS.Restore()
					rr.eph.stop(t)
				}
				if publishes == 0 {
					stop()
					if side != "W" {
						t.Fatalf("%s %s made no POST /v1/messages/publish for its %s (attempt state=%q)", side, caseID, kind.name, state)
					}
					out.absent[kind.name] = true
					t.Logf("w-absent: %s/%s W made no POST /v1/messages/publish (attempt state=%q error_sha256=%s len=%d): W predates publishForRole (internal/dispatch/envoy/client.go at 6cece6d2 has no PublishToRole)",
						caseID, kind.name, state, sha256HexString(failed)[:16], len(failed))
					break
				}
				if failure.refresh && !(cut && r4NativeReadRefreshFailed(failed)) {
					stop()
					t.Logf("%s %s/%s try %d missed the target read (state=%q cut=%v); trying again", side, caseID, kind.name, try, state, cut)
					continue
				}
				if failed == "" {
					stop()
					t.Fatalf("%s %s/%s attempt settled %q with no error", side, caseID, kind.name, state)
				}
				commentID, messageID := id, ""
				if kind.name == "message" {
					commentID, messageID = "", id
				}
				out.errors[kind.name] = failed
				out.receipts[kind.name] = rr.receiptError(t, kind, id)
				out.lines[kind.name] = lines
				attempts := r4NativeCaptureAttemptSet(t, s, commentID, messageID, start, sendsBefore)
				r4ObserveWindow(&attempts.obs, "post", r4WindowRoute(window.end(t), http.MethodPost, "/api/v1/issues/"+rr.issue+"/"+kind.path))
				out.attempts[kind.name] = attempts
				out.logs[kind.name] = mark.collect(t, nil, r4NativeLogRoleLines(role)...)
				stop()
				break
			}
			if !out.absent[kind.name] && out.errors[kind.name] == "" {
				t.Fatalf("%s %s/%s: no try of 10 failed the publish's holder session read in Refresh on a reconnecting bus", side, caseID, kind.name)
			}
		}
		return out
	}

	wSide := probe(t, "W", h.Inputs.Warning)
	var bSide *r4NativePublishSide
	if complete {
		b := probe(t, "B", h.Inputs.Base)
		bSide = &b
	}
	hSide := probe(t, "H", h.Inputs.Head)

	for _, kind := range r4NativePostKinds {
		label := caseID + "/" + kind.name
		texts := map[string]string{kind.table + ".error": hSide.errors[kind.name], kind.receipt + ".payload.error": hSide.receipts[kind.name]}
		for field, text := range texts {
			for _, problem := range r4NativePublishAttemptChecks(failure, form, text) {
				t.Errorf("H %s %s: %s", label, field, problem)
			}
		}
		if r4NativeHoldsLoneCR(holderID) {
			r4NativeAssertNoLeakOnH(t, label, nil, nil, hSide.lines[kind.name], tokens, nil)
		}
		if bSide == nil && wSide.absent[kind.name] {
			r4NativeHeadUncompared(t, label, "W predates publishForRole and production mode runs no B")
			continue
		}
		// The head is held to B, or in production mode, which runs no B, to W.
		left, leftRole := wSide, "W"
		if bSide != nil {
			left, leftRole = *bSide, "B"
		}

		for field, pair := range map[string][2]string{
			kind.table + ".error":           {left.errors[kind.name], hSide.errors[kind.name]},
			kind.receipt + ".payload.error": {left.receipts[kind.name], hSide.receipts[kind.name]},
		} {
			if pair[1] != strings.ReplaceAll(pair[0], holderID, form.shown()) {
				t.Errorf("H %s %s differs from %s's with only the holder replaced (left_sha256=%s len=%d h_sha256=%s len=%d)",
					label, field, leftRole, sha256HexString(pair[0])[:16], len(pair[0]), sha256HexString(pair[1])[:16], len(pair[1]))
			}
		}
		var wAttempts, bAttempts *r4NativeAttemptSet
		var wLogs, bLogs *r4NativeLogs
		if !wSide.absent[kind.name] {
			attempts, logs := wSide.attempts[kind.name], wSide.logs[kind.name]
			wAttempts, wLogs = &attempts, &logs
		}
		if bSide != nil {
			attempts, logs := bSide.attempts[kind.name], bSide.logs[kind.name]
			bAttempts, bLogs = &attempts, &logs
		}
		leftAttempts, hAttempts := left.attempts[kind.name], hSide.attempts[kind.name]
		r4NativeCompareAttemptSets(t, label+"/attempts", wAttempts, bAttempts, hAttempts, failure.ruleID, holderID, r4TransformWholeIdentifier)
		r4NativeLogCompare(t, label+"/logs", wLogs, bLogs, hSide.logs[kind.name], nil)

		if !r4NativeHoldsLoneCR(holderID) {
			continue
		}
		for field, text := range map[string]string{kind.table + ".error": left.errors[kind.name], kind.receipt + ".payload.error": left.receipts[kind.name]} {
			if len(r4NativePublishAttemptChecks(failure, form, text)) == 0 {
				t.Errorf("%s negative control failed: %s's %s, whose holder no owner protects, passes H's checks", label, leftRole, field)
			}
		}
		putBack, n := r4NativeAttemptsHolderPutBack(hAttempts, holderID)
		if n == 0 {
			t.Errorf("%s comparator control found no LoneCRWords in H's attempt rows and receipts to put back", label)
		} else if compareR4BToH(leftAttempts.obs, putBack.obs, r4NativeAttemptComparison(t, leftAttempts, hAttempts, failure.ruleID, holderID, r4TransformWholeIdentifier)).Equal {
			t.Errorf("%s comparator control failed: H's attempt rows and receipts with the raw holder put back were not rejected", label)
		}
	}
}
