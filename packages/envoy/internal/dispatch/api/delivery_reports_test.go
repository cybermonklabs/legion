package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	deliveryReportsPath = "/api/v2/delivery-reports"
	reportingListener   = "system:serviceaccount:envoy:listener-one"
	secondListener      = "system:serviceaccount:envoy:listener-two"
	reportMachine       = "m1"
	otherReportMachine  = "m2"
	reportedTarget      = "session:s-beta"
	withheldReason      = "project_not_held"
	shownReason         = "btw_shown_as_comment"
)

type reportStream struct {
	mu         sync.Mutex
	stored     map[string]string
	arrived    chan string
	release    chan struct{}
	registry   map[string]any
	successors map[string]any
	down       map[string]bool
}

func (l *reportStream) answer(path string, body []byte) (int, any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.down[path] {
		return http.StatusServiceUnavailable, map[string]any{"error": "the message bus did not answer"}
	}
	if session, ok := strings.CutPrefix(path, "/v1/registry/"); ok && l.registry[session] != nil {
		return http.StatusOK, l.registry[session]
	}
	if named, ok := strings.CutPrefix(path, "/v1/sessions/"); ok && strings.HasSuffix(named, "/successors") {
		session := strings.TrimSuffix(named, "/successors")
		if l.successors[session] != nil {
			return http.StatusOK, l.successors[session]
		}
		return http.StatusOK, listenerwire.SessionSuccessors{SessionID: session, Successors: []string{}}
	}
	var send listenerwire.SendRequest
	var frame sessionFrame
	if path != "/v1/messages/send" || json.Unmarshal(body, &send) != nil || send.Payload == nil ||
		json.Unmarshal([]byte(*send.Payload), &frame) != nil {
		return 0, nil
	}
	id, event := send.TargetSession+"|"+send.IdempotencyKey, fmt.Sprintf("stored-%d", len(l.stored)+1)
	if frame.Delivery.EventKey != "" {
		id = strings.Join([]string{send.TargetSession, frame.Delivery.CommentID, frame.Delivery.Target, frame.Delivery.Mode}, "|")
		if frame.Delivery.RetryNumber != nil {
			id += "|" + frame.Delivery.RetryKey
		}
		event = frame.Delivery.EventID
	}
	first, repeat := l.stored[id]
	if !repeat {
		first = event
		l.stored[id] = first
	}
	if arrived, release := l.arrived, l.release; arrived != nil {
		l.arrived, l.release = nil, nil
		l.mu.Unlock()
		arrived <- first
		<-release
		l.mu.Lock()
	}
	return http.StatusOK, map[string]any{
		"event_id": first, "recipient": send.TargetSession, "recipient_state": "live", "state": "connected", "duplicate": repeat,
	}
}

func (l *reportStream) holdNextAnswer() (stored <-chan string, release func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	arrived, held := make(chan string, 1), make(chan struct{})
	l.arrived, l.release = arrived, held
	return arrived, sync.OnceFunc(func() { close(held) })
}

func (l *reportStream) set(change func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	change()
}

type reportRig struct {
	*inventoryRig
	stream        *reportStream
	issuer        *serviceTokenIssuer
	first, second string
	unlisted      string
}

func newReportRig(t *testing.T, opened *store.Store) *reportRig {
	t.Helper()
	return newReportRigWith(t, opened, testServerOptions{})
}

func newReportRigWith(t *testing.T, opened *store.Store, options testServerOptions) *reportRig {
	t.Helper()
	database := storetest.Reopened(t, opened, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams[model.DeliveryClaimLapseSetting] = "1 hour"
	})
	modes := []string{"aside", "btw", "steer"}
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		"s-alpha": {title: "alpha", capabilities: modes},
		"s-beta":  {title: "beta", capabilities: modes},
	}, map[string]string{"r-alpha": "s-alpha"})
	issuer := newServiceTokenIssuer(t)
	options.store, options.oidc = database, issuer.verifier(t)
	options = withReportListeners(options, map[ServiceSubject]string{
		{Subject: reportingListener}: reportMachine, {Subject: secondListener}: otherReportMachine,
	})
	rig := &inventoryRig{intentRig: newIntentRig(t, "PAIR", listener, nil, options), commits: &deliveryCommits{database: database}}
	rig.served.beforeDeliveryCommit = rig.commits.beforeCommit
	stream := &reportStream{stored: map[string]string{}, registry: map[string]any{}, successors: map[string]any{}, down: map[string]bool{}}
	rig.listened.answerWith(stream.answer)
	return &reportRig{
		inventoryRig: rig, stream: stream, issuer: issuer,
		first: issuer.mintAs(t, reportingListener), second: issuer.mintAs(t, secondListener),
		unlisted: issuer.mintAs(t, serviceTokenSubject),
	}
}

type reportedFrame struct {
	kind, post, target, mode, event string
	attempt                         int
}

func (f reportedFrame) report(session, reason string) map[string]any {
	return map[string]any{
		"session_id": session, "post": map[string]any{"kind": f.kind, "id": f.post}, "target": f.target,
		"attempt": f.attempt, "mode": f.mode, "event_id": f.event, "reason": reason,
	}
}

func (rig *reportRig) requireRecorded(t *testing.T, what string, report map[string]any, want int) {
	t.Helper()
	response := agentRequest(t, rig.handler, http.MethodPost, deliveryReportsPath, report, rig.first)
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s, want 200", what, response.Code, response.Body.String())
	}
	if got := decodeBody[struct {
		Recorded *int `json:"recorded"`
	}](t, response).Recorded; got == nil || *got != want {
		t.Errorf("%s answered %s, want recorded %d", what, response.Body.String(), want)
	}
}

func (rig *reportRig) relayAttempt(t *testing.T, post string, attempt int) error {
	t.Helper()
	ctx := testwait.Context(t)
	intents, err := readDeliveryIntents(ctx, rig.database.Pool, `post_id = $1 and attempt = $2 and state = 'pending'`, post, attempt)
	if err != nil {
		return err
	}
	if len(intents) != 1 {
		return fmt.Errorf("post %s has %d pending intents for attempt %d, want 1", post, len(intents), attempt)
	}
	_, err = rig.served.background().RelayIntent(ctx, intents[0], nil, model.Fence{})
	return err
}

func (rig *reportRig) requireAttempts(t *testing.T, what, kind, post string, want ...string) {
	t.Helper()
	table, column := "comment_deliveries", "comment_id"
	if kind == listenerwire.DispatchPostMessage {
		table, column = "message_deliveries", "message_id"
	}
	got := enterPostAttemptAddresses(t, rig.database, `
		select format('%s %s%s in %s%s', attempt, state, coalesce(': ' || error, ''), coalesce(envelope_id, 'nothing'),
		              case when duplicate then ', a repeat' else '' end)
		from `+table+` where `+column+` = $1 order by attempt`, post)
	if !slices.Equal(got, want) {
		t.Errorf("%s: the attempts are\n  %q\nwant\n  %q", what, got, want)
	}
}

func (rig *reportRig) newestReceipt(t *testing.T, post string) string {
	t.Helper()
	return readText(t, rig.database, `
		select format('%s of attempt %s %s%s', type, payload ->> 'attempt', payload ->> 'state', coalesce(': ' || (payload ->> 'error'), ''))
		from events where type in ('comment.delivery', 'message.delivery')
		  and coalesce(payload ->> 'comment_id', payload ->> 'message_id') = $1
		order by id desc limit 1`, post)
}

type reportedPostRow struct {
	name, route, receipt string
	oneKeyForEachMode    bool
	open                 func(testing.TB) *store.Store
	write                func(t *testing.T, rig *reportRig) reportedFrame
}

func reportedPostRows() []reportedPostRow {
	mention := func(t *testing.T, rig *reportRig) reportedFrame {
		return reportedFrame{
			kind: listenerwire.DispatchPostComment, post: markedComment(t, rig.inventoryRig, "steer", reportedTarget),
			target: reportedTarget, mode: "steer", attempt: 1,
		}
	}
	return []reportedPostRow{
		{"a mention with no key form", commentPath, "comment.delivery", false, func(t testing.TB) *store.Store { return storetest.Open(t) }, mention},
		{"a marked mention", commentPath, "comment.delivery", true, storetest.OpenRelease1Mapping, mention},
		{"an issue's message", messagePath, "message.delivery", true, func(t testing.TB) *store.Store { return storetest.Open(t) },
			func(t *testing.T, rig *reportRig) reportedFrame {
				return reportedFrame{
					kind: listenerwire.DispatchPostMessage, target: reportedTarget, mode: "steer", attempt: 1,
					post: createIssueMessage(t, rig.handler, rig.issue, map[string]any{
						"body": "Please check the plan.", "target": reportedTarget, "delivery": "steer",
					}, "alice").ID,
				}
			}},
		{"a direct message", messagePath, "message.delivery", true, func(t testing.TB) *store.Store { return storetest.Open(t) },
			func(t *testing.T, rig *reportRig) reportedFrame {
				return reportedFrame{
					kind: listenerwire.DispatchPostMessage, target: "session:s-alpha", mode: "steer", attempt: 1,
					post: enterPostAttemptDirectMessage(t, rig.inventoryRig),
				}
			}},
	}
}

func (f reportedFrame) session() string { return strings.TrimPrefix(f.target, "session:") }

func TestAWithheldSendAndItsLaterRepeatReadNotDelivered(t *testing.T) {
	t.Parallel()
	for _, row := range reportedPostRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newReportRig(t, row.open(t))
			frame := row.write(t, rig)
			if err := rig.relayAttempt(t, frame.post, 1); err != nil {
				t.Fatalf("relay the first attempt: %v", err)
			}
			frame.event = readText(t, rig.database, `
				select envelope_id from (select comment_id as post, attempt, envelope_id from comment_deliveries
				                         union all select message_id, attempt, envelope_id from message_deliveries) sent
				where post = $1 and attempt = 1 and envelope_id is not null limit 1`, frame.post)
			withheld := "1 failed: " + withheldReason + " in nothing"

			rig.requireRecorded(t, "the report", frame.report(frame.session(), withheldReason), 1)
			rig.requireAttempts(t, "after the report", frame.kind, frame.post, withheld)
			if got, want := rig.newestReceipt(t, frame.post), row.receipt+" of attempt 1 failed: "+withheldReason; got != want {
				t.Errorf("the newest receipt is %q, want %q", got, want)
			}
			receipts := len(deliveryReceipts(t, rig.database, frame.post))
			rig.requireRecorded(t, "the same report again", frame.report(frame.session(), withheldReason), 0)
			rig.requireRecorded(t, "a report under another reason", frame.report(frame.session(), "not_in_project"), 0)
			if again := len(deliveryReceipts(t, rig.database, frame.post)); again != receipts {
				t.Errorf("the repeated reports appended %d receipts, want none", again-receipts)
			}

			pressRetry(t, rig.inventoryRig, row.route, frame.post, "steer")
			if err := rig.relayAttempt(t, frame.post, 2); err != nil {
				t.Fatalf("relay the Retry: %v", err)
			}
			rig.requireAttempts(t, "after a Retry that the stream answers as a repeat", frame.kind, frame.post,
				withheld, "2 failed: "+withheldReason+" in nothing, a repeat")

			pressRetry(t, rig.inventoryRig, row.route, frame.post, "aside")
			if err := rig.relayAttempt(t, frame.post, 3); err != nil {
				t.Fatalf("relay the Retry in another mode: %v", err)
			}
			otherMode := "failed"
			if row.oneKeyForEachMode {
				otherMode = "sent"
			}
			if got := readText(t, rig.database, `
				select state from (select comment_id as post, attempt, state from comment_deliveries
				                   union all select message_id, attempt, state from message_deliveries) sent
				where post = $1 and attempt = 3 limit 1`, frame.post); got != otherMode {
				t.Errorf("a Retry in another mode reads %q, want %q", got, otherMode)
			}
		})
	}
}

func TestAReportThatLandsBeforeTheOutcomeStands(t *testing.T) {
	t.Parallel()
	for _, row := range reportedPostRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newReportRig(t, row.open(t))
			frame := row.write(t, rig)
			stored, release := rig.stream.holdNextAnswer()
			defer release()
			first := make(chan error, 1)
			go func() { first <- rig.relayAttempt(t, frame.post, 1) }()
			frame.event = testwait.Receive(t, "the first send to be stored", stored)

			repeatMode := "aside"
			if row.oneKeyForEachMode {
				repeatMode = "steer"
			}
			pressRetry(t, rig.inventoryRig, row.route, frame.post, repeatMode)
			if err := rig.relayAttempt(t, frame.post, 2); err != nil {
				t.Fatalf("relay the Retry: %v", err)
			}
			rig.requireAttempts(t, "before the report", frame.kind, frame.post, "1 pending in nothing", "2 sent in nothing, a repeat")

			want := []string{"1 failed: " + withheldReason + " in nothing", "2 failed: " + withheldReason + " in nothing, a repeat"}
			rig.requireRecorded(t, "the report", frame.report(frame.session(), withheldReason), 2)
			rig.requireAttempts(t, "after the report", frame.kind, frame.post, want...)
			release()
			if err := testwait.Receive(t, "the first send's outcome to be recorded", first); err != nil {
				t.Fatalf("relay the first attempt: %v", err)
			}
			rig.requireAttempts(t, "after the late sent record", frame.kind, frame.post, want...)
		})
	}
}

func TestAReportWaitsForTheSenderOfItsAttempt(t *testing.T) {
	t.Parallel()
	rig := newReportRig(t, storetest.OpenRelease1Mapping(t))
	const own = "session:s-alpha"
	direct := enterPostAttemptDirectMessage(t, rig.inventoryRig)
	moved := movedMessages(t, rig.inventoryRig, own)[0]
	storetest.CarryRelease1Posts(t, rig.database, direct)
	execRows(t, rig.database, 1, `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee,
		                              reason, delivery, connected_only, dedupe_id, claimed_at)
		select 'comment', post_id, target, attempt, event_id, event_owner, event_seq, addressee,
		       'mention', delivery, connected_only, dedupe_id, claimed_at
		from delivery_intents where post_id = $1 and post_kind = 'message' and state = 'pending'`, direct)
	mentioned := movedReply(t, rig.inventoryRig, moved, "steer", reportedTarget)
	retried := movedReply(t, rig.inventoryRig, moved, "steer", reportedTarget)
	failFirstAttempts(t, rig.inventoryRig, retried, 1)
	for _, post := range []string{retried, moved} {
		if attempt := pressRetry(t, rig.inventoryRig, messagePath, post, "steer"); attempt != 2 {
			t.Fatalf("the message Retry of %s is attempt %d, want 2", post, attempt)
		}
	}
	const withheld = " steer failed: " + withheldReason
	for _, row := range []struct {
		name   string
		sender senderRow
		frame  reportedFrame
		want   []string
	}{
		{"a direct post's frame that release 1 sends", commentRelayRow,
			reportedFrame{kind: listenerwire.DispatchPostMessage, post: direct, target: own, attempt: 1}, []string{own + "/1=1" + withheld}},
		{"a mention's frame", commentRelayRow,
			reportedFrame{kind: listenerwire.DispatchPostComment, post: mentioned, target: reportedTarget, attempt: 1},
			[]string{reportedTarget + "/1=1" + withheld}},
		{"a mention's frame that a message Retry sends", messageRelayRow,
			reportedFrame{kind: listenerwire.DispatchPostComment, post: retried, target: reportedTarget, attempt: 2},
			[]string{reportedTarget + "/1=1 steer failed: refused", reportedTarget + "/2=2" + withheld}},
		{"a message's frame that a message Retry sends", messageRelayRow,
			reportedFrame{kind: listenerwire.DispatchPostMessage, post: moved, target: own, attempt: 2},
			[]string{own + "/1=1 steer sent", own + "/2=2" + withheld}},
	} {
		t.Run(row.name, func(t *testing.T) {
			frame := row.frame
			frame.mode, frame.event = "steer", "frame-of-"+frame.post
			handler, pid := oneConnectionHandler(t, rig.served.deps)
			requireWaitForSender(t, rig.inventoryRig, row.sender, frame.post, frame.attempt, pid, http.StatusOK, func() *httptest.ResponseRecorder {
				return agentRequest(t, handler, http.MethodPost, deliveryReportsPath, frame.report(frame.session(), withheldReason), rig.first)
			})
			requireMovedAttempts(t, "after the sender's renewal and the report", rig.database, frame.post, row.want...)
		})
	}
}

func (rig *reportRig) sentMention(t *testing.T, mode, target string) reportedFrame {
	t.Helper()
	frame := reportedFrame{
		kind: listenerwire.DispatchPostComment, post: markedComment(t, rig.inventoryRig, mode, target), target: target, mode: mode, attempt: 1,
	}
	if err := rig.relayAttempt(t, frame.post, 1); err != nil {
		t.Fatalf("relay the mention: %v", err)
	}
	frame.event = readText(t, rig.database, `select envelope_id from comment_deliveries where comment_id = $1 and attempt = 1`, frame.post)
	return frame
}

func TestAReportFromAnyoneButTheSessionsListenerChangesNothing(t *testing.T) {
	t.Parallel()
	rig := newReportRig(t, storetest.OpenRelease1Mapping(t))
	frame := rig.sentMention(t, "steer", reportedTarget)
	sent := "1 sent in " + frame.event
	valid := frame.report("s-beta", withheldReason)
	changed := func(member string, value any) map[string]any {
		report := frame.report("s-beta", withheldReason)
		report[member] = value
		return report
	}
	sendTo := func(handler http.Handler, token string, report map[string]any) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			return agentRequest(t, handler, http.MethodPost, deliveryReportsPath, report, token)
		}
	}
	listener := func(token string, report map[string]any) func() *httptest.ResponseRecorder {
		return sendTo(rig.handler, token, report)
	}
	noListDeps := rig.served.deps
	noListDeps.ListenerAccounts = nil
	noList, _ := oneConnectionHandler(t, noListDeps)
	for _, row := range []struct {
		name   string
		send   func() *httptest.ResponseRecorder
		status int
		code   string
	}{
		{"a person", func() *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodPost, deliveryReportsPath, valid, "alice")
		}, http.StatusForbidden, "SERVICE_CALLER_REQUIRED"},
		{"the session under the agents' token", func() *httptest.ResponseRecorder {
			return bearerRequest(t, rig.handler, http.MethodPost, deliveryReportsPath, valid)
		}, http.StatusForbidden, "SERVICE_CALLER_REQUIRED"},
		{"no credential", func() *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodPost, deliveryReportsPath, valid, "")
		}, http.StatusUnauthorized, ""},
		{"an unlisted service account", listener(rig.unlisted, valid), http.StatusUnauthorized, "UNAUTHORIZED"},
		{"an unlisted service account that names the session's machine", listener(rig.unlisted, changed("machine_id", reportMachine)),
			http.StatusUnauthorized, "UNAUTHORIZED"},
		{"the session's listener while the list is empty", sendTo(noList, rig.first, valid), http.StatusUnauthorized, "UNAUTHORIZED"},
		{"the session's listener while the list is empty, its machine named", sendTo(noList, rig.first, changed("machine_id", reportMachine)),
			http.StatusUnauthorized, "UNAUTHORIZED"},
		{"the listener of another machine", listener(rig.second, valid), http.StatusForbidden, "NOT_AUTHOR"},
		{"another machine named in the body", listener(rig.second, changed("machine_id", reportMachine)), http.StatusForbidden, "NOT_AUTHOR"},
		{"a session the listener does not know", listener(rig.first, changed("session_id", "s-gone")), http.StatusForbidden, "NOT_AUTHOR"},
		{"a session that did not replace the target", listener(rig.first, changed("session_id", "s-alpha")), http.StatusForbidden, "NOT_AUTHOR"},
		{"an unknown reason", listener(rig.first, changed("reason", "not_admitted")), http.StatusBadRequest, "INVALID_BODY"},
		{"no reason", listener(rig.first, changed("reason", "")), http.StatusBadRequest, "INVALID_BODY"},
		{"no event id", listener(rig.first, changed("event_id", "")), http.StatusBadRequest, "INVALID_BODY"},
		{"an attempt the comment does not have", listener(rig.first, changed("attempt", 7)), http.StatusNotFound, "DELIVERY_NOT_FOUND"},
		{"a post that is not there", listener(rig.first, changed("post", map[string]any{
			"kind": "comment", "id": "00000000-0000-4000-8000-000000000001",
		})), http.StatusNotFound, "DELIVERY_NOT_FOUND"},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := row.send()
			if response.Code != row.status || (row.code != "" && responseCode(t, response) != row.code) {
				t.Errorf("status=%d body=%s, want %d %s", response.Code, response.Body.String(), row.status, row.code)
			}
			rig.requireAttempts(t, "after the refusal", frame.kind, frame.post, sent)
		})
	}
	t.Run("a refused report leaves nothing for a later repeat", func(t *testing.T) {
		pressRetry(t, rig.inventoryRig, commentPath, frame.post, "steer")
		if err := rig.relayAttempt(t, frame.post, 2); err != nil {
			t.Fatalf("relay the Retry: %v", err)
		}
		rig.requireAttempts(t, "after the Retry", frame.kind, frame.post, sent, "2 sent in nothing, a repeat")
	})
}

func TestAReportComesFromTheListedAccountsOwnIssuer(t *testing.T) {
	t.Parallel()
	rig := newReportRig(t, storetest.OpenRelease1Mapping(t))
	frame := rig.sentMention(t, "steer", reportedTarget)
	report := frame.report("s-beta", withheldReason)
	other := newServiceTokenIssuer(t)
	deps := rig.served.deps
	deps.OIDC = oidc.NewVerifierSet([]oidc.NamedIssuer{{Name: "first", URL: rig.issuer.URL()}, {Name: "other", URL: other.URL()}},
		serviceTokenAudience, oidc.WithWaitArm(testwait.BoundArm(t)))
	deps.ListenerAccounts = ListenerAccounts{{Issuer: "first", Subject: reportingListener}: reportMachine}
	rig.handler, _ = oneConnectionHandler(t, deps)

	requireRefused(t, agentRequest(t, rig.handler, http.MethodPost, deliveryReportsPath, report, other.mintAs(t, reportingListener)),
		http.StatusUnauthorized, "UNAUTHORIZED")
	rig.requireAttempts(t, "after the other issuer's report", frame.kind, frame.post, "1 sent in "+frame.event)
	rig.requireRecorded(t, "the listed account's report", report, 1)
	rig.requireAttempts(t, "after the listed account's report", frame.kind, frame.post, "1 failed: "+withheldReason+" in nothing")
}

func TestAListedListenerReportsWhicheverOtherListIsSet(t *testing.T) {
	t.Parallel()
	const otherAccount = "system:serviceaccount:agent-secrets:broker"
	other := []ServiceSubject{{Subject: otherAccount}}
	for _, row := range []struct {
		name      string
		others    testServerOptions
		listed    string
		elsewhere int
	}{
		{"the listeners' list alone", testServerOptions{}, "", http.StatusOK},
		{"beside the access accounts", testServerOptions{accessAccounts: other}, "/api/v2/access/person?person=someone@example.com", http.StatusUnauthorized},
		{"beside the privacy stores", testServerOptions{privacyStores: PrivacyStores{other[0]: "archive"}}, "/api/v2/projects/PAIR/privacy-state", http.StatusUnauthorized},
		{"beside the repository readers", testServerOptions{projectRepositoryReaders: other}, "/api/v2/access/projects/PAIR/repositories", http.StatusUnauthorized},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newReportRigWith(t, storetest.OpenRelease1Mapping(t), row.others)
			frame := rig.sentMention(t, "steer", reportedTarget)
			report := frame.report("s-beta", withheldReason)
			reads := []string{"/api/v1/whoami"}
			if row.listed != "" {
				reads = append(reads, row.listed)
				if read := agentRequest(t, rig.handler, http.MethodGet, row.listed, nil, rig.issuer.mintAs(t, otherAccount)); read.Code != http.StatusOK {
					t.Errorf("the other list's account reads %s: status=%d body=%s, want 200", row.listed, read.Code, read.Body.String())
				}
			}
			for _, caller := range []struct{ name, token string }{{"the listed listener", rig.first}, {"an unlisted account", rig.unlisted}} {
				for _, path := range reads {
					read := agentRequest(t, rig.handler, http.MethodGet, path, nil, caller.token)
					if read.Code != row.elsewhere || (read.Code == http.StatusUnauthorized && responseCode(t, read) != "UNAUTHORIZED") {
						t.Errorf("%s reads %s: status=%d body=%s, want %d", caller.name, path, read.Code, read.Body.String(), row.elsewhere)
					}
				}
			}
			requireRefused(t, agentRequest(t, rig.handler, http.MethodPost, deliveryReportsPath, report, rig.unlisted),
				http.StatusUnauthorized, "UNAUTHORIZED")
			rig.requireAttempts(t, "after the unlisted account's report", frame.kind, frame.post, "1 sent in "+frame.event)
			rig.requireRecorded(t, "the listed listener's report", report, 1)
			rig.requireAttempts(t, "after the listed listener's report", frame.kind, frame.post, "1 failed: "+withheldReason+" in nothing")
		})
	}
}

func TestAReportWaitsForAListenerThatCannotAnswer(t *testing.T) {
	t.Parallel()
	rig := newReportRig(t, storetest.OpenRelease1Mapping(t))
	replaced := map[string]any{"session_id": "s-alpha", "principal": "alice@example.com", "successors": []string{"s-beta"}}
	for _, row := range []struct {
		name, target string
		fault        func()
		repair       func()
	}{
		{"which machine the session is on", reportedTarget,
			func() { rig.stream.down["/v1/registry/s-beta"] = true },
			func() { delete(rig.stream.down, "/v1/registry/s-beta") }},
		{"who replaced the target", "session:s-alpha",
			func() { rig.stream.down["/v1/sessions/s-alpha/successors"] = true },
			func() {
				delete(rig.stream.down, "/v1/sessions/s-alpha/successors")
				rig.stream.successors["s-alpha"] = replaced
			}},
		{"who replaced the target yet", "session:s-alpha",
			func() {
				rig.stream.successors["s-alpha"] = map[string]any{"session_id": "s-alpha", "successors": []string{}, "read_pending": true}
			},
			func() { rig.stream.successors["s-alpha"] = replaced }},
	} {
		t.Run(row.name, func(t *testing.T) {
			frame := rig.sentMention(t, "steer", row.target)
			report := frame.report("s-beta", withheldReason)
			rig.stream.set(row.fault)
			requireRefused(t, agentRequest(t, rig.handler, http.MethodPost, deliveryReportsPath, report, rig.first),
				http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE")
			rig.requireAttempts(t, "while the listener cannot answer", frame.kind, frame.post, "1 sent in "+frame.event)
			rig.stream.set(row.repair)
			rig.requireRecorded(t, "the report again", report, 1)
			rig.requireAttempts(t, "once the listener answers", frame.kind, frame.post, "1 failed: "+withheldReason+" in nothing")
		})
	}
}

func TestAReportCoversTheFrameOfAReplacedSessionAndOfARole(t *testing.T) {
	t.Parallel()
	rig := newReportRig(t, storetest.OpenRelease1Mapping(t))
	withheld := "1 failed: " + withheldReason + " in nothing"
	t.Run("a session that replaced the target, whose own record names another machine", func(t *testing.T) {
		frame := rig.sentMention(t, "steer", "session:s-alpha")
		elsewhere := readAsBeforeLiveRow("s-alpha", readAsBeforeSession{title: "alpha"})
		elsewhere["machine_id"] = otherReportMachine
		rig.stream.set(func() {
			rig.stream.registry["s-alpha"] = elsewhere
			rig.stream.successors["s-alpha"] = map[string]any{
				"session_id": "s-alpha", "principal": "alice@example.com", "successors": []string{"s-beta"},
			}
		})
		rig.requireRecorded(t, "the successor's report", frame.report("s-beta", withheldReason), 1)
		rig.requireAttempts(t, "after the report", frame.kind, frame.post, withheld)
	})
	rig.stream.set(func() { clear(rig.stream.registry); clear(rig.stream.successors) })
	t.Run("the role's holder", func(t *testing.T) {
		frame := rig.sentMention(t, "steer", "role:r-alpha")
		rig.requireRecorded(t, "the holder's report", frame.report("s-alpha", withheldReason), 1)
		rig.requireAttempts(t, "after the report", frame.kind, frame.post, withheld)
	})
	t.Run("a kept copy that a session drained before the role moved on", func(t *testing.T) {
		frame := rig.sentMention(t, "steer", "role:r-alpha")
		execRows(t, rig.database, 1, `
			update comment_deliveries set state = 'queued', session_id = null, kept_sequence = 41 where comment_id = $1`, frame.post)
		rig.requireRecorded(t, "the report of the session that drained it", frame.report("s-beta", withheldReason), 1)
		rig.requireAttempts(t, "after the report", frame.kind, frame.post, withheld)
		if kept := readText(t, rig.database, `select coalesce(kept_sequence::text, 'none') from comment_deliveries where comment_id = $1`, frame.post); kept != "none" {
			t.Errorf("the withheld copy still names the kept sequence %s", kept)
		}
	})
}

type returnedAttempt struct {
	Target         string  `json:"target"`
	Attempt        int     `json:"attempt"`
	State          string  `json:"state"`
	Error          *string `json:"error"`
	ErrorSessionID *string `json:"error_session_id"`
	ShownAsComment *bool   `json:"shown_as_comment"`
}

func (a returnedAttempt) String() string {
	shown := "unsaid"
	if a.ShownAsComment != nil {
		shown = fmt.Sprint(*a.ShownAsComment)
	}
	return fmt.Sprintf("%d %s, shown %s, error by %s", a.Attempt, a.State, shown, deref(a.ErrorSessionID))
}

func (rig *reportRig) requireReturned(t *testing.T, what, route, post string, want ...string) {
	t.Helper()
	response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/"+route+"/"+post, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s %s: status=%d body=%s", route, post, response.Code, response.Body.String())
	}
	posts := postsByID(decodeBody[any](t, response))[post]
	if len(posts) != 1 {
		t.Fatalf("the read of %s %s holds the post %d times, want once: %s", route, post, len(posts), response.Body.String())
	}
	encoded, err := json.Marshal(posts[0].object["deliveries"])
	if err != nil {
		t.Fatalf("encode the attempts of %s: %v", post, err)
	}
	var attempts []returnedAttempt
	if err := json.Unmarshal(encoded, &attempts); err != nil {
		t.Fatalf("decode the attempts of %s from %s: %v", post, encoded, err)
	}
	var got []string
	for _, attempt := range attempts {
		got = append(got, attempt.String())
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s, %s reads the attempts\n  %q\nwant\n  %q", what, route, got, want)
	}
}

func TestACardKeepsTheStateAndGivesTheLineToEachRepeat(t *testing.T) {
	t.Parallel()
	rig := newReportRig(t, storetest.OpenRelease1Mapping(t))
	frame := rig.sentMention(t, "btw", reportedTarget)
	rig.requireReturned(t, "before the report", commentPath, frame.post, "1 sent, shown false, error by ")
	receipts := len(deliveryReceipts(t, rig.database, frame.post))

	rig.requireRecorded(t, "the card's report", frame.report("s-beta", shownReason), 1)
	rig.requireAttempts(t, "after the card's report", frame.kind, frame.post, "1 sent in "+frame.event)
	rig.requireReturned(t, "after the card's report", commentPath, frame.post, "1 sent, shown true, error by ")
	rig.requireRecorded(t, "the same report again", frame.report("s-beta", shownReason), 0)
	if after := len(deliveryReceipts(t, rig.database, frame.post)); after != receipts {
		t.Errorf("the card's report appended %d receipts, want none: it changes no outcome", after-receipts)
	}

	pressRetry(t, rig.inventoryRig, commentPath, frame.post, "btw")
	if err := rig.relayAttempt(t, frame.post, 2); err != nil {
		t.Fatalf("relay the Retry: %v", err)
	}
	pressRetry(t, rig.inventoryRig, commentPath, frame.post, "steer")
	if err := rig.relayAttempt(t, frame.post, 3); err != nil {
		t.Fatalf("relay the Retry in steer: %v", err)
	}
	rig.requireReturned(t, "after both Retries", commentPath, frame.post,
		"1 sent, shown true, error by ", "2 sent, shown true, error by ", "3 sent, shown false, error by ")
}

func TestAReportChangesNoAnsweredAttempt(t *testing.T) {
	t.Parallel()
	rig := newReportRig(t, storetest.OpenRelease1Mapping(t))
	for _, row := range []struct {
		name, returned string
		answer         map[string]any
	}{
		{"an answer", "1 sent, shown false, error by ", map[string]any{"body": "Yes, it is ready."}},
		{"an error", "1 failed, shown false, error by s-beta", map[string]any{"error": "I cannot say."}},
	} {
		t.Run(row.name, func(t *testing.T) {
			frame := rig.sentMention(t, "steer", reportedTarget)
			if answered := answerAttempt(t, rig.inventoryRig, commentPath, frame.post, "s-beta", 1, row.answer); answered.Code >= http.StatusMultipleChoices {
				t.Fatalf("the session's answer: status=%d body=%s", answered.Code, answered.Body.String())
			}
			const kept = `select to_jsonb(d)::text from comment_deliveries d where comment_id = $1 and attempt = 1`
			before := readText(t, rig.database, kept, frame.post)
			rig.requireRecorded(t, "the card's report", frame.report("s-beta", shownReason), 0)
			rig.requireRecorded(t, "the withhold's report", frame.report("s-beta", withheldReason), 0)
			if after := readText(t, rig.database, kept, frame.post); after != before {
				t.Errorf("the reports changed the answered attempt\n  from %s\n  to   %s", before, after)
			}
			rig.requireReturned(t, "after the reports", commentPath, frame.post, row.returned)
		})
	}
	t.Run("a later repeat of the withheld frame", func(t *testing.T) {
		frame := rig.sentMention(t, "steer", reportedTarget)
		if answered := answerAttempt(t, rig.inventoryRig, commentPath, frame.post, "s-beta", 1, map[string]any{"body": "Done."}); answered.Code != http.StatusCreated {
			t.Fatalf("the session's answer: status=%d body=%s", answered.Code, answered.Body.String())
		}
		rig.requireRecorded(t, "the withhold's report", frame.report("s-beta", withheldReason), 0)
		pressRetry(t, rig.inventoryRig, commentPath, frame.post, "steer")
		if err := rig.relayAttempt(t, frame.post, 2); err != nil {
			t.Fatalf("relay the Retry: %v", err)
		}
		rig.requireAttempts(t, "after the Retry", frame.kind, frame.post,
			"1 sent in "+frame.event, "2 failed: "+withheldReason+" in nothing, a repeat")
	})
}

func TestARetryThroughTheMessageRouteTakesTheReportOfItsCommentAttempt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, reason, comment, message string }{
		{"a card", shownReason,
			"session:s-alpha/1=1 sent, shown false|session:s-beta/1=2 sent, shown true|session:s-beta/2=3 sent, shown true",
			"1 sent, shown false|2 sent, shown true|3 sent, shown true"},
		{"a withhold", withheldReason,
			"session:s-alpha/1=1 sent, shown false|session:s-beta/1=2 failed, shown false|session:s-beta/2=3 failed, shown false",
			"1 sent, shown false|2 failed, shown false|3 failed, shown false"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newReportRig(t, storetest.OpenRelease1Mapping(t))
			moved := movedMessages(t, rig.inventoryRig, "session:s-alpha")[0]
			reply := movedReply(t, rig.inventoryRig, moved, "btw", "session:s-alpha", reportedTarget)
			relayIntentsOnce(t, rig.inventoryRig, reply, model.IntentPostComment)
			frame := reportedFrame{kind: listenerwire.DispatchPostComment, post: reply, target: reportedTarget, mode: "btw", attempt: 1}
			frame.event = readText(t, rig.database, `
				select envelope_id from comment_deliveries where comment_id = $1 and target = $2 and attempt = 1 and post_attempt = 2`, reply, reportedTarget)
			rig.requireRecorded(t, "the report", frame.report("s-beta", row.reason), 1)
			execRows(t, rig.database, 1, `delete from comment_mentions where comment_id = $1 and target = 'session:s-alpha'`, reply)

			if attempt := pressRetry(t, rig.inventoryRig, messagePath, reply, "btw"); attempt != 3 {
				t.Fatalf("the message Retry is attempt %d, want 3: the message counts the attempts of the whole post", attempt)
			}
			if err := rig.relayAttempt(t, reply, 3); err != nil {
				t.Fatalf("relay the message Retry: %v", err)
			}
			if got := strings.Join(enterPostAttemptAddresses(t, rig.database, `
				select format('%s/%s=%s %s, shown %s', target, attempt, post_attempt, state, coalesce(shown_as_comment, false)::text)
				from comment_deliveries where comment_id = $1 order by post_attempt`, reply), "|"); got != row.comment {
				t.Errorf("the comment's attempts are\n  %q\nwant\n  %q", got, row.comment)
			}
			var want []string
			for _, attempt := range strings.Split(row.message, "|") {
				want = append(want, attempt+", error by ")
			}
			rig.requireReturned(t, "after the Retry", messagePath, reply, want...)
		})
	}
}

func TestAMessagesAttemptNamesTheSessionThatAnsweredWithAnError(t *testing.T) {
	t.Parallel()
	rig := newReportRig(t, storetest.OpenRelease1Mapping(t))
	moved := movedMessages(t, rig.inventoryRig, "session:s-alpha")[0]
	reply := movedReply(t, rig.inventoryRig, moved, "steer", reportedTarget)
	relayIntentsOnce(t, rig.inventoryRig, reply, model.IntentPostComment)
	answered := answerAttempt(t, rig.inventoryRig, messagePath, reply, "s-beta", 1, map[string]any{"error": "I cannot take it."})
	if got := decodeBody[returnedAttempt](t, answered); answered.Code != http.StatusOK || got.String() != "1 failed, shown false, error by s-beta" {
		t.Errorf("the error's answer: status=%d attempt %q, want the failed attempt with its session", answered.Code, got)
	}
	rig.requireReturned(t, "after the error", messagePath, reply, "1 failed, shown false, error by s-beta")
	rig.requireReturned(t, "after the error", commentPath, reply, "1 failed, shown false, error by s-beta")
}

func TestAReadAtACutGivesNoFactOfAReport(t *testing.T) {
	t.Parallel()
	world, takeCut := newAsOfThreadWorld(t, "ASOR")
	comment := world.comment(t, map[string]any{
		"body": "Is it ready?", "delivery": "btw", "mentions": []map[string]any{{"target": "session:" + asOfListenerSession}},
	})
	message := world.message(t, map[string]any{"body": "Is it ready?", "target": "session:" + asOfListenerSession, "delivery": "btw"}, "alice").ID
	database := world.served.deps.Store
	testwait.Until(t, "both sends to be recorded", func() (string, bool) {
		pending := readText(t, database, `
			select ((select count(*) from comment_deliveries where comment_id = $1 and state = 'pending')
				+ (select count(*) from message_deliveries where message_id = $2 and state = 'pending'))::text
		`, comment, message)
		return pending + " attempts pending", pending == "0"
	})
	execRows(t, database, 1, `update comment_deliveries set shown_as_comment = true, error_session_id = 's-error' where comment_id = $1`, comment)
	cut := takeCut()
	attemptOf := func(doc any, post string) (string, map[string]any) {
		posts := postsByID(doc)[post]
		if len(posts) != 1 {
			t.Fatalf("the answer holds post %s %d times, want once: %s", post, len(posts), abbreviateValue(doc))
		}
		attempts, _ := posts[0].object["deliveries"].([]any)
		if len(attempts) != 1 {
			t.Fatalf("post %s has the attempts %s, want one", post, abbreviateValue(attempts))
		}
		return pointerJoin(pointerJoin(posts[0].path, "deliveries"), "0"), attempts[0].(map[string]any)
	}
	for _, read := range []struct {
		target, post string
		now          map[string]any
	}{
		{"/api/v1/comments/" + comment, comment, map[string]any{"shown_as_comment": true, "error_session_id": "s-error"}},
		{"/api/v1/messages/" + message, message, map[string]any{"shown_as_comment": false, "error_session_id": nil}},
	} {
		t.Run(read.target, func(t *testing.T) {
			_, present := attemptOf(world.readNow(t, read.target), read.post)
			doc, absent := world.readAt(t, read.target, cut)
			place, past := attemptOf(doc, read.post)
			for member, want := range read.now {
				if got, given := present[member]; !given || got != want {
					t.Errorf("%s reads %v now (given: %t), want %v", member, got, given, want)
				}
				if got, given := past[member]; given {
					t.Errorf("%s reads %v at the cut, and no record dates it: the answer leaves it out", member, got)
				}
				if !namedAbsent(absent, pointerJoin(place, member)) {
					t.Errorf("the answer at the cut names %v absent, want %s too", absent, pointerJoin(place, member))
				}
			}
			if past["state"] != "sent" {
				t.Errorf("the attempt reads %v at the cut, want sent: its receipt dates it", past["state"])
			}
		})
	}
}
