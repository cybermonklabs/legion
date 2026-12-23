package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The listener's start of the merge-state store (mergeStateReadiness.run) whose bucket call the drop
// of its connection lost answers the loss with its WARN, waits its backoff, and opens and refreshes
// again, then is ready: Open's open of its bucket (bus.EnsureKeyValue), Open's read of the stream's
// config and its update of the stream's age (mergestate.Open), and the refresh's read and
// compare-and-swap of a subscribed record (mergestate.Listener.RefreshSubscribed, KV.Get and
// KV.Update). The listener's client connects through a hold; each row withholds the reply of its
// call, cuts the connection, and restores it once the start has logged the failure. The bucket
// open sends its lost read again while the connection is down, and fails the open only once the
// client's start guard, which its row shortens, has passed. The open made again reads the stream
// afresh and leaves it with no age, and the refresh made again leaves the record owing a read for
// its subscriber. A start that opens once, with no backoff and no open made again, fails each row
// at its check that the start is ready.
func TestAMergeStateStartWhoseBucketCallTheDropLostOpensAndRefreshesAgain(t *testing.T) {
	t.Parallel()
	const stream = "KV_" + bus.MergeStateBucket
	p := mergestate.PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
	key := mergestate.Key(p)
	for _, row := range []struct {
		name, prefix string
		// open says the row's call is one of Open's, read that it is Open's read of the stream, and
		// ensure that it is the bucket open's first read, its lookup of the bucket.
		open, read, ensure bool
		method             string
	}{
		{name: "Open's bucket open (bus.EnsureKeyValue)", prefix: "$JS.API.STREAM.INFO." + stream, open: true, ensure: true},
		{name: "Open's read of the stream's config", prefix: "$JS.API.STREAM.INFO." + stream, open: true, read: true},
		{name: "Open's update of the stream's age", prefix: "$JS.API.STREAM.UPDATE." + stream, open: true},
		{name: "the refresh's KV.Get", prefix: "$JS.API.DIRECT.GET." + stream + ".$KV." + bus.MergeStateBucket + "." + key, method: "Get"},
		{name: "the refresh's KV.Update", prefix: "$KV." + bus.MergeStateBucket + "." + key, method: "Update"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			direct, err := bus.Connect([]string{url})
			if err != nil {
				t.Fatalf("connect to the test's server: %v", err)
			}
			t.Cleanup(direct.Close)
			if err := mergestate.Open(testwait.Context(t), direct, 1); err != nil {
				t.Fatalf("open the merge-state bucket: %v", err)
			}
			js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("open the test's own JetStream context: %v", err)
			}
			if row.open {
				info, err := js.StreamInfo(stream)
				if err != nil {
					t.Fatalf("read the merge-state stream: %v", err)
				}
				aged := info.Config
				aged.MaxAge = 7 * 24 * time.Hour
				if _, err := js.UpdateStream(&aged); err != nil {
					t.Fatalf("age the merge-state stream: %v", err)
				}
			} else {
				record, err := json.Marshal(mergestate.Record{PullRequest: p, Base: "main", Observed: []string{"s1"}})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := (&mergestate.Bound{Client: direct}).Create(key, record); err != nil {
					t.Fatalf("write the subscribed record: %v", err)
				}
			}
			hold := testnats.StartReplyHold(t, url)
			t.Cleanup(hold.Restore)
			logs := &logtest.Buffer{}
			options := []bus.ConnectOption{bus.WithReconnectWait(10 * time.Millisecond)}
			if row.ensure {
				options = append(options, bus.WithStartHangGuard(3*time.Second), bus.WithLogger(slog.New(slog.NewTextHandler(logs, nil))))
			}
			client, err := bus.Connect([]string{hold.URL()}, options...)
			if err != nil {
				t.Fatalf("connect through the hold: %v", err)
			}
			t.Cleanup(client.Close)

			armed := make(chan *testnats.HeldReplies, 1)
			var once sync.Once
			arm := func() { once.Do(func() { armed <- hold.Hold(row.prefix) }) }
			conn := mergestate.Connection(client)
			var bucket mergestate.Bucket = &mergestate.Bound{Client: client}
			if row.open {
				conn = &armedMergeStateConnection{client: client, read: row.read, ensure: row.ensure, arm: arm}
			} else {
				bucket = &armedMergeStateBucket{Bucket: bucket, method: row.method, arm: arm}
			}
			listener := &mergestate.Listener{Bucket: bucket, Subscribers: oneMergeStateSubscriber{p}, Publisher: client}
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				(&mergeStateReadiness{}).run(ctx, listener, func(ctx context.Context) error { return mergestate.Open(ctx, conn, 1) }, slog.New(slog.NewTextHandler(logs, nil)))
			}()
			held := testwait.Receive(t, "the start to make its call on "+row.prefix, armed)
			testwait.Receive(t, "the hold to withhold the reply of the start's call on "+row.prefix, held.Withheld())
			hold.Cut()
			logtest.AwaitLogged(t, logs, "the start to log the call the drop lost", "merge-state store unavailable", bus.ErrRequestLostWithConnection.Error())
			if row.read && !strings.Contains(logs.Lines("merge-state store unavailable"), "read merge-state retention") {
				t.Fatalf("the start logged a failure other than its open's read of the stream's config:\n%s", logs.String())
			}
			if row.ensure && (strings.Contains(logs.Lines("merge-state store unavailable"), "read merge-state retention") ||
				!strings.Contains(logs.Lines("envoy nats stream request unanswered; sending it again"), stream+" STREAM.INFO")) {
				t.Fatalf("the start logged a failure other than its bucket open's, after that open sent its lost read again:\n%s", logs.String())
			}
			hold.Restore()
			outcome := testwait.Until(t, "the start to be ready once the connection was back, or to end", func() (string, bool) {
				if strings.Contains(logs.String(), "listener merge state ready") {
					return "ready", true
				}
				select {
				case <-ended:
					return "ended", true
				default:
				}
				return "", false
			})
			if outcome != "ready" {
				t.Fatalf("the start whose call the drop lost ended without opening and refreshing again:\n%s", logs.String())
			}
			cancel()
			testwait.Receive(t, "the start to end with its context", ended)
			if row.open {
				if info, err := js.StreamInfo(stream); err != nil || info.Config.MaxAge != 0 {
					t.Fatalf("the merge-state stream after the open made again: %+v, %v; want no age", info, err)
				}
				return
			}
			value, _, err := (&mergestate.Bound{Client: direct}).Get(key)
			if err != nil {
				t.Fatalf("read the subscribed record: %v", err)
			}
			var got mergestate.Record
			if err := json.Unmarshal(value, &got); err != nil || !got.Owed || got.InterestUntil == 0 {
				t.Fatalf("the subscribed record after the refresh made again: %+v, %v; want it owing a read for its subscriber", got, err)
			}
		})
	}
}

// oneMergeStateSubscriber is a merge-state subscriber list of one pull request with the session s1.
type oneMergeStateSubscriber struct{ p mergestate.PullRequest }

func (s oneMergeStateSubscriber) Sessions(p mergestate.PullRequest) []string {
	if p == s.p {
		return []string{"s1"}
	}
	return nil
}

func (s oneMergeStateSubscriber) Subscriptions() ([]mergestate.Subscription, error) {
	return []mergestate.Subscription{{PullRequest: s.p, Sessions: []string{"s1"}}}, nil
}

// armedMergeStateConnection is client, whose JetStream context runs arm before its first update of
// a stream; with read, it runs arm at the third use of its connection or its JetStream context:
// Open's read of the stream, after the two the bucket's own open takes (bus.EnsureKeyValue); with
// ensure, at the first: before the bucket's own open.
type armedMergeStateConnection struct {
	client       mergestate.Connection
	read, ensure bool
	arm          func()
	uses         int
}

func (c *armedMergeStateConnection) Connection() *natsgo.Conn {
	c.used()
	return c.client.Connection()
}

func (c *armedMergeStateConnection) JS() natsgo.JetStreamContext {
	c.used()
	return armedMergeStateJS{JetStreamContext: c.client.JS(), c: c}
}

func (c *armedMergeStateConnection) used() {
	if c.uses++; c.read && c.uses == 3 || c.ensure && c.uses == 1 {
		c.arm()
	}
}

type armedMergeStateJS struct {
	natsgo.JetStreamContext
	c *armedMergeStateConnection
}

func (j armedMergeStateJS) UpdateStream(config *natsgo.StreamConfig, opts ...natsgo.JSOpt) (*natsgo.StreamInfo, error) {
	if !j.c.read {
		j.c.arm()
	}
	return j.JetStreamContext.UpdateStream(config, opts...)
}

// armedMergeStateBucket is a merge-state bucket that runs arm before each call of method.
type armedMergeStateBucket struct {
	mergestate.Bucket
	method string
	arm    func()
}

func (b *armedMergeStateBucket) Get(key string) ([]byte, uint64, error) {
	if b.method == "Get" {
		b.arm()
	}
	return b.Bucket.Get(key)
}

func (b *armedMergeStateBucket) Update(key string, value []byte, last uint64) (uint64, error) {
	if b.method == "Update" {
		b.arm()
	}
	return b.Bucket.Update(key, value, last)
}

// knownHeldRig is the listener's routes over a main client through a hold (mainHeldRig), which the
// client dials again at once after a drop (bus.WithPromptReconnect), with a known-session store on
// that client's connection.
func knownHeldRig(t *testing.T) (*sessionConsumerRig, *testnats.ReplyHold) {
	t.Helper()
	rig, hold, client := mainHeldRig(t, bus.WithPromptReconnect())
	rig.deps.known = openKnownSessionsOn(t, client.Conn, time.Now)
	return rig, hold
}

// serveDropping serves request on rig's routes and answers what they answered, after the hold has
// withheld the reply of the first request on prefix and dropped the connection under it, once the
// listener's main client has dialled its connection again. A request answered before the hold
// withheld that reply fails the test, naming the answer.
func serveDropping(t *testing.T, rig *sessionConsumerRig, hold *testnats.ReplyHold, prefix string, request *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	held := hold.Hold(prefix)
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, request)
		answers <- recorder
	}()
	early := testwait.Until(t, "the hold to withhold the reply of the route's request on "+prefix+", or the route to answer first", func() (*httptest.ResponseRecorder, bool) {
		select {
		case <-held.Withheld():
			return nil, true
		case got := <-answers:
			return got, true
		default:
			return nil, false
		}
	})
	if early != nil {
		t.Fatalf("%s %s answered %d %s before the hold withheld its request on %s", request.Method, request.URL.Path, early.Code, early.Body.String(), prefix)
	}
	hold.Drop()
	answer := testwait.Receive(t, "the route's answer once the drop lost its request's reply", answers)
	testwait.Until(t, "the listener's main connection to be back once the route answered", func() (bool, bool) {
		up := rig.deps.client.Connected()
		return up, up
	})
	return answer
}

// registrationAs is a registration of sessionID made on an identity token that proved subject.
func registrationAs(sessionID, subject string) *http.Request {
	request := postJSON("/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1", "notifications.team.principal"))
	return request.WithContext(withVerifiedPrincipal(request.Context(), subject))
}

// A registration as another principal than the session's known-session record names, whose clear
// of that principal (session.KnownSessions.AdmitRegistration, clearPrincipal) the drop of its
// connection lost, is refused 503 with Retry-After: 1 and nothing of the registration admitted; the
// registration its client sends again reads the record at the bucket's leader afresh, finds the
// principal the lost clear left unrecorded, and is answered 200 with the record naming its own
// principal. The hold withholds the reply to the clear's compare-and-swap and then drops the
// listener's main connection, which the client dials again at once.
func TestARegistrationWhosePrincipalClearTheDropLostIsRefused503AndItsRetryReadsTheLeaderAfresh(t *testing.T) {
	t.Parallel()
	rig, hold := knownHeldRig(t)
	const sessionID = "ses_clear_lost"
	first, second := ciphertoken.IdentityPrincipal("first"), ciphertoken.IdentityPrincipal("second")
	registered := httptest.NewRecorder()
	rig.mux.ServeHTTP(registered, registrationAs(sessionID, "first"))
	if registered.Code != http.StatusOK {
		t.Fatalf("the registration as %s answered %d %s", first, registered.Code, registered.Body.String())
	}
	if record := readKnown(t, rig, sessionID); record.Principal != first || !record.PrincipalRecorded {
		t.Fatalf("the record after the registration as %s: %+v", first, record)
	}

	refused := serveDropping(t, rig, hold, "$KV."+bus.KnownSessionBucket+"."+sessionID, registrationAs(sessionID, "second"))
	if refused.Code != http.StatusServiceUnavailable || refused.Header().Get("Retry-After") != "1" {
		t.Fatalf("the registration whose clear the drop lost answered %d with Retry-After %q: %s; want 503 with Retry-After: 1",
			refused.Code, refused.Header().Get("Retry-After"), refused.Body.String())
	}
	if body := refused.Body.String(); !strings.Contains(body, session.ErrPrincipalUnrecorded.Error()) || !strings.Contains(body, bus.ErrRequestLostWithConnection.Error()) {
		t.Fatalf("the refusal %s does not name both the unrecorded principal and the loss", body)
	}
	if record := readKnown(t, rig, sessionID); record.PrincipalRecorded {
		t.Fatalf("the record after the lost clear: %+v; want the principal the clear landed unrecorded", record)
	}

	again := httptest.NewRecorder()
	rig.mux.ServeHTTP(again, registrationAs(sessionID, "second"))
	if again.Code != http.StatusOK {
		t.Fatalf("the registration sent again after the 503 answered %d %s, want 200 from the record the lost clear left", again.Code, again.Body.String())
	}
	if record := readKnown(t, rig, sessionID); record.Principal != second || !record.PrincipalRecorded {
		t.Fatalf("the record after the registration sent again: %+v; want it naming %s, recorded", record, second)
	}
}

func readKnown(t *testing.T, rig *sessionConsumerRig, sessionID string) session.KnownSession {
	t.Helper()
	record, found, err := rig.deps.known.Read(testwait.Context(t), sessionID)
	if err != nil || !found {
		t.Fatalf("read the known-session record of %s: %+v, %t, %v", sessionID, record, found, err)
	}
	return record
}

// A known-session write that keeps the stored principal, made where the bucket's leader holds no
// record of the session, is a create (session.KnownSessions.writeWithin, KeyValue.CreateWithin).
// One the drop of its connection lost is the route's WARN, and the route answers what it did
// besides: an interest change (recordFollowedTopics, under POST /v1/interests/unsubscribe) and a
// clean stop (deleteSessionHandler's recordStop, under DELETE /v1/sessions/<id>). The record the
// lost create landed is the one the next write reads at the leader and writes over: the interest
// change made next lands its topics. Each row registers the session, purges its record's messages
// from the bucket's stream, so the leader holds none while the store's copy still does, and
// withholds the reply of the create, then drops the listener's main connection.
func TestAKnownSessionCreateTheDropLostIsTheRoutesWarningAndTheNextWriteGoesOnFromIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, warning string
		request       func(sessionID string) *http.Request
	}{
		{"an interest change", "known-session record not written after an interest change", func(sessionID string) *http.Request {
			return postJSON("/v1/interests/unsubscribe", `{"session_id":"`+sessionID+`","topics":["notifications.team.beta"]}`)
		}},
		{"a clean stop", "known-session record not moved on at a clean stop", func(sessionID string) *http.Request {
			return httptest.NewRequest(http.MethodDelete, "/v1/sessions/"+sessionID, nil)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, hold := knownHeldRig(t)
			const sessionID = "ses_known_create_lost"
			rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", "notifications.team.alpha", "notifications.team.beta", "notifications.team.gamma"))
			js, err := testnats.Connect(t, testnats.URL(t)).JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("open the test's own JetStream context: %v", err)
			}
			subject := "$KV." + bus.KnownSessionBucket + "." + sessionID
			if err := js.PurgeStream("KV_"+bus.KnownSessionBucket, &natsgo.StreamPurgeRequest{Subject: subject}); err != nil {
				t.Fatalf("purge the record of %s from the bucket's stream: %v", sessionID, err)
			}
			answer := serveDropping(t, rig, hold, subject, row.request(sessionID))
			awaitConsumerDeletes(t, rig.deps.consumers, "the row reads what the route left")
			if answer.Code != http.StatusOK {
				t.Fatalf("the route whose known-session create the drop lost answered %d %s, want 200", answer.Code, answer.Body.String())
			}
			lines := rig.logLines(t, row.warning, sessionID)
			if len(lines) != 1 || !strings.Contains(lines[0]["error"].(string), bus.ErrRequestLostWithConnection.Error()) {
				t.Fatalf("the route logged %v, want one %q naming the loss", lines, row.warning)
			}
			landed := readKnown(t, rig, sessionID)
			if row.name != "an interest change" {
				return
			}
			if !slices.Contains(landed.Topics, "notifications.team.gamma") || slices.Contains(landed.Topics, "notifications.team.beta") {
				t.Fatalf("the record the lost create left: %+v; want the topics the interest change left", landed)
			}
			rig.post(t, "/v1/interests/unsubscribe", `{"session_id":"`+sessionID+`","topics":["notifications.team.gamma"]}`)
			if record := readKnown(t, rig, sessionID); slices.Contains(record.Topics, "notifications.team.gamma") || !slices.Contains(record.Topics, "notifications.team.alpha") {
				t.Fatalf("the record after the next interest change: %+v; want notifications.team.alpha without notifications.team.gamma", record)
			}
			if lines := rig.logLines(t, row.warning, sessionID); len(lines) != 1 {
				t.Fatalf("the next interest change logged %d lines %q, want none of its own", len(lines)-1, row.warning)
			}
		})
	}
}

// A consumer delete of a session whose record the bucket no longer holds (sessionDelivery.tryDelete),
// whose read of that record at the bucket's leader (session.SessionRegistry.RefreshFromLeader) the
// drop of its connection lost, lets the session's lock go, waits for the connection, takes the
// lock again and reads the record again (relockAfterReconnect), then deletes the consumer. The hold
// withholds the reply to the read and drops the listener's main connection, which the client dials
// again at once.
func TestAConsumerDeleteWhoseSessionReadTheDropLostReadsAgainOnceTheConnectionIsBack(t *testing.T) {
	t.Parallel()
	rig, hold, _ := mainHeldRig(t, bus.WithPromptReconnect())
	const sessionID = "ses_delete_read_lost"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	if err := rig.deps.sessions.Delete(testwait.Context(t), sessionID); err != nil {
		t.Fatalf("delete the session's record: %v", err)
	}
	held := hold.Hold("$JS.API.STREAM.MSG.GET.KV_" + bus.SessionBucket)
	outcome := make(chan consumerDelete, 1)
	go func() { outcome <- rig.deps.consumers.tryDelete(testwait.Context(t), rig.deps, sessionID, nil) }()
	testwait.Receive(t, "the hold to withhold the reply of the delete's read of the session's record", held.Withheld())
	hold.Drop()
	if got := testwait.Receive(t, "the delete's outcome", outcome); got != consumerDeleted {
		t.Fatalf("the delete whose read of the session's record the drop lost came to %d, want consumerDeleted (%d) once it read the record again:\n%s",
			got, consumerDeleted, rig.harness.logs.String())
	}
	rig.requireNoConsumer(t, sessionID)
}

// A write of a session's entry (session.SessionRegistry.updateEntry, under writeEntryAt's PutWithin,
// PutAt, ClearRepositoryGap, SetRepositoryGap, RenewWithin and PutClearingGap, and under
// RewriteUnchanged) whose reply the drop of its connection lost, or which met its connection down,
// answers the loss (bus.ErrRequestLostWithConnection), and each caller that acts on that answer
// acts again:
//
//   - a registration's pass returns the loss, which lets the session's lock go (registerPass); the
//     registration waits for the connection holding nothing, makes the pass again, the entry write
//     with it, and answers 200 (registerSession, registersAgain);
//   - a relay's clear of the repository gap mark its frame carried (repositoryGapSent's
//     ClearRepositoryGap), made under the session's lock, answers the loss and lets the lock go,
//     whether its write went out and the drop lost it or met the connection down and sent nothing
//     (bus.WithLockHeld); the entry keeps the mark, so the frame the relay's next run sends once
//     the connection is back carries it again (owedRepositoryGap), and its clear then lands;
//   - a re-mark of a session whose gap-marked frame was answered nak (onReply, scheduleReMark,
//     reMarkWithheldGap, over SetRepositoryGap) notes a fresh mark in this process, which the frame
//     of the relay's next run carries (relayNATS, owedRepositoryGap);
//   - an edge's mark of a GitHub event it withholds while no repository answer stands
//     (noteRepositoryGap, over SetRepositoryGap) gives the event back to the server with a NAK
//     (giveBackWithheld), so its next delivery, once the connection is back, writes the mark again
//     and acknowledges the event. The edge's relay runs on a clock the row does not move, so the
//     write's own bound (repositoryGapWriteTimeout) never ends it before the loss does;
//   - a role claim's refresh of the claimant's registration (PutClearingGap) is answered 503 with
//     Retry-After: 1 (roleSetHandler, writeBusUnavailable), and the claim its client sends again
//     once the connection is back is granted;
//   - an edge's renewal of a session through a repository outage (renewThroughOutage, over
//     RenewWithin) logs the loss at WARN while the registration's 503 repositories_unknown stands,
//     and the next heartbeat renews the entry again;
//   - the pending rewrites, the unchanged path and the delete's rewrite each act again as their
//     subtest's helper says (rewritesTryAgainAWriteTheDropLost,
//     unchangedHeartbeatLetsTheSessionLockGoAndRegistersInFull,
//     deletesRewriteLetsTheSessionLockGoAndLandsOnceBack).
//
// The listener's main client connects through a hold. The rows that lose a reply withhold it and
// then drop or cut the connection. A row whose caller reads the entry's mark to act again connects
// through a proxy, which holds the write back from the server before it cuts the connection
// (testnats.Proxy.Withhold), so the lost write does not land; the clear's row made while the
// connection is down cuts it at the write's read of it (bus.KeyValue.Conn), once the clear's leader
// read has answered (cutAtTheWriteAfterLeaderRead).
//
// The controls:
//   - for the clear's row made while the connection is down, probeNATS handing repositoryGapSent its
//     unmarked context: the clear's write waits for the connection with the lock held until its
//     bound (repositoryGapWriteTimeout), on the relay's clock, which the row does not move, so the
//     row fails at its take of the lock, at the test's give-up;
//   - for the clear's rows, owedRepositoryGap reading no mark from the entry: the frame the relay
//     sends once the connection is back carries no mark, and each row fails at its check of it;
//   - for the re-mark's row, reMarkWithheldGap noting nothing when its write fails: the next run's
//     frame carries no mark, and the row fails at its check of it;
//   - for the claim's row, roleSetHandler answering the lost refresh 500 with no Retry-After: the row
//     fails at its check of the answer;
//   - for the renewal's row, renewThroughOutage leaving a failed renewal unlogged: the row fails at
//     its check of the WARN.
func TestASessionEntryWriteTheDropLostIsAnsweredAndEachCallerThatActsAgainRecovers(t *testing.T) {
	t.Parallel()
	t.Run("PutWithin answers the loss", func(t *testing.T) {
		t.Parallel()
		rig, hold, client := mainHeldRig(t)
		const sessionID = "ses_entry_write_lost_answer"
		held := hold.Hold("$KV." + bus.SessionBucket + "." + sessionID)
		answered := make(chan error, 1)
		go func() {
			_, _, err := rig.deps.sessions.PutWithin(testwait.Context(t), sessionID, session.SessionEntry{MachineID: "test-machine"}, nil)
			answered <- err
		}()
		testwait.Receive(t, "the hold to withhold the reply of the entry's write", held.Withheld())
		cutMainConnection(t, hold, client)
		if err := testwait.Receive(t, "the entry write's answer while the hold refuses every reconnect", answered); !errors.Is(err, bus.ErrRequestLostWithConnection) {
			t.Fatalf("the entry write whose reply the drop lost answered %v, want the loss (bus.ErrRequestLostWithConnection)", err)
		}
	})
	t.Run("registersAgain makes the registration's pass again", func(t *testing.T) {
		t.Parallel()
		rig, hold, _ := mainHeldRig(t, bus.WithPromptReconnect())
		const sessionID = "ses_entry_write_lost"
		answer := serveDropping(t, rig, hold, "$KV."+bus.SessionBucket+"."+sessionID, postJSON("/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1")))
		if answer.Code != http.StatusOK {
			t.Fatalf("the registration whose entry write the drop lost answered %d %s, want 200 once it registered again", answer.Code, answer.Body.String())
		}
		lines := rig.logLines(t, "listener registers the session again: a store request lost its NATS connection, which is back", sessionID)
		if len(lines) != 1 {
			t.Fatalf("the registration logged %v, want the one pass it made again", lines)
		}
		if text, _ := lines[0]["error"].(string); !strings.HasPrefix(text, "write the session's entry") || !strings.Contains(text, bus.ErrRequestLostWithConnection.Error()) {
			t.Fatalf("the registration made its pass again for %q, want its entry write's loss", text)
		}
		if entry := rig.entry(t, sessionID); entry.Delivery != session.DeliveryConsumer {
			t.Fatalf("the session's entry after the registration: %+v, want consumer delivery", entry)
		}
		rig.requireConsumer(t, sessionID)
	})
	t.Run("the relay's next run sends the mark a lost clear left on the entry", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name, sessionID, role string
			sent                  bool
		}{
			{"made while the connection is down", "ses_lost_clear_unsent", "lost-clear-unsent", false},
			{"whose request the drop lost", "ses_lost_clear_sent", "lost-clear-sent", true},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				url := testnats.URL(t)
				var (
					proxy   *testnats.Proxy
					hold    *testnats.ReplyHold
					restore func()
					mainURL string
				)
				if row.sent {
					proxy = testnats.StartProxy(t, url)
					mainURL, restore = proxy.URL(), proxy.Restore
				} else {
					hold = testnats.StartReplyHold(t, url)
					mainURL, restore = hold.URL(), hold.Restore
				}
				t.Cleanup(restore)
				client := setupPublishTestClientOn(t, mainURL)
				rig := newSessionConsumerRigWithConnections(t, client, url, url, nil, nil)
				sessionID := row.sessionID
				standIn := startSessionStandIn(t, url, sessionID, nil)
				fake, backoff := pausedOnRoleMessage(t, rig, sessionID, row.role)
				standIn.receive(t, 1)
				// The mark is noted as a withheld event notes it, on the entry and in the relay, so the
				// probe's frame carries the relay's own note and only the entry carries it after.
				mark, err := rig.deps.consumers.relay.(*sessionRelays).noteRepositoryGap(testwait.Context(t), sessionID)
				if err != nil {
					t.Fatalf("mark %s's entry with a repository gap: %v", sessionID, err)
				}
				testwait.Until(t, "this listener's copy of the session's entry to carry the gap mark", func() (string, bool) {
					entry, _ := rig.deps.sessions.Lookup(sessionID)
					return entry.RepositoryGap, entry.RepositoryGap == mark
				})
				bucket := sessionBucketPast(t, url)
				readDown := func() error {
					return testwait.InHelper("the probe's clear of the gap mark", "the listener's main connection to read down once the hub was cut", func() bool { return !client.Connected() })
				}
				// The claim read is the probe's last main-connection call before its frame's send, so
				// the next write of the session's entry is its clear's.
				var claimRead sync.Once
				var cut <-chan error
				if row.sent {
					write := make(chan *testnats.Withheld, 1)
					setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{relayClaimRead: func(string) error {
						claimRead.Do(func() { write <- proxy.Withhold("$KV."+bus.SessionBucket+"."+sessionID, "") })
						return nil
					}})
					fake.Set(backoff)
					held := testwait.Receive(t, "the probe's read of the role's claim", write)
					testwait.Receive(t, "the proxy to hold the probe's clear of the gap mark back from the server", held.Held())
					proxy.Cut()
					down := make(chan error, 1)
					down <- readDown()
					held.Release()
					cut = down
				} else {
					arm, atWrite := cutAtTheWriteAfterLeaderRead(t, rig.deps.consumers, rig.deps.sessions, sessionID, func() error {
						hold.Cut()
						return readDown()
					})
					setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{relayClaimRead: func(string) error {
						claimRead.Do(arm)
						return nil
					}})
					fake.Set(backoff)
					cut = atWrite
				}
				if err := testwait.Receive(t, "the probe's clear of the gap mark to cut the main connection", cut); err != nil {
					t.Fatal(err)
				}
				requireLockLetGoWhileDown(t, &rig.deps.consumers.locks, client, sessionID)
				probe := standIn.receive(t, 1)[0]
				requireRepositoryGap(t, "the probe's frame", probe)
				if !slices.ContainsFunc(edgeSessionLogLines(rig.harness.logs.String(), "WARN", "edge listener could not clear the session's repository gap on its entry", sessionID), func(line map[string]any) bool {
					text, _ := line["error"].(string)
					return strings.HasPrefix(text, "write session "+sessionID+" to clear its repository gap") && strings.Contains(text, bus.ErrRequestLostWithConnection.Error())
				}) {
					t.Fatalf("the probe logged no failed clear of the gap mark naming its write's loss (%v)", bus.ErrRequestLostWithConnection)
				}
				restore()
				standIn.reply(probe, relayReplyReceived)
				requireRepositoryGap(t, "the frame the relay sent once the main connection was back", standIn.receive(t, 1)[0])
				testwait.Until(t, "the session's stored entry to carry no gap mark once a frame on the connection that came back carried it", func() (string, bool) {
					gap, err := storedRepositoryGap(bucket, sessionID)
					if err != nil {
						return err.Error(), false
					}
					return gap, gap == ""
				})
			})
		}
	})
	t.Run("the relay's next run sends the fresh mark a lost re-mark noted", func(t *testing.T) {
		t.Parallel()
		url := testnats.URL(t)
		proxy := testnats.StartProxy(t, url)
		t.Cleanup(proxy.Restore)
		client := setupPublishTestClientOn(t, proxy.URL())
		rig := newSessionConsumerRigWithConnections(t, client, url, url, nil, nil)
		const sessionID = "ses_entry_write_lost_remark"
		standIn := startSessionStandIn(t, url, sessionID, nil)
		fake, backoff := pausedOnRoleMessage(t, rig, sessionID, "entry-write-lost-remark")
		standIn.receive(t, 1)
		if _, err := rig.deps.consumers.relay.(*sessionRelays).noteRepositoryGap(testwait.Context(t), sessionID); err != nil {
			t.Fatalf("mark %s's entry with a repository gap: %v", sessionID, err)
		}
		bucket := sessionBucketPast(t, url)
		fake.Set(backoff)
		probe := standIn.receive(t, 1)[0]
		requireRepositoryGap(t, "the probe's frame", probe)
		testwait.Until(t, "the probe's clear of the gap mark to land", func() (string, bool) {
			gap, err := storedRepositoryGap(bucket, sessionID)
			if err != nil {
				return err.Error(), false
			}
			return gap, gap == ""
		})
		// The nak of the gap-marked probe is the session's refusal of it: the relay re-marks the
		// session off the reply's callback, and the probe waits out the nak's delay on the relay's
		// clock, which only the row moves, before the relay's next run.
		write := proxy.Withhold("$KV."+bus.SessionBucket+"."+sessionID, "")
		standIn.reply(probe, relayReplyNak)
		testwait.Receive(t, "the proxy to hold the re-mark's write back from the server", write.Held())
		proxy.Cut()
		testwait.Until(t, "the listener's main connection to read down once the proxy was cut", func() (bool, bool) {
			up := client.Connected()
			return up, !up
		})
		write.Release()
		lines := testwait.Until(t, "the re-mark to log its write's failure", func() ([]map[string]any, bool) {
			lines := edgeSessionLogLines(rig.harness.logs.String(), "WARN", "session relay could not re-mark a withheld gap frame's session; its next run sends a fresh mark it noted", sessionID)
			return lines, len(lines) > 0
		})
		if len(lines) != 1 || !strings.Contains(fmt.Sprint(lines[0]["error"]), bus.ErrRequestLostWithConnection.Error()) {
			t.Fatalf("the re-mark logged %v, want one line naming its write's loss (%v)", lines, bus.ErrRequestLostWithConnection)
		}
		proxy.Restore()
		testwait.Until(t, "the listener's main connection to be back", func() (bool, bool) {
			up := client.Connected()
			return up, up
		})
		if gap, err := storedRepositoryGap(bucket, sessionID); err != nil || gap != "" {
			t.Fatalf("the session's stored entry carries the gap mark %q (%v) after the lost re-mark, want none: the proxy held its write back from the server", gap, err)
		}
		settled := backoff.Add(relayNakDelayFor(relayNakDelay, 1))
		fake.AwaitArmedAt(t, "the probe's wait out of the nak's delay", settled)
		fake.Set(settled)
		requireRepositoryGap(t, "the frame of the relay's next run, with no mark on the entry", standIn.receive(t, 1)[0])
	})
	t.Run("the role claim route answers a refresh whose write the drop lost 503", func(t *testing.T) {
		t.Parallel()
		rig, hold, _ := mainHeldRig(t)
		const sessionID, role = "ses_entry_write_lost_claim", "entry-write-lost-claim"
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		claim := postJSON("/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessionID, role))
		answer := serveDropping(t, rig, hold, "$KV."+bus.SessionBucket+"."+sessionID, claim)
		if body := answer.Body.String(); answer.Code != http.StatusServiceUnavailable || answer.Header().Get("Retry-After") != "1" ||
			!strings.Contains(body, "refresh role claimant registration") || !strings.Contains(body, bus.ErrRequestLostWithConnection.Error()) {
			t.Fatalf("the claim whose refresh of the claimant's registration the drop lost answered %d (Retry-After %q) %s, want 503 with Retry-After: 1 naming the refresh's loss (%v)",
				answer.Code, answer.Header().Get("Retry-After"), body, bus.ErrRequestLostWithConnection)
		}
		grantRoleClaim(t, rig.mux, sessionID, role, "", false)
	})
	t.Run("the edge's renewal through a repository outage warns of a write the drop lost while its 503 stands", func(t *testing.T) {
		t.Parallel()
		url := testnats.URL(t)
		hold := testnats.StartReplyHold(t, url)
		t.Cleanup(hold.Restore)
		client := relayRigClient(t, hold.URL(), bus.WithReconnectWait(10*time.Millisecond))
		rig := newEdgeRigServingOn(t, []string{"PRIV"}, newRelayRigUnownedOn(t, client, url, relayPauseFirst, relayPauseMax), func(relay *sessionRelays) {
			relay.clock = clocktest.New(time.Now())
		})
		const sessionID, pub = "ses_entry_write_lost_renewal", "notifications.github.acme.pub.>"
		token := rig.personToken(sessionID, "PRIV")
		requireStatus(t, rig.subscribe(t, token, sessionID, pub), http.StatusOK, "the registration following acme/pub")
		rig.repositories.failWith(http.StatusServiceUnavailable)
		rig.clock.advance(edgeRepositoryAnswerLife + time.Second)
		held := hold.Hold("$KV." + bus.SessionBucket + "." + sessionID)
		answers := serveInBackground(rig.handler, brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/interests/subscribe", token, consumerRegistration(sessionID, "epoch-1", pub)))
		testwait.Receive(t, "the hold to withhold the reply of the heartbeat's renewal of the entry", held.Withheld())
		cutMainConnection(t, hold, client)
		requireEdgeRefusal(t, testwait.Receive(t, "the heartbeat's answer while the hold refuses every reconnect", answers),
			http.StatusServiceUnavailable, edgeRepositoriesUnknown, "the heartbeat during the repository outage whose renewal the drop lost")
		if !slices.ContainsFunc(edgeSessionLogLines(rig.harness.logs.String(), "WARN", "listener could not renew the session's entry through the outage of a read its registration needs", sessionID), func(line map[string]any) bool {
			text, _ := line["error"].(string)
			return strings.HasPrefix(text, "write session "+sessionID+" to renew it") && strings.Contains(text, bus.ErrRequestLostWithConnection.Error())
		}) {
			t.Fatalf("the heartbeat logged no failed renewal naming its write's loss (%v)", bus.ErrRequestLostWithConnection)
		}
		hold.Restore()
		testwait.Until(t, "the listener's main connection to be back", func() (bool, bool) {
			up := client.Connected()
			return up, up
		})
		_, lost := storedEdgeSessionRecord(t, rig, sessionID)
		requireEdgeRefusal(t, rig.subscribe(t, token, sessionID, pub), http.StatusServiceUnavailable, edgeRepositoriesUnknown, "the next heartbeat during the repository outage")
		if _, renewed := storedEdgeSessionRecord(t, rig, sessionID); renewed <= lost {
			t.Fatalf("the next heartbeat during the repository outage left %s's entry at revision %d, the lost renewal's %d: want it renewed again", sessionID, renewed, lost)
		}
	})
	t.Run("the edge gives a withheld event whose mark write was lost back to its next delivery", func(t *testing.T) {
		t.Parallel()
		url := testnats.URL(t)
		hold := testnats.StartReplyHold(t, url)
		t.Cleanup(hold.Restore)
		client := relayRigClient(t, hold.URL(), bus.WithReconnectWait(10*time.Millisecond))
		rig := newEdgeRigServingOn(t, []string{"PRIV"}, newRelayRigUnownedOn(t, client, url, relayPauseFirst, relayPauseMax), shortenEdgeNakLadder, func(relay *sessionRelays) {
			relay.clock = clocktest.New(time.Now())
		})
		const sessionID = "ses_entry_write_lost_give_back"
		requireNakChain, _ := watchEdgeNaksOn(t, rig, testnats.Connect(t, url), sessionID)
		standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
		requireStatus(t, rig.subscribe(t, rig.personToken(sessionID, "PRIV"), sessionID, "notifications.github.acme.pub.>"), http.StatusOK, "the registration")
		first, firstSeq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
		requireFrames(t, standIn.receive(t, 1), first)
		awaitEdgeAckOnFirstDelivery(t, rig, sessionID, firstSeq)
		consumer := func() *jetstream.ConsumerInfo { return edgeConsumerInfo(t, rig, sessionID) }

		rig.repositories.failWith(http.StatusServiceUnavailable)
		rig.clock.advance(edgeRepositoryAnswerLife + time.Second)
		before := consumer().Delivered.Consumer
		held := hold.Hold("$KV." + bus.SessionBucket + "." + sessionID)
		rig.storeGithubEvent(t, "acme/pub", "pr.1")
		testwait.Receive(t, "the hold to withhold the reply of the withheld event's mark write", held.Withheld())
		cutMainConnection(t, hold, client)
		info := testwait.Until(t, "the relay to give back or acknowledge the acme/pub event", func() (*jetstream.ConsumerInfo, bool) {
			info := consumer()
			return info, info.Delivered.Stream > firstSeq && (edgeGiveBacks(rig, sessionID) >= 1 || info.AckFloor.Stream >= info.Delivered.Stream)
		})
		seq := info.Delivered.Stream
		if info.AckFloor.Stream >= seq {
			t.Fatalf("%s's consumer acknowledged the withheld acme/pub event (seq %d, ack floor %d) while its mark write was lost: a move before the next frame loses the mark", sessionID, seq, info.AckFloor.Stream)
		}
		requireNakChain(seq, 1)
		if !slices.ContainsFunc(edgeSessionLogLines(rig.harness.logs.String(), "WARN", "edge listener gave a withheld GitHub event back to the server", sessionID), func(line map[string]any) bool {
			text, _ := line["error"].(string)
			return strings.Contains(text, bus.ErrRequestLostWithConnection.Error())
		}) {
			t.Fatalf("the relay logged no give-back naming its mark write's loss (%v)", bus.ErrRequestLostWithConnection)
		}

		hold.Restore()
		testwait.Until(t, "the listener's main connection to be back", func() (bool, bool) {
			up := client.Connected()
			return up, up
		})
		testwait.Until(t, "the event delivered again to mark the entry and be acknowledged", func() (string, bool) {
			entry, info := storedEdgeSessionEntry(t, rig, sessionID), consumer()
			return fmt.Sprintf("mark %q, ack floor %d", entry.RepositoryGap, info.AckFloor.Stream), entry.RepositoryGap != "" && info.AckFloor.Stream >= seq
		})
		requireNakChain(seq, consumer().Delivered.Consumer-before-1)
		if got := rig.withheld(t, "answer_unknown"); got != 1 {
			t.Fatalf(`envoy_edge_github_withheld_total{reason="answer_unknown"} = %d, want 1: the event is withheld once, however often it was given back`, got)
		}
	})
	t.Run("sessionRewrites.run tries a rewrite whose reply the drop lost again", func(t *testing.T) {
		t.Parallel()
		rewritesTryAgainAWriteTheDropLost(t)
	})
	t.Run("rewriteAfterDelete lets the session lock go and hands its rewrite over", func(t *testing.T) {
		t.Parallel()
		deletesRewriteLetsTheSessionLockGoAndLandsOnceBack(t)
	})
	t.Run("registerUnchanged lets the session lock go and takes the full path", func(t *testing.T) {
		t.Parallel()
		unchangedHeartbeatLetsTheSessionLockGoAndRegistersInFull(t)
	})
}

// requireRepositoryGap fails t unless frame carries the repository gap the session is owed.
func requireRepositoryGap(t *testing.T, what string, frame relayedFrame) {
	t.Helper()
	if gap, reason := frame.msg.Header.Get(bus.RelayHeaderGap), frame.msg.Header.Get(bus.RelayHeaderGapReason); gap != "true" || reason != bus.RelayGapRepositoryWithheld.Name() {
		t.Fatalf("%s carries %s %q and %s %q, want true and %s: the repository gap the session is owed", what, bus.RelayHeaderGap, gap, bus.RelayHeaderGapReason, reason, bus.RelayGapRepositoryWithheld.Name())
	}
}

// sessionBucketPast opens the session bucket on a connection of the test's own to url, past
// whatever hold or proxy the listener's main client goes through.
func sessionBucketPast(t *testing.T, url string) natsgo.KeyValue {
	t.Helper()
	js, err := testnats.Connect(t, url).JetStream()
	if err != nil {
		t.Fatalf("a jetstream context past the listener's connection: %v", err)
	}
	bucket, err := js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket past the listener's connection: %v", err)
	}
	return bucket
}

// storedRepositoryGap is the gap mark sessionID's entry carries as bucket stores it.
func storedRepositoryGap(bucket natsgo.KeyValue, sessionID string) (string, error) {
	stored, err := bucket.Get(sessionID)
	if err != nil {
		return "", err
	}
	var entry session.SessionEntry
	if err := json.Unmarshal(stored.Value(), &entry); err != nil {
		return "", err
	}
	return entry.RepositoryGap, nil
}
