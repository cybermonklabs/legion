//go:build multiprocess

package main

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	brokerMovedSession = "broker-moved-pending"
	brokerMovedMessage = "broker: a pending request's record is signed for another broker address; it is ended, and its session's new request replaces it"
	movedRecordSkew    = 5 * time.Minute
)

var brokerMovedPhrases = []string{"broker moved", "another broker address"}

var brokerMovedLogKeys = []string{"enrollment", "message", "new_request", "record_id", "request", "severity", "time"}

func TestAPendingRequestFollowsItsSessionToTheNewBroker(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	cluster, github, google := oidctest.New(t), oidctest.New(t), oidctest.New(t)
	github.PublishKey(t, "github-key")
	googleKey := google.PublishKey(t, "google-key")
	ciphertest.SignIn(cluster, cluster.PublishKey(t, "signin-key"))

	binary, giveUp := brokerGivingUp(t)
	env := append(googleExchangeEnv(t, databaseURL, cluster, github, google, longAccessSeconds),
		"BROKER_SIGNIN_ISSUER="+cluster.URL(), giveUp)
	start := func() *brokerProcess {
		broker := startBroker(t, brokerOptions{Binary: binary, Env: env})
		requireHealthy(t, broker.Addr)
		return broker
	}
	brokerA, brokerB := start(), start()
	if brokerA.Addr == brokerB.Addr {
		t.Fatalf("both brokers bound %s, want an address each: the move this test drives is between two broker addresses", brokerA.Addr)
	}

	db := connectToBroker(t, databaseURL)
	ctx := testwait.Context(t)

	rigFor := func(broker *brokerProcess) carryRig {
		return carryRig{t: t, ctx: ctx, addr: broker.Addr, base: "http://" + broker.Addr, db: db,
			google: google, googleKey: googleKey, signIn: cluster}
	}
	rigA, rigB := rigFor(brokerA), rigFor(brokerB)

	keyA := proofKey(t)
	credentialA := rigA.machineCredential(keyA, brokerMovedSession)
	onA := rigA.enrol(keyA, credentialA, brokerMovedSession+"-a", brokerMovedSession)
	asked := requirePendingAsk(rigA, onA, personSecret,
		"the session's first ask, on broker A, waits on a person")
	requireSignedFor(rigA, *asked.RecordID, rigA.base,
		"the record broker A wrote for the session's first ask is the request object signed for A's address")

	keyB := proofKey(t)
	credentialB := rigB.machineCredential(keyB, brokerMovedSession)
	if credentialB == credentialA {
		t.Fatalf("the machine holds the credential %s on both brokers, want one each: its trade at B presents a key of its own", credentialA)
	}
	onB := rigB.enrol(keyB, credentialB, brokerMovedSession+"-b", brokerMovedSession)
	if onB.enrollmentID == onA.enrollmentID {
		t.Fatalf("broker B answered the session the enrollment %s it holds on A, so this test measures nothing: the move must make an enrollment of its own", onA.enrollmentID)
	}
	if held := rigB.held(brokerMovedSession); held.Requests != 1 || held.RequestStates != "pending" || held.RequestEnrollment != onB.enrollmentID {
		t.Fatalf("after the session enrolled on broker B the brokers hold %+v for session %s, want its one request still pending and adopted by B's enrollment %s: the request has to follow its session before B's ask can end it",
			held, brokerMovedSession, onB.enrollmentID)
	}

	again := requirePendingAsk(rigB, onB, personSecret,
		"a request signed for another broker address does not hold the session's names on broker B")
	if again.RequestID == asked.RequestID || again.Coalesced {
		t.Fatalf("the session's ask on broker B was answered the request %s (coalesced %t), and its ask on A was answered %s; want a new request: the old one is signed for A's address, where B can neither decide it nor let it hold the names",
			again.RequestID, again.Coalesced, asked.RequestID)
	}
	if *again.RecordID == *asked.RecordID {
		t.Fatalf("the new request %s names the old request's record %s, want a record of its own, signed for broker B's address", again.RequestID, *asked.RecordID)
	}

	old := readRequestRow(rigB, asked.RequestID)
	if old.State != "cancelled" || old.DecidedBy != "broker" {
		t.Fatalf("the old request %s is %+v, want cancelled and decided by broker: B's ask ended it", asked.RequestID, old)
	}
	for _, phrase := range brokerMovedPhrases {
		if !strings.Contains(old.Detail, phrase) {
			t.Fatalf("the old request %s's decision_detail is %q, want it to say %q: the session reads it back as why nobody decided its request", asked.RequestID, old.Detail, phrase)
		}
	}
	fresh := readRequestRow(rigB, again.RequestID)
	if fresh.State != "pending" || fresh.EnrollmentID != onB.enrollmentID || fresh.RecordID != *again.RecordID {
		t.Fatalf("the new request %s is %+v, want it pending on broker B's enrollment %s with the record %s it was answered", again.RequestID, fresh, onB.enrollmentID, *again.RecordID)
	}
	requireSignedFor(rigB, *again.RecordID, rigB.base,
		"the new request's record is the request object signed for B's address, which B's own approval page can verify")

	awaitLogCaughtUp(t, brokerB)
	awaitLogCaughtUp(t, brokerA)
	lines := recordsWith(brokerB.Log(), brokerMovedMessage, nil)
	if len(lines) != 1 {
		t.Fatalf("broker B logged %d %q lines, want 1, for the one request it ended:\n%s", len(lines), brokerMovedMessage, brokerB.Log())
	}
	t.Logf("broker B's line for the end: %v", lines[0])
	want := map[string]any{
		"severity": "INFO", "request": asked.RequestID, "record_id": *asked.RecordID,
		"new_request": again.RequestID, "enrollment": onB.enrollmentID,
	}
	if line := lines[0]; !carries(line, want) || !slices.Equal(slices.Sorted(maps.Keys(line)), brokerMovedLogKeys) {
		t.Fatalf("broker B's %q line is %v, want %v and no field but %v", brokerMovedMessage, line, want, brokerMovedLogKeys)
	}
	if lines := recordsWith(brokerA.Log(), brokerMovedMessage, nil); len(lines) != 0 {
		t.Fatalf("broker A logged %v, want no %q line: the end is B's, where the session asked again", lines, brokerMovedMessage)
	}

	joined := requirePendingAsk(rigB, onB, personSecret,
		"the session's next ask on broker B joins the new request, which B can decide")
	if joined.RequestID != again.RequestID || !joined.Coalesced {
		t.Fatalf("the session's next ask on broker B was answered the request %s (coalesced %t), want it coalesced onto %s", joined.RequestID, joined.Coalesced, again.RequestID)
	}
	if held := rigB.held(brokerMovedSession); held.Requests != 2 || held.RequestStates != "cancelled,pending" ||
		held.RequestEnrollment != onB.enrollmentID+","+onB.enrollmentID {
		t.Fatalf("after the session's next ask the brokers hold %+v for session %s, want the ended request and the one pending request, both on B's enrollment %s",
			held, brokerMovedSession, onB.enrollmentID)
	}
	awaitLogCaughtUp(t, brokerB)
	if lines := recordsWith(brokerB.Log(), brokerMovedMessage, nil); len(lines) != 1 {
		t.Fatalf("after the session's next ask broker B has logged %d %q lines, want still 1: a request signed for this broker is no end", len(lines), brokerMovedMessage)
	}
}

type movedAsk struct {
	RequestID string  `json:"request_id"`
	State     string  `json:"state"`
	RecordID  *string `json:"record_id"`
	GrantID   *string `json:"grant_id"`
	Coalesced bool    `json:"coalesced"`
}

func requirePendingAsk(rig carryRig, p pod, secret, proves string) movedAsk {
	rig.t.Helper()
	pods := rig.pods()
	status, body := pods.askRaw(p, secret)
	if status != http.StatusOK {
		rig.t.Fatalf("the session (runtime %s, enrollment %s) asking %s for %s = %d %s, want 200 with a pending request: %s",
			p.runtimeID, p.enrollmentID, rig.base, secret, status, strings.TrimSpace(string(body)), proves)
	}
	var asked movedAsk
	pods.decode(body, &asked)
	if asked.State != "pending" || asked.RequestID == "" || asked.RecordID == nil || asked.GrantID != nil {
		rig.t.Fatalf("the session (runtime %s, enrollment %s) asking %s for %s = %+v, want a pending request on a record and no grant: %s",
			p.runtimeID, p.enrollmentID, rig.base, secret, asked, proves)
	}
	return asked
}

type requestRow struct {
	State        string
	EnrollmentID string
	DecidedBy    string
	Detail       string
	RecordID     string
}

func readRequestRow(rig carryRig, id string) requestRow {
	rig.t.Helper()
	var row requestRow
	if err := rig.db.QueryRow(rig.ctx, `select state, enrollment_id::text, coalesce(decided_by, ''), coalesce(decision_detail, ''), coalesce(record_id, '') from requests where id = $1`, id).
		Scan(&row.State, &row.EnrollmentID, &row.DecidedBy, &row.Detail, &row.RecordID); err != nil {
		rig.t.Fatalf("read request %s: %v", id, err)
	}
	rig.t.Logf("request %s is %+v", id, row)
	return row
}

func requireSignedFor(rig carryRig, recordID, audience, proves string) {
	rig.t.Helper()
	var body string
	var created time.Time
	if err := rig.db.QueryRow(rig.ctx, `select body, created_at from credential_requests where id = $1`, recordID).Scan(&body, &created); err != nil {
		rig.t.Fatalf("read record %s: %v", recordID, err)
	}
	parsed, err := record.ParseBody(body)
	if err != nil {
		rig.t.Fatalf("parse record %s's body: %v", recordID, err)
	}
	if _, err := record.VerifyRequestObject(parsed.Request, audience, movedRecordSkew, created); err != nil {
		rig.t.Fatalf("record %s's request object does not verify for %s: %v; want it to: %s", recordID, audience, err, proves)
	}
}
