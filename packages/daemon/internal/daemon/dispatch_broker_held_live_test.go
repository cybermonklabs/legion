//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claudebridge"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// heldStandInClaude is the Claude Code `legion claude-bridge` runs here: it answers the bridge's
// initialize, as cmd/legion's startClaudeBridge stand-in does, and then waits, so the bridge runs
// as it does beside an idle session.
const heldStandInClaude = `#!/bin/sh
IFS= read -r initialize || exit 3
case "$initialize" in
  *'"subtype":"initialize"'*'"request_id":"'*)
    request_id=${initialize#*\"request_id\":\"}
    request_id=${request_id%%\"*}
    printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s","response":{}}}\n' "$request_id"
    ;;
  *) exit 3 ;;
esac
exec sleep 86400
`

// heldRefusalLine opens the line the bridge prints on its pane when Dispatch refuses its session's
// held count (claudebridge's heldReports.post).
const heldRefusalLine = "Dispatch refused this session's held count: "

// heldCountBody is the body the bridge posts for its session's held count (claudebridge's
// heldSessionBody).
type heldCountBody struct {
	Actor  map[string]string `json:"actor"`
	Count  int               `json:"count"`
	Reason string            `json:"reason,omitempty"`
}

// heldAttemptBody is the body the bridge posts for one attempt's hold (claudebridge's
// heldAttemptBody).
type heldAttemptBody struct {
	Actor  map[string]string `json:"actor"`
	Held   bool              `json:"held"`
	Reason string            `json:"reason,omitempty"`
}

// heldNone is how the table writes a held state Dispatch does not hold, and a line the live view
// does not draw.
const heldNone = "none"

// TestAPaneBearerProvesNoBridgeSessionToHeldReports answers whether a held report that `legion
// claude-bridge` sends with a tmux pane's credential proves the bridge's Claude Code session, in a
// project that records proven sessions, and what the live view then shows. Under tmux the pane's
// DISPATCH_TOKEN_FILE is the copy of the daemon's dispatch_token_file that boot writes for every
// pane (runtime.WriteDispatchTokenFile), here the deployment's shared agent token, and the bridge
// presents it as a bearer (claudeBridgeHeldTransport). In a pod under DISPATCH_TOKEN_BROKER=1 the
// bridge trades the role's pod identity at the broker for a token naming its session instead, the
// control. The session is one of P's through the implementer role P's daemon publishes for it on
// P's issue, one of the ways Dispatch's held rule finds a session's projects
// (refuseUnprovenHeldReport).
//
// The bridge built from this checkout runs behind a stand-in Claude Code, and its start-up report
// of the session's held count, and the report it makes as it ends, are read at the proxy: with P's
// proven_sessions on, the pane's bearer is refused 403 HELD_NOT_PROVEN, which the bridge prints on
// the pane, and the broker's token is taken; with it off, the pane's bearer is taken. The bridge's
// bodies for the session's held count and for one attempt's hold, the reports a held Send makes,
// are then sent under each credential to the session route and the attempt route. The attempt is
// a person's direct message to the session, written as sent straight into Dispatch's tables as
// delivery_held_policy_test.go writes one: the rig's listener takes no send, and Dispatch holds no
// attempt for a session it could not deliver to that a bridge would hold.
//
// After each report the session's session_holds row and the attempt's held_reason are read from
// the database, and the live view's two reads as the web app makes them, as the person: the
// session's state (GET /api/v1/agents/states, useAgentStates), whose held_count and held_reason
// draw the session line while the count is positive and a reason is set
// (AgentConversationPage.tsx's session-held), and the session's conversations (GET
// /api/v1/agents/{session_id}/messages, agentMessagesQuery), whose latest attempt's held_reason
// draws the attempt's held line (AgentRuntimeThread.tsx's storedDeliveryNotice). For a sent attempt
// with no reply, receipt, withdrawal or reply reason, which the test requires of this one, the
// view's attemptOutcome is pending while held_reason is set, whose attemptLines carry heldNotice's
// line, and sent otherwise, which draws none. The states read lists only a session the listener
// lists, so the rig's listener here lists the bridge's session as live (heldListener).
func TestAPaneBearerProvesNoBridgeSessionToHeldReports(t *testing.T) {
	t.Parallel()
	var listed atomic.Pointer[string]
	listener := httptest.NewServer(heldListener(&listed))
	t.Cleanup(listener.Close)
	r := newDispatchBrokerRigWith(t, 15*time.Minute, []string{"ENVOY_URL=" + listener.URL})
	ctx := t.Context()
	legion := buildProofLegion(t, r.root, t.TempDir())
	role := r.registeredRole("bridge")
	listed.Store(&role.session)
	sessionRoute := "/api/v2/agents/" + role.session + "/held-reports"
	paneToken := r.file("pane-dispatch-token", r.dispatch.token)
	paneEnv := []string{"HOME=" + role.home, "PATH=" + os.Getenv("PATH"), "DISPATCH_URL=" + r.url, "DISPATCH_TOKEN_FILE=" + paneToken}
	podEnv := r.environment(role, "")
	const paneCredential, brokerCredential = "pane DISPATCH_TOKEN_FILE (shared agent token)", "broker trade (DISPATCH_TOKEN_BROKER=1)"

	proven := func(on bool) {
		t.Helper()
		method := http.MethodDelete
		if on {
			method = http.MethodPut
		}
		r.call(method, "/api/v1/projects/"+rigP+"/proven-sessions", true, nil, http.StatusOK, nil)
	}
	proven(true)
	subject, _ := r.daemonSubject()
	daemon, _ := r.daemonClient(subject)
	if err := daemon.PutRoleHolders(ctx, r.pIssue, []dispatch.RoleHolder{{Role: "implementer", Session: role.session}}); err != nil {
		t.Fatalf("P's daemon publishing %s as the implementer of %s: %v", role.session, r.pIssue, err)
	}

	db, err := pgx.Connect(ctx, r.dispatch.database)
	if err != nil {
		t.Fatalf("connect to Dispatch's database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close(ctx) })
	message := uuid.NewString()
	if _, err := db.Exec(ctx, `insert into messages (id, issue_key, author, body, target)
		values ($1, null, jsonb_build_object('kind', 'user', 'id', $2::text), 'A Send the bridge holds', $3)`,
		message, r.broker.Operator, "session:"+role.session); err != nil {
		t.Fatalf("write the person's direct message to %s: %v", role.session, err)
	}
	if _, err := db.Exec(ctx, `insert into message_deliveries (message_id, attempt, delivery, session_id, state)
		values ($1, 1, 'steer', $2, 'sent')`, message, role.session); err != nil {
		t.Fatalf("write the message's sent attempt to %s: %v", role.session, err)
	}
	attemptRoute := "/api/v2/messages/" + message + "/deliveries/1/held-reports"

	storedCount := func() string {
		t.Helper()
		var count int
		var reason *string
		err := db.QueryRow(ctx, `select held_count, held_reason from session_holds where session_id = $1`, role.session).Scan(&count, &reason)
		if errors.Is(err, pgx.ErrNoRows) {
			return "no row"
		}
		if err != nil {
			t.Fatalf("read %s's session_holds row: %v", role.session, err)
		}
		if reason == nil {
			return strconv.Itoa(count)
		}
		return strconv.Itoa(count) + " " + *reason
	}
	storedAttempt := func() string {
		t.Helper()
		var reason *string
		if err := db.QueryRow(ctx, `select held_reason from message_deliveries where message_id = $1 and attempt = 1`, message).Scan(&reason); err != nil {
			t.Fatalf("read the attempt's held_reason: %v", err)
		}
		if reason == nil {
			return heldNone
		}
		return *reason
	}

	// sessionLine reads the session's state as the live view does, and answers what its session
	// line shows, with listed false where the read lists no such session.
	sessionLine := func() (line string, listed bool) {
		t.Helper()
		var states struct {
			Items []struct {
				SessionID  string  `json:"session_id"`
				HeldCount  *int    `json:"held_count"`
				HeldReason *string `json:"held_reason"`
			} `json:"items"`
		}
		if status := r.heldPersonRead("/api/v1/agents/states?id="+url.QueryEscape(role.session), &states); status != http.StatusOK {
			return fmt.Sprintf("states read answered %d", status), false
		}
		for _, item := range states.Items {
			if item.SessionID != role.session {
				continue
			}
			if item.HeldCount == nil || *item.HeldCount <= 0 || item.HeldReason == nil {
				return heldNone, true
			}
			return strconv.Itoa(*item.HeldCount) + " " + *item.HeldReason, true
		}
		return "not listed", false
	}
	attemptLine := func() string {
		t.Helper()
		var conversations []struct {
			Message struct {
				ID         string `json:"id"`
				Deliveries []struct {
					Attempt               int     `json:"attempt"`
					SessionID             string  `json:"session_id"`
					State                 string  `json:"state"`
					ReplyID               *string `json:"reply_id"`
					WriteReceipt          *string `json:"write_receipt"`
					WriteReceiptExpiredAt *string `json:"write_receipt_expired_at"`
					WithdrawnAt           *string `json:"withdrawn_at"`
					ReplyReason           *string `json:"reply_reason"`
					HeldReason            *string `json:"held_reason"`
				} `json:"deliveries"`
			} `json:"message"`
		}
		if status := r.heldPersonRead("/api/v1/agents/"+url.PathEscape(role.session)+"/messages", &conversations); status != http.StatusOK {
			t.Fatalf("the live view's read of %s's conversations answered %d", role.session, status)
		}
		for _, conversation := range conversations {
			if conversation.Message.ID != message {
				continue
			}
			for _, d := range conversation.Message.Deliveries {
				if d.Attempt != 1 || d.SessionID != role.session {
					continue
				}
				if d.State != "sent" || d.ReplyID != nil || d.WriteReceipt != nil || d.WriteReceiptExpiredAt != nil || d.WithdrawnAt != nil || d.ReplyReason != nil {
					t.Fatalf("the attempt reads as %+v, want a sent attempt with no reply, receipt, withdrawal or reply reason", d)
				}
				if d.HeldReason == nil {
					return heldNone
				}
				return *d.HeldReason
			}
		}
		t.Fatalf("the live view's read of %s's conversations holds no attempt 1 of message %s", role.session, message)
		return ""
	}
	view := func() (string, string) {
		t.Helper()
		line, listed := sessionLine()
		if !listed {
			t.Fatalf("the live view's states read does not list %s: %s", role.session, line)
		}
		return line, attemptLine()
	}
	// Dispatch's copy of the listener's list is at most 5 s old, and may predate the listing.
	testwait.Until(t, "the live view's states read listing "+role.session, func() (string, bool) { return sessionLine() })

	columns := []string{"step", "credential", "proven_sessions", "request", "Authorization", "token's session", "status", "code",
		"session_holds after", "attempt held_reason after", "live view: session line", "live view: attempt held line"}
	var rows [][]string
	row := func(step, credential string, on bool, record proxyRecord) {
		session := ""
		if record.Scheme == "DPoP" {
			session = r.introspect(record.Token).Session
		}
		request, status := "(none)", ""
		if record.Method != "" {
			request, status = record.Method+" "+record.Route, strconv.Itoa(record.Status)
		}
		line, held := view()
		rows = append(rows, []string{step, credential, strconv.FormatBool(on), request, record.Scheme, session, status, record.Code,
			storedCount(), storedAttempt(), line, held})
	}
	require := func(step, route string, record proxyRecord, scheme string, status int, code string) {
		t.Helper()
		if record.Method != http.MethodPost || record.Route != route || record.Scheme != scheme || record.Status != status || record.Code != code {
			t.Errorf("%s: %s %s under %s answered %d %q, want POST %s under %s answered %d %q",
				step, record.Method, record.Route, record.Scheme, record.Status, record.Code, route, scheme, status, code)
		}
		if scheme == "DPoP" {
			if session := r.introspect(record.Token).Session; session != role.session {
				t.Errorf("%s: the broker's token names session %q, want the bridge's %s", step, session, role.session)
			}
		}
	}
	requireState := func(step, count, attempt, line, held string) {
		t.Helper()
		gotLine, gotHeld := view()
		got := []string{storedCount(), storedAttempt(), gotLine, gotHeld}
		if want := []string{count, attempt, line, held}; !slices.Equal(got, want) {
			t.Errorf("%s: session_holds, the attempt's held_reason, the session line and the attempt's held line are %q, want %q", step, got, want)
		}
	}

	requireState("before any report", "no row", heldNone, heldNone, heldNone)
	row("before any report", "", true, proxyRecord{})

	bridge := func(step, credential string, on bool, env []string, scheme string, status int, code string) string {
		t.Helper()
		mark := r.proxy.count()
		run := startHeldBridge(t, legion, role.session, role.home, env)
		first := testwait.Until(t, "the "+step+" bridge's start-up held report", func() (proxyRecord, bool) {
			run.alive("its start-up held report")
			reports := heldReportsTo(r.proxy.since(t, mark), sessionRoute)
			if len(reports) == 0 {
				return proxyRecord{}, false
			}
			return reports[0], true
		})
		require(step+", the start-up report", sessionRoute, first, scheme, status, code)
		if status/100 != 2 {
			testwait.Eventually(t, "the "+step+" bridge's line naming Dispatch's refusal", func() bool {
				run.alive("its line naming Dispatch's refusal")
				return strings.Contains(run.logged(), heldRefusalLine)
			})
		}
		run.hangUp()
		reports := heldReportsTo(r.proxy.since(t, mark), sessionRoute)
		for i, record := range reports {
			require(fmt.Sprintf("%s, report %d of %d", step, i+1, len(reports)), sessionRoute, record, scheme, status, code)
			row(fmt.Sprintf("%s, report %d of %d", step, i+1, len(reports)), credential, on, record)
		}
		if len(reports) < 2 {
			t.Errorf("%s: the bridge made %d held reports, want its start-up report and the one it makes as it ends", step, len(reports))
		}
		logged := run.logged()
		if refused := strings.Contains(logged, heldRefusalLine); refused != (status/100 != 2) {
			t.Errorf("%s: the bridge's pane shows a refusal %t, want %t:\n%s", step, refused, status/100 != 2, logged)
		}
		requireState(step, "no row", heldNone, heldNone, heldNone)
		return logged
	}

	paneRefused := bridge("pane bridge, proof rule on", paneCredential, true, paneEnv, "Bearer", http.StatusForbidden, "HELD_NOT_PROVEN")
	for _, want := range []string{"403", "HELD_NOT_PROVEN"} {
		if !strings.Contains(paneRefused, want) {
			t.Errorf("the pane bridge's refusal line does not name %s:\n%s", want, paneRefused)
		}
	}
	bridge("pod bridge, proof rule on", brokerCredential, true, podEnv, "DPoP", http.StatusOK, "")

	paneTransport := heldBearerFile{file: paneToken}
	brokerTransport := r.heldBrokerTransport(role)
	actor := map[string]string{"id": role.session, "kind": "session"}
	report := func(transport http.RoundTripper, route string, body any) proxyRecord {
		t.Helper()
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		records := r.during(func() {
			request, err := http.NewRequestWithContext(ctx, http.MethodPost, r.url+route, bytes.NewReader(encoded))
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Content-Type", "application/json")
			response, err := (&http.Client{Transport: transport, Timeout: 30 * time.Second}).Do(request)
			if err != nil {
				t.Fatalf("post %s: %v", route, err)
			}
			_ = response.Body.Close()
		})
		reports := heldReportsTo(records, route)
		if len(reports) != 1 {
			t.Fatalf("one post of %s reached the proxy as %d held reports", route, len(reports))
		}
		return reports[0]
	}
	const sessionReason, attemptReason = "behind_undecided", "record_unsaved"
	count := heldCountBody{Actor: actor, Count: 4, Reason: sessionReason}
	countClear := heldCountBody{Actor: actor, Count: 0}
	hold := heldAttemptBody{Actor: actor, Held: true, Reason: attemptReason}
	holdClear := heldAttemptBody{Actor: actor, Held: false}
	sessionHeld := "4 " + sessionReason
	steps := []struct {
		step, credential string
		on               bool
		transport        http.RoundTripper
		route            string
		body             any
		scheme           string
		status           int
		code             string
		// count and attempt are session_holds and the attempt's held_reason after the step; line
		// and held what the live view's session line and attempt's held line show then.
		count, attempt, line, held string
	}{
		{"pane bearer, session count 4", paneCredential, true, paneTransport, sessionRoute, count, "Bearer", http.StatusForbidden, "HELD_NOT_PROVEN", "no row", heldNone, heldNone, heldNone},
		{"pane bearer, attempt held", paneCredential, true, paneTransport, attemptRoute, hold, "Bearer", http.StatusForbidden, "HELD_NOT_PROVEN", "no row", heldNone, heldNone, heldNone},
		{"broker token, session count 4", brokerCredential, true, brokerTransport, sessionRoute, count, "DPoP", http.StatusOK, "", sessionHeld, heldNone, sessionHeld, heldNone},
		{"broker token, attempt held", brokerCredential, true, brokerTransport, attemptRoute, hold, "DPoP", http.StatusOK, "", sessionHeld, attemptReason, sessionHeld, attemptReason},
		{"pane bearer, session clear", paneCredential, true, paneTransport, sessionRoute, countClear, "Bearer", http.StatusForbidden, "HELD_NOT_PROVEN", sessionHeld, attemptReason, sessionHeld, attemptReason},
		{"pane bearer, attempt clear", paneCredential, true, paneTransport, attemptRoute, holdClear, "Bearer", http.StatusForbidden, "HELD_NOT_PROVEN", sessionHeld, attemptReason, sessionHeld, attemptReason},
		{"broker token, session clear", brokerCredential, true, brokerTransport, sessionRoute, countClear, "DPoP", http.StatusOK, "", "no row", attemptReason, heldNone, attemptReason},
		{"broker token, attempt clear", brokerCredential, true, brokerTransport, attemptRoute, holdClear, "DPoP", http.StatusOK, "", "no row", heldNone, heldNone, heldNone},
		{"pane bearer, session count 4", paneCredential, false, paneTransport, sessionRoute, count, "Bearer", http.StatusOK, "", sessionHeld, heldNone, sessionHeld, heldNone},
		{"pane bearer, attempt held", paneCredential, false, paneTransport, attemptRoute, hold, "Bearer", http.StatusOK, "", sessionHeld, attemptReason, sessionHeld, attemptReason},
		{"pane bearer, session clear", paneCredential, false, paneTransport, sessionRoute, countClear, "Bearer", http.StatusOK, "", "no row", attemptReason, heldNone, attemptReason},
		{"pane bearer, attempt clear", paneCredential, false, paneTransport, attemptRoute, holdClear, "Bearer", http.StatusOK, "", "no row", heldNone, heldNone, heldNone},
	}
	ruleOn := true
	for _, s := range steps {
		if s.on != ruleOn {
			proven(s.on)
			ruleOn = s.on
		}
		step := s.step
		if !s.on {
			step += ", proof rule off"
		}
		record := report(s.transport, s.route, s.body)
		require(step, s.route, record, s.scheme, s.status, s.code)
		requireState(step, s.count, s.attempt, s.line, s.held)
		row(step, s.credential, s.on, record)
	}
	paneTaken := bridge("pane bridge, proof rule off", paneCredential, false, paneEnv, "Bearer", http.StatusOK, "")

	p := r.report("Held reports of a tmux pane's bearer and of the broker's token, and what the live view shows")
	p.say("Session %s is the implementer of %s, which P's daemon published under its broker token, so P is one of its projects. The pane's DISPATCH_TOKEN_FILE holds the deployment's shared agent token; the pod's bridge trades its role's pod identity at the broker. Each `bridge` step runs `legion claude-bridge` built from this checkout behind a stand-in Claude Code; every other step posts the bridge's own body for the session's held count or for attempt 1 of message %s, a person's direct message to the session written as sent.", role.session, r.pIssue, message)
	p.say("The live view columns are the web app's two reads as the person: GET /api/v1/agents/states?id=%s, whose held_count and held_reason draw the session line while the count is positive, and GET /api/v1/agents/%s/messages, whose attempt's held_reason draws its held line; `none` is no line.", role.session, role.session)
	p.table("Held reports", columns, rows)
	p.say("What the pane bridge printed with the proof rule on:")
	p.quote(paneRefused)
	p.say("What the pane bridge printed with the proof rule off:")
	p.quote(paneTaken)
	p.write("held-proof")
	// A remote or CI run keeps go test's output and not TMPDIR, and this table is the row's answer.
	t.Log(p.text.String())
}

// heldListener stands in for the Envoy listener as rigListener does, but its session list holds
// the session listed names, once set, as live, as the listener lists a running session.
func heldListener(listed *atomic.Pointer[string]) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session := listed.Load()
		if r.Method != http.MethodGet || r.URL.Path != "/v1/sessions" || session == nil {
			rigListener(w, r)
			return
		}
		now := time.Now().UnixMilli()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]listenerwire.SessionInfo{{
			SessionID: *session, State: "live", MachineID: "rig-pane", Host: "rig-pane", Dir: "/",
			Title: "the bridge's session", Capabilities: []string{}, Topics: []string{}, Roles: []string{},
			UpdatedAt: now, LastSeen: now,
		}})
	})
}

// heldPersonRead is GET path at Dispatch as the person every token of the rig acts for, as the web
// app reads it with that person's sign-in, outside the proxy. It answers the status, and decodes a
// 200's body into into.
func (r *dispatchBrokerRig) heldPersonRead(path string, into any) int {
	r.t.Helper()
	request, err := http.NewRequest(http.MethodGet, r.dispatch.base+path, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("X-Dispatch-User", r.broker.Operator)
	response, err := r.direct.Do(request)
	if err != nil {
		r.t.Fatalf("Dispatch GET %s: %v", path, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return response.StatusCode
	}
	if err := json.NewDecoder(response.Body).Decode(into); err != nil {
		r.t.Fatalf("decode Dispatch's answer to GET %s: %v", path, err)
	}
	return response.StatusCode
}

// heldReportsTo is every record of records that posts to route.
func heldReportsTo(records []proxyRecord, route string) []proxyRecord {
	var reports []proxyRecord
	for _, record := range records {
		if record.Method == http.MethodPost && record.Route == route {
			reports = append(reports, record)
		}
	}
	return reports
}

// heldBearerFile presents the token in file as a bearer, as the bridge does under tmux with the
// pane's DISPATCH_TOKEN_FILE (cmd/legion's heldBearerTransport).
type heldBearerFile struct{ file string }

func (b heldBearerFile) RoundTrip(request *http.Request) (*http.Response, error) {
	data, err := os.ReadFile(b.file)
	if err != nil {
		if request.Body != nil {
			_ = request.Body.Close()
		}
		return nil, err
	}
	presented := request.Clone(request.Context())
	presented.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(data)))
	return http.DefaultTransport.RoundTrip(presented)
}

// heldBrokerTransport presents a token the broker issues for role's session, traded with role's
// pod identity and key, as the bridge does in a pod under DISPATCH_TOKEN_BROKER=1 (cmd/legion's
// claudeBridgeHeldTransport).
func (r *dispatchBrokerRig) heldBrokerTransport(role *rigRole) http.RoundTripper {
	r.t.Helper()
	getenv := getenvOf(map[string]string{
		cipherclient.IdentityVar: cipherclient.IdentityKubernetes, cipherclient.MachineTokenFileVar: role.subject,
		cipherclient.KeyDirVar: role.keyDir,
	})
	identity, err := cipherclient.MachineIdentity(getenv)
	if err != nil {
		r.t.Fatal(err)
	}
	key, err := cipherclient.MachineKey(getenv)
	if err != nil {
		r.t.Fatal(err)
	}
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(r.broker.URL), Key: key, Subject: identity, Session: role.session,
		NoLauncherCredential: true, HTTP: cipherclient.HTTPClient(), Log: quietLogger(),
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return cipherclient.NewTokenTransport(client, http.DefaultTransport)
}

// heldBridge is one run of `legion claude-bridge`: its process, the file its stderr, the pane's
// text, goes to, the TMPDIR its inbox's socket is made under, and a channel closed once it exits.
type heldBridge struct {
	t       *testing.T
	command *exec.Cmd
	stderr  string
	tmp     string
	exited  chan struct{}
}

// startHeldBridge starts legion's claude-bridge for session in env, behind heldStandInClaude, under
// a TMPDIR with room for its inbox's socket and a Claude configuration directory of its own. env
// is the whole of the pane's environment besides those two, so no variable of the test's own, and
// no session table it names, reaches the bridge.
func startHeldBridge(t *testing.T, legion, session, dir string, env []string) *heldBridge {
	t.Helper()
	return startHeldBridgeWith(t, legion, session, dir, env, nil)
}

// startHeldBridgeWith is startHeldBridge with journal appended first to the delivery journal the
// bridge opens in its configuration directory (claudelaunch.JournalPath), as an earlier bridge of
// the session left it.
func startHeldBridgeWith(t *testing.T, legion, session, dir string, env []string, journal []claudebridge.JournalRecord) *heldBridge {
	t.Helper()
	scratch := t.TempDir()
	claude := filepath.Join(scratch, "claude")
	if err := execfile.Write(claude, []byte(heldStandInClaude), 0o755); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(scratch, "claude-config")
	if err := os.Mkdir(config, 0o700); err != nil {
		t.Fatal(err)
	}
	if len(journal) > 0 {
		j, err := claudebridge.OpenJournal(t.Context(), claudebridge.JournalOptions{Path: claudelaunch.JournalPath(config, session)})
		if err != nil {
			t.Fatalf("open the bridge's journal: %v", err)
		}
		if err := j.Append(journal...); err != nil {
			t.Fatalf("seed the bridge's journal: %v", err)
		}
		if err := j.Close(); err != nil {
			t.Fatalf("close the bridge's journal: %v", err)
		}
	}
	stdout, err := os.Create(filepath.Join(scratch, "stdout"))
	if err != nil {
		t.Fatal(err)
	}
	defer stdout.Close()
	b := &heldBridge{t: t, stderr: filepath.Join(scratch, "stderr"), tmp: testtmp.Dir(t, claudebridge.InboxLongestPath), exited: make(chan struct{})}
	stderr, err := os.Create(b.stderr)
	if err != nil {
		t.Fatal(err)
	}
	defer stderr.Close()
	b.command = exec.Command(legion, "claude-bridge", "--", claude, "--resume", session)
	b.command.Dir = dir
	b.command.Env = append(append([]string(nil), env...), "TMPDIR="+b.tmp, "CLAUDE_CONFIG_DIR="+config)
	b.command.Stdout, b.command.Stderr = stdout, stderr
	// Its own process group, so the cleanup kills Claude Code with it whatever the bridge did.
	b.command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := b.command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := b.command.Start(); err != nil {
		t.Fatalf("start legion claude-bridge: %v", err)
	}
	go func() {
		_ = b.command.Wait()
		close(b.exited)
	}()
	t.Cleanup(func() {
		_ = syscall.Kill(-b.command.Process.Pid, syscall.SIGKILL)
		<-b.exited
		_ = stdin.Close()
	})
	return b
}

func (b *heldBridge) logged() string {
	raw, _ := os.ReadFile(b.stderr)
	return string(raw)
}

// alive fails the test where the bridge has exited before what it was awaited for.
func (b *heldBridge) alive(what string) {
	b.t.Helper()
	select {
	case <-b.exited:
		b.t.Fatalf("the bridge exited (%v) before %s:\n%s", b.command.ProcessState, what, b.logged())
	default:
	}
}

// hangUp gives the bridge SIGHUP, as a tmux pane's processes get when the pane goes, and waits for
// it to exit.
func (b *heldBridge) hangUp() {
	b.t.Helper()
	if err := b.command.Process.Signal(syscall.SIGHUP); err != nil {
		b.t.Fatal(err)
	}
	select {
	case <-b.exited:
	case <-time.After(testwait.Bounded(b.t, time.Minute, 30*time.Second)):
		b.t.Fatalf("the bridge did not exit within a minute of SIGHUP:\n%s", b.logged())
	}
}
