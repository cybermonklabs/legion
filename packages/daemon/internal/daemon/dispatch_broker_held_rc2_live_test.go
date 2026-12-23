//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"

	"github.com/sjawhar/legion/daemon/internal/claudebridge"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// heldBaseDispatchEnv and heldBaseLegionEnv name main's builds, made from the merge base of main
// and the head (scripts/e2e/dispatch-broker.sh builds them under LEGION_E2E_HELD=1): a Dispatch
// with no held route, and a `legion` whose bridge makes no held report.
const (
	heldBaseDispatchEnv = "LEGION_E2E_HELD_BASE_DISPATCH"
	heldBaseLegionEnv   = "LEGION_E2E_HELD_BASE_LEGION"
)

// heldWithdrawalReason is the words of the Stop a seeded journal's withdrawn record names, and
// heldWithdrawalReply the reply the bridge posts for that withdrawal (claudebridge's
// withdrawalReply), word for word.
const (
	heldWithdrawalReason = "withdrawn by a stop of turn rc2"
	heldWithdrawalReply  = "Claude Code did not run this message: the Legion bridge withdrew it (" + heldWithdrawalReason + "). Send it again to run it."
)

// heldServiceAccount is the Kubernetes service account the rig's OIDC issuer mints Dispatch's
// service-account token for.
const heldServiceAccount = "system:serviceaccount:example-ns:held-worker"

// heldAttemptRow is the row id claude-envoy gives attempt of a Dispatch message whose id is a UUID
// (packages/claude-envoy/src/inbox-uuid.ts), which the bridge reads the attempt back from
// (claudebridge's heldAttemptOf): the message id lowercased, its last 8 hex digits XORed with the
// attempt.
func heldAttemptRow(t *testing.T, message string, attempt uint32) string {
	t.Helper()
	legacy := strings.ToLower(message)
	low, err := strconv.ParseUint(legacy[28:], 16, 32)
	if err != nil {
		t.Fatalf("message %s is no UUID: %v", message, err)
	}
	return legacy[:28] + fmt.Sprintf("%08x", uint32(low)^attempt)
}

// announce writes to the bridge's inbox the waiting line claude-envoy writes for a person's Send
// it cannot yet tell Claude Code has (InboxWaitingVariable, reason undecided_input): the bridge
// reports attempt of message held undecided_input, and its session's count with it, at once, and
// clears both once the connection closes, which the answered function does.
func (b *heldBridge) announce(message string, attempt uint32) func() {
	b.t.Helper()
	socket := testwait.Until(b.t, "the bridge's inbox", func() (string, bool) {
		b.alive("its inbox opened")
		matches, err := filepath.Glob(filepath.Join(b.tmp, "legion-claude-*", "inbox.sock"))
		if err != nil {
			b.t.Fatal(err)
		}
		if len(matches) != 1 {
			return "", false
		}
		return matches[0], true
	})
	conn, err := net.Dial("unix", socket)
	if err != nil {
		b.t.Fatalf("dial the bridge's inbox: %v", err)
	}
	line, err := json.Marshal(map[string]string{
		"kind": "waiting", "id": "rc2-" + message, "uuid": heldAttemptRow(b.t, message, attempt),
		"legacy_uuid": strings.ToLower(message), "message": message, "reason": "undecided_input",
	})
	if err != nil {
		b.t.Fatal(err)
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		b.t.Fatalf("write the waiting line: %v", err)
	}
	b.t.Cleanup(func() { _ = conn.Close() })
	return func() { _ = conn.Close() }
}

// heldWorld is the rig of these proofs: Dispatch behind the proxy, the broker, a database
// connection, `legion` built from the checkout, one registered role whose session the rig's
// listener lists as live and P's daemon publishes as the implementer of P's issue, and the pane's
// DISPATCH_TOKEN_FILE, the deployment's shared agent token.
type heldWorld struct {
	t      *testing.T
	r      *dispatchBrokerRig
	db     *pgx.Conn
	legion string
	role   *rigRole
	pane   string
	actor  map[string]string
}

// newHeldWorld starts the rig on the Dispatch executable binary (this process's own build where it
// is empty) with extra settings of its own.
func newHeldWorld(t *testing.T, lifetime time.Duration, binary string, extra []string) *heldWorld {
	t.Helper()
	var listed atomic.Pointer[string]
	listener := httptest.NewServer(heldListener(&listed))
	t.Cleanup(listener.Close)
	r := newDispatchBrokerRigFrom(t, lifetime, binary, append([]string{"ENVOY_URL=" + listener.URL}, extra...))
	w := &heldWorld{t: t, r: r, legion: buildProofLegion(t, r.root, t.TempDir()), role: r.registeredRole("bridge")}
	listed.Store(&w.role.session)
	w.pane = r.file("pane-dispatch-token", r.dispatch.token)
	w.actor = map[string]string{"id": w.role.session, "kind": "session"}
	db, err := pgx.Connect(t.Context(), r.dispatch.database)
	if err != nil {
		t.Fatalf("connect to Dispatch's database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close(t.Context()) })
	w.db = db
	return w
}

// tieToP has P's daemon publish the role's session as the implementer of P's issue, one of the
// ways Dispatch's held rule finds a session's projects (refuseUnprovenHeldReport).
func (w *heldWorld) tieToP() {
	w.t.Helper()
	subject, _ := w.r.daemonSubject()
	daemon, _ := w.r.daemonClient(subject)
	if err := daemon.PutRoleHolders(w.t.Context(), w.r.pIssue, []dispatch.RoleHolder{{Role: "implementer", Session: w.role.session}}); err != nil {
		w.t.Fatalf("P's daemon publishing %s as the implementer of %s: %v", w.role.session, w.r.pIssue, err)
	}
}

func (w *heldWorld) proven(on bool) {
	w.t.Helper()
	method := http.MethodDelete
	if on {
		method = http.MethodPut
	}
	w.r.call(method, "/api/v1/projects/"+rigP+"/proven-sessions", true, nil, http.StatusOK, nil)
}

// send writes a person's fresh direct Send to session straight into Dispatch's tables, as
// delivery_held_policy_test.go writes one (the rig's listener takes no send): its one attempt sent
// as the person asked for it, and where accepted is set, accepted by the session as its turn.
func (w *heldWorld) send(session string, accepted bool) string {
	w.t.Helper()
	message := uuid.NewString()
	if _, err := w.db.Exec(w.t.Context(), `insert into messages (id, issue_key, author, body, target)
		values ($1, null, jsonb_build_object('kind', 'user', 'id', $2::text), 'A Send the bridge holds', $3)`,
		message, w.r.broker.Operator, "session:"+session); err != nil {
		w.t.Fatalf("write the person's direct message to %s: %v", session, err)
	}
	if _, err := w.db.Exec(w.t.Context(), `insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by, accepted_at, accepted_as)
		values ($1, 1, 'steer', $2, 'sent', jsonb_build_object('kind', 'user', 'id', $3::text),
			case when $4 then now() end, case when $4 then 'user_turn' end)`,
		message, session, w.r.broker.Operator, accepted); err != nil {
		w.t.Fatalf("write the message's attempt to %s: %v", session, err)
	}
	return message
}

// heldAttempt is what the tests read of an attempt's row.
type heldAttempt struct {
	state, err, held, receipt string
	replied                   bool
}

func (w *heldWorld) attempt(message string) heldAttempt {
	w.t.Helper()
	var state string
	var failure, held, receipt, reply *string
	if err := w.db.QueryRow(w.t.Context(), `select state, error, held_reason, write_receipt, reply_id
		from message_deliveries where message_id = $1 and attempt = 1`, message).Scan(&state, &failure, &held, &receipt, &reply); err != nil {
		w.t.Fatalf("read attempt 1 of %s: %v", message, err)
	}
	deref := func(s *string) string {
		if s == nil {
			return heldNone
		}
		return *s
	}
	return heldAttempt{state: state, err: deref(failure), held: deref(held), receipt: deref(receipt), replied: reply != nil}
}

// row is attempt 1 of message as stored, every field a decision writes, with the held fields, the
// message's own id and each instant left out (heldDecision).
func (w *heldWorld) row(message string) string {
	w.t.Helper()
	var raw []byte
	if err := w.db.QueryRow(w.t.Context(), `select to_jsonb(d) from message_deliveries d where message_id = $1 and attempt = 1`, message).Scan(&raw); err != nil {
		w.t.Fatalf("read attempt 1 of %s: %v", message, err)
	}
	return heldDecision(w.t, raw)
}

// sessionLine is what the live view's session line shows (GET /api/v1/agents/states, as the
// person), heldNone for none.
func (w *heldWorld) sessionLine() string {
	w.t.Helper()
	var states struct {
		Items []struct {
			SessionID  string  `json:"session_id"`
			HeldCount  *int    `json:"held_count"`
			HeldReason *string `json:"held_reason"`
		} `json:"items"`
	}
	if status := w.r.heldPersonRead("/api/v1/agents/states?id="+url.QueryEscape(w.role.session), &states); status != http.StatusOK {
		w.t.Fatalf("the live view's states read answered %d", status)
	}
	for _, item := range states.Items {
		if item.SessionID == w.role.session && item.HeldCount != nil && *item.HeldCount > 0 && item.HeldReason != nil {
			return strconv.Itoa(*item.HeldCount) + " " + *item.HeldReason
		}
	}
	return heldNone
}

// heldLine is the held reason the live view's read of the session's conversations (GET
// /api/v1/agents/{session_id}/messages, as the person) gives attempt 1 of message, heldNone for
// none.
func (w *heldWorld) heldLine(message string) string {
	w.t.Helper()
	var conversations []struct {
		Message struct {
			ID         string `json:"id"`
			Deliveries []struct {
				Attempt    int     `json:"attempt"`
				HeldReason *string `json:"held_reason"`
			} `json:"deliveries"`
		} `json:"message"`
	}
	if status := w.r.heldPersonRead("/api/v1/agents/"+url.PathEscape(w.role.session)+"/messages", &conversations); status != http.StatusOK {
		w.t.Fatalf("the live view's conversations read answered %d", status)
	}
	for _, conversation := range conversations {
		for _, d := range conversation.Message.Deliveries {
			if conversation.Message.ID == message && d.Attempt == 1 && d.HeldReason != nil {
				return *d.HeldReason
			}
		}
	}
	return heldNone
}

// post sends body to route through the proxy under transport, and answers the proxy's record of it
// and Dispatch's answer.
func (w *heldWorld) post(transport http.RoundTripper, route string, body any) (proxyRecord, []byte) {
	w.t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		w.t.Fatal(err)
	}
	var answer []byte
	records := w.r.during(func() {
		request, err := http.NewRequestWithContext(w.t.Context(), http.MethodPost, w.r.url+route, bytes.NewReader(encoded))
		if err != nil {
			w.t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		response, err := (&http.Client{Transport: transport, Timeout: 30 * time.Second}).Do(request)
		if err != nil {
			w.t.Fatalf("post %s: %v", route, err)
		}
		defer response.Body.Close()
		answer, _ = io.ReadAll(response.Body)
	})
	posts := heldReportsTo(records, route)
	if len(posts) != 1 {
		w.t.Fatalf("one post of %s reached the proxy as %d posts", route, len(posts))
	}
	return posts[0], answer
}

// heldDecision is raw, an attempt or a route's answer, as the decision it states: the message's
// id, its body, the held fields and the envelope left out, and every instant read as "<time>".
func heldDecision(t *testing.T, raw []byte) string {
	t.Helper()
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	var walk func(any) any
	walk = func(value any) any {
		switch value := value.(type) {
		case map[string]any:
			out := make(map[string]any, len(value))
			for key, field := range value {
				switch key {
				case "message_id", "body", "held_reason", "held_at", "held_count", "envelope_id", "write_recipients":
					continue
				}
				out[key] = walk(field)
			}
			return out
		case []any:
			out := make([]any, len(value))
			for i, item := range value {
				out[i] = walk(item)
			}
			return out
		case string:
			if _, err := time.Parse(time.RFC3339Nano, value); err == nil {
				return "<time>"
			}
		}
		return value
	}
	encoded, err := json.Marshal(walk(value))
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// requireRecord fails where record is not a POST under scheme answered status and code.
func requireRecord(t *testing.T, what string, record proxyRecord, scheme string, status int, code string) {
	t.Helper()
	if record.Method != http.MethodPost || record.Scheme != scheme || record.Status != status || record.Code != code {
		t.Errorf("%s: %s %s under %s answered %d %q, want POST under %s answered %d %q",
			what, record.Method, record.Route, record.Scheme, record.Status, record.Code, scheme, status, code)
	}
}

// startHeldIssuer starts dev-oidc-issuer minting a token of heldServiceAccount for the audience
// dispatch, and answers its URL and the file the token is in.
func startHeldIssuer(t *testing.T) (string, string) {
	t.Helper()
	binary := testbuild.EnvoyBinary(t, "./cmd/dev-oidc-issuer")
	dir := t.TempDir()
	file := filepath.Join(dir, "service-account-token")
	command := exec.Command(binary, "--token", "dispatch="+heldServiceAccount+"="+file)
	command.Dir, command.Env = dir, []string{"HOME=" + dir, "PATH=" + os.Getenv("PATH")}
	output := &syncBuffer{}
	command.Stdout, command.Stderr = output, output
	if err := command.Start(); err != nil {
		t.Fatalf("start dev-oidc-issuer: %v", err)
	}
	t.Cleanup(func() { _ = command.Process.Kill(); _ = command.Wait() })
	listening := regexp.MustCompile(`issuer listening url=(\S+)`)
	var match []string
	if !testwait.Holds(time.Minute, 100*time.Millisecond, func() bool {
		match = listening.FindStringSubmatch(output.String())
		return match != nil
	}) {
		t.Fatalf("dev-oidc-issuer named no URL within a minute:\n%s", output.String())
	}
	return match[1], file
}

// heldBridgeRun is one run of the bridge built from the checkout, in env under one credential,
// with P's proof rule on or off.
type heldBridgeRun struct {
	name   string
	env    []string
	on     bool
	scheme string
	// taken is whether Dispatch takes the bridge's held reports under the credential; the
	// mirror-gap reply is taken under every one.
	taken bool
}

// runBridge starts the bridge on a journal whose withdrawn record names a Send the session
// accepted that nothing settled, which an earlier bridge withdrew and Dispatch never heard of, so
// at its journal's open the bridge posts that withdrawal's reply (the mirror gap,
// claudebridge's replyWithdrawals). Then a waiting line announces another Send undecided, so the
// bridge reports its attempt held and its session's count, until the line's connection closes;
// once Dispatch has answered the bridge's clear of the attempt, the bridge is hung up. Each post
// the bridge made reaches the proxy under run.scheme. Taken, the held reports are answered 200
// and the live view shows the session line and the attempt's held line while the Send is
// announced; refused, each is answered 403 HELD_NOT_PROVEN, and nothing is stored or shown. The
// withdrawal reply settles its attempt failed with the reply's text either way. It answers every
// post the run made.
func (w *heldWorld) runBridge(run heldBridgeRun) []proxyRecord {
	t, r := w.t, w.r
	t.Helper()
	w.proven(run.on)
	withdrawn, held := w.send(w.role.session, true), w.send(w.role.session, true)
	replyRoute := "/api/v1/messages/" + withdrawn + "/reply"
	sessionRoute := "/api/v2/agents/" + w.role.session + "/held-reports"
	attemptRoute := "/api/v2/messages/" + held + "/deliveries/1/held-reports"
	mark := r.proxy.count()
	bridge := startHeldBridgeWith(t, w.legion, w.role.session, w.role.home, run.env, []claudebridge.JournalRecord{{
		Kind: claudebridge.JournalWithdrawn, ID: "rc2-" + withdrawn, DispatchMessageID: withdrawn, Stop: "rc2-stop", Reason: heldWithdrawalReason,
	}})
	posted := func(what, route string) proxyRecord {
		t.Helper()
		return testwait.Until(t, run.name+": "+what, func() (proxyRecord, bool) {
			bridge.alive(what)
			posts := heldReportsTo(r.proxy.since(t, mark), route)
			if len(posts) == 0 {
				return proxyRecord{}, false
			}
			return posts[0], true
		})
	}
	reply := posted("the mirror-gap reply", replyRoute)
	if reply.Scheme != run.scheme || reply.Status/100 != 2 {
		t.Errorf("%s: the mirror-gap reply went under %s and was answered %d %q, want 2xx under %s", run.name, reply.Scheme, reply.Status, reply.Code, run.scheme)
	}
	if got := w.attempt(withdrawn); got.state != "failed" || got.err != heldWithdrawalReply {
		t.Errorf("%s: the withdrawn Send's attempt reads %+v, want failed with %q", run.name, got, heldWithdrawalReply)
	}
	end := bridge.announce(held, 1)
	posted("the attempt's held report", attemptRoute)
	if run.taken {
		testwait.Until(t, run.name+": the live view's held lines", func() (string, bool) {
			bridge.alive("its held report shown")
			line, shown := w.sessionLine(), w.heldLine(held)
			return line + " / " + shown, line == "1 undecided_input" && shown == "undecided_input"
		})
	}
	end()
	// The clear goes on the attempt's own chain, which the hang-up cancels (claudebridge's
	// heldReports.Close), and a clear cut in flight is recorded as the proxy's own 502.
	testwait.Until(t, run.name+": Dispatch's answer to the attempt's clear", func() (int, bool) {
		bridge.alive("its clear of the attempt answered")
		posts := len(heldReportsTo(r.proxy.since(t, mark), attemptRoute))
		return posts, posts >= 2
	})
	if run.taken {
		testwait.Until(t, run.name+": the held lines cleared", func() (string, bool) {
			bridge.alive("its clear shown")
			line, shown := w.sessionLine(), w.heldLine(held)
			return line + " / " + shown, line == heldNone && shown == heldNone
		})
	}
	bridge.hangUp()
	records := r.proxy.since(t, mark)
	status, code := http.StatusOK, ""
	if !run.taken {
		status, code = http.StatusForbidden, "HELD_NOT_PROVEN"
	}
	for _, route := range []string{sessionRoute, attemptRoute} {
		reports := heldReportsTo(records, route)
		if len(reports) == 0 {
			t.Errorf("%s: the bridge made no report to %s", run.name, route)
		}
		for i, record := range reports {
			requireRecord(t, fmt.Sprintf("%s, %s report %d", run.name, route, i+1), record, run.scheme, status, code)
		}
	}
	if got := w.attempt(held); got.held != heldNone || got.state != "sent" || got.replied {
		t.Errorf("%s: the announced Send's attempt ends %+v, want sent, unanswered and held no more", run.name, got)
	}
	if line, shown := w.sessionLine(), w.heldLine(held); line != heldNone || shown != heldNone {
		t.Errorf("%s: the live view ends with session line %q and held line %q, want none", run.name, line, shown)
	}
	if !run.taken && !strings.Contains(bridge.logged(), "HELD_NOT_PROVEN") {
		t.Errorf("%s: the bridge's pane does not name the refusal:\n%s", run.name, bridge.logged())
	}
	return records
}

// M5-pod, M5-proven and M5 under tmux, through `legion claude-bridge` built from the checkout:
//
//   - A pod whose role is not told DISPATCH_TOKEN_BROKER=1 (the launch of a deployment without
//     dispatch_token_broker, which names DISPATCH_TOKEN_FILE in its place) sends its held reports
//     and the mirror-gap withdrawal reply on the shared bearer: with P's proven_sessions off the
//     reports are taken and shown, with it on they are refused 403 HELD_NOT_PROVEN and change
//     nothing, and the reply is taken under both (M5-pod).
//   - Under tmux with the rule on, the pane's bearer is refused each held report, and no held line
//     and no session line shows, while the reply route takes the bridge's mirror-gap reply and the
//     accept, written and reply routes take the plugin's calls on the same bearer; a person's own
//     token and a service-account token are refused each held report too (M5-proven).
//   - With the rule off, for the pane's bearer, the session's broker token, a person's own token
//     and a service-account token, the held route takes the bridge's report of an attempt exactly
//     where the accept route takes the accept of it, and another session's broker token is refused
//     by both (M5).
//
// The pod with DISPATCH_TOKEN_BROKER=1 is the control: its reports are taken under the rule.
func TestHeldReportsAndTheMirrorGapReplyUnderEachCredential(t *testing.T) {
	t.Parallel()
	issuer, serviceToken := startHeldIssuer(t)
	w := newHeldWorld(t, 15*time.Minute, "", []string{"DISPATCH_OIDC_ISSUER=" + issuer, "DISPATCH_OIDC_AUDIENCE=dispatch"})
	w.tieToP()
	r := w.r
	paneEnv := []string{"HOME=" + w.role.home, "PATH=" + os.Getenv("PATH"), "DISPATCH_URL=" + r.url, "DISPATCH_TOKEN_FILE=" + w.pane}
	podShared := r.environment(w.role, w.pane)
	podBroker := r.environment(w.role, "")
	testwait.Until(t, "the live view's states read listing "+w.role.session, func() (string, bool) {
		var states struct {
			Items []struct {
				SessionID string `json:"session_id"`
			} `json:"items"`
		}
		status := r.heldPersonRead("/api/v1/agents/states?id="+url.QueryEscape(w.role.session), &states)
		return strconv.Itoa(status), status == http.StatusOK && len(states.Items) == 1
	})
	for _, run := range []heldBridgeRun{
		{"pane bridge, proof rule on", paneEnv, true, "Bearer", false},
		{"pod bridge without the broker, proof rule on", podShared, true, "Bearer", false},
		{"pod bridge without the broker, proof rule off", podShared, false, "Bearer", true},
		{"pod bridge with the broker, proof rule on", podBroker, true, "DPoP", true},
		{"pane bridge, proof rule off", paneEnv, false, "Bearer", true},
	} {
		w.runBridge(run)
	}

	var minted struct {
		Token string `json:"token"`
	}
	r.call(http.MethodPost, "/api/v1/me/agent-tokens", true, map[string]any{"name": "held-proof"}, http.StatusCreated, &minted)
	pane := heldBearerFile{file: w.pane}
	personal := heldBearerFile{file: r.file("personal-token", minted.Token)}
	service := heldBearerFile{file: serviceToken}
	broker := r.heldBrokerTransport(w.role)
	sessionRoute := "/api/v2/agents/" + w.role.session + "/held-reports"

	w.proven(true)
	for _, credential := range []struct {
		name      string
		transport http.RoundTripper
	}{{"pane bearer", pane}, {"personal token", personal}, {"service-account token", service}} {
		message := w.send(w.role.session, true)
		for _, report := range []struct {
			route string
			body  any
		}{
			{"/api/v2/messages/" + message + "/deliveries/1/held-reports", heldAttemptBody{Actor: w.actor, Held: true, Reason: "undecided_input"}},
			{sessionRoute, heldCountBody{Actor: w.actor, Count: 1, Reason: "undecided_input"}},
		} {
			record, _ := w.post(credential.transport, report.route, report.body)
			requireRecord(t, credential.name+" under the proof rule, "+report.route, record, "Bearer", http.StatusForbidden, "HELD_NOT_PROVEN")
		}
		if got, line, shown := w.attempt(message), w.sessionLine(), w.heldLine(message); got.held != heldNone || line != heldNone || shown != heldNone {
			t.Errorf("%s: refused held reports left %+v, session line %q and held line %q", credential.name, got, line, shown)
		}
	}
	accepted := w.send(w.role.session, false)
	for _, call := range []struct {
		name, route string
		body        any
		status      int
	}{
		{"the accept", "/api/v1/messages/" + accepted + "/deliveries/1/accept?write_receipt=required", map[string]any{"actor": w.actor}, http.StatusOK},
		{"the written receipt", "/api/v2/messages/" + accepted + "/deliveries/1/write-receipts", map[string]any{"actor": w.actor}, http.StatusOK},
		{"the reply", "/api/v1/messages/" + accepted + "/reply", map[string]any{"actor": w.actor, "attempt": 1, "body": "The session's answer."}, http.StatusCreated},
	} {
		record, answer := w.post(pane, call.route, call.body)
		if record.Status != call.status {
			t.Errorf("%s on the pane's bearer under the proof rule: %d %s, want %d", call.name, record.Status, answer, call.status)
		}
	}

	w.proven(false)
	other := r.registeredRole("other")
	for _, credential := range []struct {
		name      string
		transport http.RoundTripper
		taken     bool
	}{
		{"pane bearer", pane, true}, {"the session's broker token", broker, true}, {"personal token", personal, true},
		{"service-account token", service, true}, {"another session's broker token", r.heldBrokerTransport(other), false},
	} {
		message := w.send(w.role.session, false)
		held, _ := w.post(credential.transport, "/api/v2/messages/"+message+"/deliveries/1/held-reports", heldAttemptBody{Actor: w.actor, Held: true, Reason: "undecided_input"})
		accept, _ := w.post(credential.transport, "/api/v1/messages/"+message+"/deliveries/1/accept?write_receipt=required", map[string]any{"actor": w.actor})
		if heldTaken, acceptTaken := held.Status/100 == 2, accept.Status/100 == 2; heldTaken != acceptTaken || heldTaken != credential.taken {
			t.Errorf("%s with the proof rule off: the held report answered %d %q and the accept %d %q, want both %s",
				credential.name, held.Status, held.Code, accept.Status, accept.Code, map[bool]string{true: "taken", false: "refused"}[credential.taken])
		}
	}
}

// A broker token that has expired, and the live token of another session, change no hold (M5):
// the session's own token, traded at the rig's broker, is taken first, so each refusal is the
// token's. Once that token's life is over and the broker's introspection reads it inactive, the
// same token is refused 401 BROKER_TOKEN_NOT_ACTIVE; another role's token under the bridge's body
// is refused 403 ACTOR_SESSION_MISMATCH; and neither changes the attempt or the session's count.
func TestAnExpiredOrAnotherSessionsBrokerTokenChangesNoHoldLive(t *testing.T) {
	t.Parallel()
	w := newHeldWorld(t, 2*time.Minute, "", nil)
	w.tieToP()
	r := w.r
	getenv := getenvOf(map[string]string{
		cipherclient.IdentityVar: cipherclient.IdentityKubernetes, cipherclient.MachineTokenFileVar: w.role.subject,
		cipherclient.KeyDirVar: w.role.keyDir,
	})
	identity, err := cipherclient.MachineIdentity(getenv)
	if err != nil {
		t.Fatal(err)
	}
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(r.broker.URL), Key: w.role.key, Subject: identity, Session: w.role.session,
		NoLauncherCredential: true, HTTP: cipherclient.HTTPClient(), Log: quietLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	token, err := client.Token(t.Context())
	if err != nil {
		t.Fatalf("trade the session's token: %v", err)
	}
	presented := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		request = request.Clone(request.Context())
		request.Header.Set("Authorization", "DPoP "+token.AccessToken)
		return cipherclient.NewDPoPTransport(w.role.key, http.DefaultTransport).RoundTrip(request)
	})
	message := w.send(w.role.session, true)
	attemptRoute := "/api/v2/messages/" + message + "/deliveries/1/held-reports"
	sessionRoute := "/api/v2/agents/" + w.role.session + "/held-reports"
	live, _ := w.post(presented, attemptRoute, heldAttemptBody{Actor: w.actor, Held: true, Reason: "record_unsaved"})
	requireRecord(t, "the session's live token", live, "DPoP", http.StatusOK, "")
	state := func() string {
		got := w.attempt(message)
		return got.held + " | " + w.sessionLine() + " | " + w.heldLine(message)
	}
	before := state()
	other := w.r.heldBrokerTransport(r.registeredRole("other"))
	for _, route := range []string{attemptRoute, sessionRoute} {
		var body any = heldAttemptBody{Actor: w.actor, Held: false}
		if route == sessionRoute {
			body = heldCountBody{Actor: w.actor, Count: 2, Reason: "behind_undecided"}
		}
		record, _ := w.post(other, route, body)
		requireRecord(t, "another session's token, "+route, record, "DPoP", http.StatusForbidden, "ACTOR_SESSION_MISMATCH")
		if after := state(); after != before {
			t.Errorf("another session's token on %s changed the hold: %s, want %s", route, after, before)
		}
	}
	// Each introspection spends the broker's bucket for this address, one each 20 ms past a burst
	// of 200 (DefaultAccountLimit, internal/cipher/api), which Dispatch's own introspections spend
	// too, so the broker is asked only once the token's expiry has passed, and then once a second.
	last := "its expiry not passed"
	if !testwait.Holds(testwait.Bounded(t, time.Until(token.Expiry)+time.Minute, 30*time.Second), time.Second, func() bool {
		if !time.Now().After(token.Expiry) {
			return false
		}
		active := r.broker.Introspect(t, token.AccessToken).Active
		last = fmt.Sprintf("active %t", active)
		return !active
	}) {
		t.Fatalf("the session's token, expiry %s, was not inactive at the broker when the wait ended: %s", token.Expiry.UTC().Format(time.RFC3339), last)
	}
	for _, route := range []string{attemptRoute, sessionRoute} {
		var body any = heldAttemptBody{Actor: w.actor, Held: false}
		if route == sessionRoute {
			body = heldCountBody{Actor: w.actor, Count: 2, Reason: "behind_undecided"}
		}
		record, _ := w.post(presented, route, body)
		requireRecord(t, "the expired token, "+route, record, "DPoP", http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE")
		if after := state(); after != before {
			t.Errorf("the expired token on %s changed the hold: %s, want %s", route, after, before)
		}
	}
}

// roundTripperFunc is a function as an http.RoundTripper.
type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

// M1's Dispatch-side decisions match the arm with no reports: of two pairs of accepted Sends of the
// session, the bridge built from the checkout reports one of each pair held undecided_input, and
// its session's count with it, under the pane's bearer with proven sessions off. Then the
// recovery of each attempt, the written receipt of the first pair and Dispatch's gone deadline of
// the second, which the rig's listener answers gone (rigListener's 404) once the attempt's
// deadline, an ENVOY_SESSION_GONE_HORIZON of 60 s from its accept, has passed, are each the same
// for the held Send as for the Send with no report: the answers and the stored attempts, held fields
// apart (heldDecision). The held Send of the second pair keeps its hold past the expiry.
func TestHeldReportsChangeNoRecoveryReceiptOrGoneDeadlineDecisionLive(t *testing.T) {
	t.Parallel()
	w := newHeldWorld(t, 15*time.Minute, "", []string{"ENVOY_SESSION_GONE_HORIZON=60s"})
	r := w.r
	w.proven(false)
	pane := heldBearerFile{file: w.pane}
	actor := map[string]any{"actor": w.actor}
	type pair struct{ held, plain string }
	receipt, deadline := pair{w.send(w.role.session, false), w.send(w.role.session, false)}, pair{w.send(w.role.session, false), w.send(w.role.session, false)}
	for _, message := range []string{receipt.held, receipt.plain, deadline.held, deadline.plain} {
		record, answer := w.post(pane, "/api/v1/messages/"+message+"/deliveries/1/accept?write_receipt=required", actor)
		if record.Status != http.StatusOK {
			t.Fatalf("the accept of %s: %d %s", message, record.Status, answer)
		}
	}
	paneEnv := []string{"HOME=" + w.role.home, "PATH=" + os.Getenv("PATH"), "DISPATCH_URL=" + r.url, "DISPATCH_TOKEN_FILE=" + w.pane}
	bridge := startHeldBridge(t, w.legion, w.role.session, w.role.home, paneEnv)
	endReceipt, endDeadline := bridge.announce(receipt.held, 1), bridge.announce(deadline.held, 1)
	testwait.Until(t, "the bridge's two holds stored", func() (string, bool) {
		bridge.alive("its holds stored")
		first, second := w.attempt(receipt.held).held, w.attempt(deadline.held).held
		return first + " " + second, first == "undecided_input" && second == "undecided_input"
	})
	compare := func(what, held, plain string) {
		t.Helper()
		if held != plain {
			t.Errorf("%s differs between the held Send and the Send with no report:\nheld:  %s\nplain: %s", what, held, plain)
		}
	}
	for _, p := range []pair{receipt, deadline} {
		_, held := w.post(pane, "/api/v2/messages/"+p.held+"/deliveries/1/recover", actor)
		_, plain := w.post(pane, "/api/v2/messages/"+p.plain+"/deliveries/1/recover", actor)
		compare("the recovery's answer", heldDecision(t, held), heldDecision(t, plain))
	}
	_, held := w.post(pane, "/api/v2/messages/"+receipt.held+"/deliveries/1/write-receipts", actor)
	_, plain := w.post(pane, "/api/v2/messages/"+receipt.plain+"/deliveries/1/write-receipts", actor)
	compare("the written receipt's answer", heldDecision(t, held), heldDecision(t, plain))
	compare("the stored attempt after the written receipt", w.row(receipt.held), w.row(receipt.plain))
	testwait.Until(t, "Dispatch's gone deadline of the second pair", func() (string, bool) {
		bridge.alive("the deadline")
		first, second := w.attempt(deadline.held), w.attempt(deadline.plain)
		return first.receipt + " " + second.receipt, first.receipt == "unconfirmed" && second.receipt == "unconfirmed"
	})
	compare("the stored attempt after the gone deadline", w.row(deadline.held), w.row(deadline.plain))
	if got := w.attempt(deadline.held); got.held != "undecided_input" || got.state != "failed" {
		t.Errorf("the held Send past its deadline reads %+v, want failed and still held undecided_input", got)
	}
	endReceipt()
	endDeadline()
	bridge.hangUp()
}

// Rollout, against main's builds (heldBaseDispatchEnv, heldBaseLegionEnv), which a missing build
// fails rather than skips:
//
//   - A Dispatch built from the checkout serves a session whose bridge is main's build, which makes
//     no held report: the bridge posts nothing to a held route, Dispatch refuses it nothing, the
//     live view shows no held line, and the session's Send is as Dispatch stored it.
//   - Main's Dispatch answers the held route of the bridge built from the checkout 404, which the
//     bridge reads as a Dispatch older than it and sends again; its pane names that refusal once,
//     whatever number of times it sends, the bridge runs on, and the Send is as Dispatch stored it.
//   - Once that Dispatch is replaced by the checkout's build on the same database, the bridge's
//     next send shows the newest state, the Send held undecided_input and the session line, within
//     30 s of the new build's start.
func TestHeldReportsRollOutBehindDispatch(t *testing.T) {
	t.Parallel()
	baseDispatch, baseLegion := os.Getenv(heldBaseDispatchEnv), os.Getenv(heldBaseLegionEnv)
	if baseDispatch == "" || baseLegion == "" {
		t.Fatalf("%s and %s must name main's Dispatch and legion builds (scripts/e2e/dispatch-broker.sh builds them under LEGION_E2E_HELD=1)", heldBaseDispatchEnv, heldBaseLegionEnv)
	}
	t.Run("a new Dispatch behind main's bridge", func(t *testing.T) {
		w := newHeldWorld(t, 15*time.Minute, "", nil)
		w.proven(false)
		message := w.send(w.role.session, true)
		before := w.row(message)
		mark := w.r.proxy.count()
		paneEnv := []string{"HOME=" + w.role.home, "PATH=" + os.Getenv("PATH"), "DISPATCH_URL=" + w.r.url, "DISPATCH_TOKEN_FILE=" + w.pane}
		bridge := startHeldBridge(t, baseLegion, w.role.session, w.role.home, paneEnv)
		bridge.hangUp()
		for _, record := range w.r.proxy.since(t, mark) {
			if strings.Contains(record.Route, "held-reports") || record.Status/100 != 2 {
				t.Errorf("main's bridge made %s %s, answered %d %q; want no held report and no refusal", record.Method, record.Route, record.Status, record.Code)
			}
		}
		if line, shown := w.sessionLine(), w.heldLine(message); line != heldNone || shown != heldNone {
			t.Errorf("the live view shows session line %q and held line %q beside main's bridge, want none", line, shown)
		}
		if after := w.row(message); after != before {
			t.Errorf("the Send changed beside main's bridge:\nbefore: %s\nafter:  %s", before, after)
		}
	})
	t.Run("main's Dispatch, then the new one", func(t *testing.T) {
		w := newHeldWorld(t, 15*time.Minute, baseDispatch, nil)
		r := w.r
		message := w.send(w.role.session, true)
		var state string
		read := func() string {
			if err := w.db.QueryRow(t.Context(), `select state || ' ' || (reply_id is null)::text from message_deliveries where message_id = $1 and attempt = 1`, message).Scan(&state); err != nil {
				t.Fatalf("read the Send's attempt: %v", err)
			}
			return state
		}
		before := read()
		attemptRoute := "/api/v2/messages/" + message + "/deliveries/1/held-reports"
		mark := r.proxy.count()
		paneEnv := []string{"HOME=" + w.role.home, "PATH=" + os.Getenv("PATH"), "DISPATCH_URL=" + r.url, "DISPATCH_TOKEN_FILE=" + w.pane}
		bridge := startHeldBridge(t, w.legion, w.role.session, w.role.home, paneEnv)
		end := bridge.announce(message, 1)
		reports := testwait.Until(t, "the bridge sending its refused report again", func() ([]proxyRecord, bool) {
			bridge.alive("its report sent again")
			posts := heldReportsTo(r.proxy.since(t, mark), attemptRoute)
			return posts, len(posts) >= 2
		})
		for i, record := range reports {
			if record.Status != http.StatusNotFound {
				t.Errorf("main's Dispatch answered the bridge's report %d %d %q, want 404", i+1, record.Status, record.Code)
			}
		}
		if lines := strings.Count(bridge.logged(), "the held state of attempt 1 of message "+message); lines != 1 {
			t.Errorf("the bridge's pane names the refused report %d times, want once:\n%s", lines, bridge.logged())
		}
		if after := read(); after != before {
			t.Errorf("the Send's attempt reads %q beside main's Dispatch, want %q as stored", after, before)
		}
		r.dispatch.stop()
		r.dispatch.binary = testbuild.EnvoyBinary(t, "./cmd/dispatch")
		r.dispatch.start()
		upgraded := time.Now()
		testwait.Until(t, "the bridge's resend shown by the new Dispatch", func() (string, bool) {
			bridge.alive("its resend")
			line, shown := w.sessionLine(), w.heldLine(message)
			return line + " / " + shown, line == "1 undecided_input" && shown == "undecided_input"
		})
		if took := time.Since(upgraded); took > 30*time.Second {
			t.Errorf("the newest state showed %v after the new Dispatch started, want within 30 s", took.Round(time.Second))
		}
		end()
		bridge.hangUp()
	})
}
