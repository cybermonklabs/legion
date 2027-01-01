package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

const retriedSession = "mention-retry"

const retrySweepInterval = time.Second

type storingListener struct {
	url string
	js  natsgo.JetStreamContext
}

func startStoringListener(t *testing.T, js natsgo.JetStreamContext) *storingListener {
	t.Helper()
	l := &storingListener{js: js}
	server := httptest.NewServer(http.HandlerFunc(l.serve))
	t.Cleanup(server.Close)
	l.url = server.URL
	return l
}

func (l *storingListener) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
		_, _ = fmt.Fprintf(w, `{"session_id":%q,"title":"worker","state":"live","roles":[],"capabilities":["steer","aside","btw"]}`,
			strings.TrimPrefix(r.URL.Path, "/v1/registry/"))
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
		var send listenerwire.SendRequest
		if err := json.NewDecoder(r.Body).Decode(&send); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		item := contracts.AgentSendEnvelope(send.TargetSession, send.IdempotencyKey, contracts.Message{
			Source: send.Source, SourceSession: send.SourceSession, Text: send.Message, Payload: send.Payload,
		})
		data, err := json.Marshal(item)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		stored, err := l.js.Publish(item.Topic, data, natsgo.MsgId(envoybustest.ForwardMsgID(item.DedupeKey, item.Topic)), natsgo.Context(r.Context()))
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"event_id": item.EventID, "recipient": send.TargetSession, "state": "connected", "duplicate": stored.Duplicate,
		})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (l *storingListener) handed(t *testing.T, session string) []string {
	t.Helper()
	subject := contracts.LegacyAgentSubject(session)
	info, err := l.js.StreamInfo(testnatsstream.NotificationsStream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatalf("read how many frames %s holds: %v", subject, err)
	}
	frames, err := l.js.SubscribeSync(subject, natsgo.OrderedConsumer(), natsgo.DeliverAll())
	if err != nil {
		t.Fatalf("read the frames of %s: %v", subject, err)
	}
	defer func() { _ = frames.Unsubscribe() }()
	handed := []string{}
	for range info.State.Subjects[subject] {
		frame, err := frames.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("read a frame of %s: %v", subject, err)
		}
		var item struct {
			Payload string `json:"payload"`
		}
		var carried struct {
			Delivery struct {
				Attempt int    `json:"attempt"`
				Mode    string `json:"mode"`
			} `json:"delivery"`
		}
		if err := json.Unmarshal(frame.Data, &item); err != nil {
			t.Fatalf("decode a frame of %s: %v: %s", subject, err, frame.Data)
		}
		if err := json.Unmarshal([]byte(item.Payload), &carried); err != nil {
			t.Fatalf("decode the payload of a frame of %s: %v: %s", subject, err, frame.Data)
		}
		handed = append(handed, fmt.Sprintf("%d %s", carried.Delivery.Attempt, carried.Delivery.Mode))
	}
	return handed
}

type mentionRetryRig struct {
	database *store.Store
	process  *dispatchProcess
	listener *storingListener
	issue    string
}

func startMentionRetryRig(t *testing.T) *mentionRetryRig {
	t.Helper()
	_, natsURL := testnats.Start(t)
	conn := testnats.Connect(t, natsURL)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	rig := &mentionRetryRig{database: storetest.Open(t), listener: startStoringListener(t, js)}
	rig.process = startDispatchProcessWith(t, rig.database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL: natsURL,
		Env: map[string]string{
			"ENVOY_URL": rig.listener.url,
			"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": retrySweepInterval.String(),
		},
	})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch's output:\n%s", rig.process.Output.String())
		}
	})
	rig.process.waitHealthy(t)
	rig.issue, _ = rig.process.createIssue(t)
	return rig
}

func (r *mentionRetryRig) mention(t *testing.T) string {
	t.Helper()
	comment := r.process.mention(t, r.issue, "Please read this.", "session:"+retriedSession)
	r.requireAttempts(t, comment, "1 steer sent")
	return comment
}

func (r *mentionRetryRig) retry(t *testing.T, comment, mode string, attempt int) {
	t.Helper()
	var answered struct {
		Attempt  int    `json:"attempt"`
		Delivery string `json:"delivery"`
	}
	answer := r.process.call(t, http.MethodPost, "/api/v1/comments/"+comment+"/deliveries",
		fmt.Sprintf(`{"delivery":%q}`, mode), http.StatusCreated)
	if err := json.Unmarshal(answer, &answered); err != nil {
		t.Fatalf("decode the Retry's answer: %v: %s", err, answer)
	}
	if answered.Attempt != attempt || answered.Delivery != mode {
		t.Fatalf("the Retry in %s answered attempt %d in %s, want attempt %d in %s", mode, answered.Attempt, answered.Delivery, attempt, mode)
	}
}

func (r *mentionRetryRig) requireAttempts(t *testing.T, comment string, want ...string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the mention's attempts to read %q", want), func() ([]string, bool) {
		rows, err := r.database.Pool.Query(testwait.Context(t), `
			select attempt || ' ' || delivery || ' ' || state || case when duplicate then ' duplicate' else '' end
			       || case when state = 'failed' then ': ' || error else '' end
			from comment_deliveries where comment_id = $1 order by attempt
		`, comment)
		if err != nil {
			t.Fatalf("read the mention's attempts: %v", err)
		}
		defer rows.Close()
		var attempts []string
		for rows.Next() {
			var attempt string
			if err := rows.Scan(&attempt); err != nil {
				t.Fatalf("scan an attempt: %v", err)
			}
			attempts = append(attempts, attempt)
		}
		return attempts, rows.Err() == nil && slices.Equal(attempts, want)
	})
}

func (r *mentionRetryRig) requireHanded(t *testing.T, when string, want ...string) {
	t.Helper()
	if handed := r.listener.handed(t, retriedSession); !slices.Equal(handed, want) {
		t.Fatalf("%s, %s was handed the attempts %q, want %q", when, retriedSession, handed, want)
	}
}

func (r *mentionRetryRig) exec(t *testing.T, what, statement string, args ...any) {
	t.Helper()
	tag, err := r.database.Pool.Exec(testwait.Context(t), statement, args...)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if strings.HasPrefix(tag.String(), "UPDATE 0") || strings.HasPrefix(tag.String(), "DELETE 0") {
		t.Fatalf("%s changed no row", what)
	}
}

const supersededMention = "superseded by a later attempt of this mention; it may already have been delivered"

func TestARetryOfAMentionGoesOutInItsOwnMode(t *testing.T) {
	t.Parallel()

	t.Run("each Retry is handed to the session, and a resend of one is not", func(t *testing.T) {
		t.Parallel()
		rig := startMentionRetryRig(t)
		comment := rig.mention(t)
		rig.retry(t, comment, "steer", 2)
		rig.requireAttempts(t, comment, "1 steer sent", "2 steer sent")
		rig.retry(t, comment, "btw", 3)
		rig.requireAttempts(t, comment, "1 steer sent", "2 steer sent", "3 btw sent")
		rig.requireHanded(t, "after two Retries", "1 steer", "2 steer", "3 btw")

		rig.exec(t, "leave attempt 3 as a send whose answer was lost", `
			with owed as (
				update comment_deliveries set state = 'pending', envelope_id = null, claimed_at = now()
				where comment_id = $1 and attempt = 3
				returning claimed_at
			)
			update delivery_intents i set state = 'pending', settled_at = null, attempt_count = 1, next_attempt_at = now(), claimed_at = owed.claimed_at
			from owed where i.post_kind = 'comment' and i.post_id = $1 and i.attempt = 3
		`, comment)
		if _, err := rig.database.Pool.Exec(testwait.Context(t), `select pg_notify('dispatch_delivery_intents', '')`); err != nil {
			t.Fatalf("wake the outbox: %v", err)
		}
		rig.requireAttempts(t, comment, "1 steer sent", "2 steer sent", "3 btw sent duplicate")
		rig.requireHanded(t, "after the resend of attempt 3", "1 steer", "2 steer", "3 btw")
	})

	t.Run("a Retry of a four-day-old mention goes out under its own key and does not end for its age", func(t *testing.T) {
		t.Parallel()
		rig := startMentionRetryRig(t)
		comment := rig.mention(t)
		const ended = "not sent: the relay could not send it within 72 hours of its write"
		facts.ExecItems(t, rig.database.Pool, `update comments set created_at = created_at - interval '4 days' where id = $1`, comment)
		for _, aged := range []struct{ what, statement string }{
			{"attempt 1, ended for its age", `
				update comment_deliveries set created_at = created_at - interval '4 days', state = 'failed', error = '` + ended + `', envelope_id = null
				where comment_id = $1`},
			{"attempt 1's intent", `
				update delivery_intents set created_at = created_at - interval '4 days', state = 'failed', last_error = '` + ended + `'
				where post_kind = 'comment' and post_id = $1`},
		} {
			rig.exec(t, "age "+aged.what, aged.statement, comment)
		}
		rig.retry(t, comment, "steer", 2)
		rig.requireAttempts(t, comment, "1 steer failed: "+ended, "2 steer sent")
		rig.requireHanded(t, "after the Retry", "1 steer", "2 steer")
		var key string
		if err := rig.database.Pool.QueryRow(testwait.Context(t), `
			select dedupe_id from delivery_intents where post_kind = 'comment' and post_id = $1 and attempt = 2
		`, comment).Scan(&key); err != nil {
			t.Fatalf("read the Retry's key: %v", err)
		}
		if want := comment + ":session:" + retriedSession + ":steer:2"; key != want {
			t.Fatalf("the Retry went out under %q, want %q", key, want)
		}
	})

	for _, owed := range []struct{ what, statement string }{
		{"in back-off", `
			update delivery_intents set state = 'pending', settled_at = null, attempt_count = 1, claimed_at = null,
			       last_error = 'the listener was not up', next_attempt_at = now() + interval '1 hour'
			where post_kind = 'comment' and post_id = $1 and attempt = 1`},
		{"with no intent", `delete from delivery_intents where post_kind = 'comment' and post_id = $1 and attempt = 1`},
	} {
		for _, mode := range []string{"steer", "btw"} {
			t.Run("a Retry in "+mode+" over an attempt "+owed.what, func(t *testing.T) {
				t.Parallel()
				rig := startMentionRetryRig(t)
				comment := rig.mention(t)
				rig.exec(t, "leave attempt 1 pending, its claim free", `
					update comment_deliveries set state = 'pending', envelope_id = null, claimed_at = null where comment_id = $1
				`, comment)
				rig.exec(t, "leave attempt 1 "+owed.what, owed.statement, comment)
				rig.retry(t, comment, mode, 2)
				rig.requireAttempts(t, comment, "1 steer failed: "+supersededMention, "2 "+mode+" sent")
				rig.requireHanded(t, "after the Retry", "1 steer", "2 "+mode)
			})
		}
	}
}
