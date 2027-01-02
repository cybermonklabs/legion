//go:build multiprocess && testhooks

package main

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	dispatchgithubtest "github.com/sjawhar/envoy/internal/dispatch/github/githubtest"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/push/webpush/webpushtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func (r *workerAloneRig) seedItemClaimMarks() {
	r.exec(`insert into pull_request_heads (repo, number, head_sha, state, issue_key, event_at)
		values ('acme/alone', 41, repeat('4', 40), 'open', 'ACME-1', now())`)
}

func (r *workerAloneRig) serveAccessLosses() map[string]string {
	r.t.Helper()
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var losses cipherwire.AccessLosses
		if req.URL.Path != "/v1/access-losses" || json.NewDecoder(req.Body).Decode(&losses) != nil {
			http.NotFound(w, req)
			return
		}
		r.told.Store(&losses)
		w.WriteHeader(http.StatusNoContent)
	}))
	r.t.Cleanup(broker.Close)
	token := filepath.Join(r.t.TempDir(), "broker-token")
	if err := os.WriteFile(token, []byte("account-token"), 0o600); err != nil {
		r.t.Fatal(err)
	}
	return map[string]string{"DISPATCH_AGENT_SECRETS_URL": broker.URL, "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": token}
}

func (r *workerAloneRig) seedAccessLoss() {
	r.exec(`insert into access_losses (person, project) values ('lost@example.com', 'ACME')`)
}

func (r *workerAloneRig) checkAccessLoss() {
	r.waitSQL(`select not exists (select from access_losses)`)
	if told := r.told.Load(); told == nil || len(told.Losses) != 1 || told.Losses[0].Person != "lost@example.com" || told.Losses[0].Project != "ACME" {
		r.t.Errorf("the worker deleted the note of a lost project and told the broker %+v", told)
	}
}

func (r *workerAloneRig) publishCICopy() {
	r.t.Helper()
	r.waitFor("the CI intake's durable", func() bool {
		_, err := r.js.ConsumerInfo(cievidence.CopiesStream, envoybustest.DispatchCIDurable)
		return err == nil
	})
	subject := contracts.GitHubCICopyReferenceStreamSubject(contracts.GithubCICopySubject("acme", "ci-alone", "workflow_job", "completed"))
	payload, err := json.Marshal(map[string]any{
		"action": "completed", "repository": map[string]any{"full_name": "acme/ci-alone"},
		"workflow_job": map[string]any{
			"id": 701, "run_id": 70, "run_attempt": 1, "name": "unit", "head_sha": strings.Repeat("7", 40),
			"status": "completed", "conclusion": "success",
		},
	})
	if err != nil {
		r.t.Fatal(err)
	}
	data, err := json.Marshal(contracts.Envelope{
		EventID: "event-ci-alone", Source: "github", SourceEventID: "ci-alone", Topic: subject,
		DedupeKey: contracts.GithubCICopyDedupeKey("ci-alone"), IssuedAt: 1, PayloadSummary: "workflow_job", Payload: string(payload),
	})
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.js.PublishMsg(&natsgo.Msg{Subject: subject, Data: data, Header: natsgo.Header{natsgo.MsgIdHdr: []string{"ci-alone"}}}); err != nil {
		r.t.Fatalf("publish a CI copy: %v", err)
	}
}

func (r *workerAloneRig) checkCIIntake() {
	r.waitSQL(`select exists (select from ci_event_positions where durable = $1 and last_applied_seq > 0)`, envoybustest.DispatchCICopiesPosition)
	r.waitWebhookTime("ci", "check_states_owed")
}

func (r *workerAloneRig) waitWebhookTime(event, projection string) {
	r.t.Helper()
	sample := fmt.Sprintf("%s_count{event=%q,projection=%q}", delivery.WebhookProjectionMetric, event, projection)
	r.waitFor("/metrics to serve "+sample, func() bool { return metricSample(r.t, scrapeMetrics(r.t, r.p), sample) > 0 })
}

func (r *workerAloneRig) seedPush() {
	r.pushDevice = r.push.Subscribe(r.t)
	seedDuePush(r.exec, "ALONEPUSH", r.pushDevice)
}

func (r *workerAloneRig) checkPush() {
	r.waitSQL(duePushSent)
	requireOneDuePush(r.t, r.push, r.pushDevice)
}

const (
	duePushRecipient = "push-recipient@example.test"
	duePushAsk       = "50000000-0000-0000-0000-000000000001"
	duePushSent      = `select exists (select from push_deliveries where ask_id = '` + duePushAsk + `' and sent_at is not null)`
	duePushOwed      = `select exists (select from push_deliveries where ask_id = '` + duePushAsk + `' and sent_at is null and next_attempt_at <= now())`
)

func pushSenderEnv(t *testing.T, service *webpushtest.Service) map[string]string {
	t.Helper()
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		pushVAPIDSetting + "_FILE": writeFile(t, "vapid", base64.RawURLEncoding.EncodeToString(key.Bytes())),
		pushOriginsSetting:         service.URL(),
	}
}

func seedDuePush(exec func(string, ...any), project string, device webpushtest.Subscription) {
	issue := project + "-1"
	exec(`insert into people (email, last_request_at) values ($1, now())`, duePushRecipient)
	exec(`insert into projects (key, name, default_assignee) values ($1, 'Push recipient', $2)`, project, duePushRecipient)
	exec(`insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, $2, 1, 'Due push', '{"kind":"user","id":"author"}', 'U')`, issue, project)
	exec(`insert into asks (id, issue_key, author, question) values ($1, $2, '{"kind":"user","id":"author"}', 'Is the due push sent?')`, duePushAsk, issue)
	exec(`insert into push_subscriptions (endpoint, login, p256dh, auth, origin, session_generation, device_label)
		values ($1, $2, $3, $4, 'http://127.0.0.1', 0, 'multiprocess')`, device.Endpoint, duePushRecipient,
		base64.RawURLEncoding.EncodeToString(device.P256dh), base64.RawURLEncoding.EncodeToString(device.Auth))
	exec(`insert into push_waits (ask_id, login, found_at) values ($1, $2, now())`, duePushAsk, duePushRecipient)
	exec(`insert into push_deliveries (ask_id, login, endpoint, found_at, next_attempt_at) values ($1, $2, $3, now(), now())`,
		duePushAsk, duePushRecipient, device.Endpoint)
}

const pastBlockTextShortened = `select exists (select from document_block_texts t join artifacts a on a.id = t.artifact_id
	where a.slug = 'past-block-text' and t.version = 1 and t.kept_text is null and t.shortened_version = 1)`

func seedPastBlockText(exec func(string, ...any), issue string) {
	exec(`insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		select key, project_key, 'past-block-text', 'past-block-text.md', 'doc', '{"kind":"user","id":"alice"}' from issues where key = $1`, issue)
	for i, text := range []string{strings.Repeat("A long past paragraph. ", 250), "The newest text."} {
		exec(`with version as (
			insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
			select id, $1::int, $2::text, '[]', now() - interval '13 hours' from artifacts where slug = 'past-block-text'
			returning artifact_id, number
		)
		insert into document_block_text_store (artifact_id, block_id, version, kept_text)
		select artifact_id, 'past', number, $2::text from version`, i+1, text)
	}
	exec(`update document_block_text_compaction set paused = false`)
}

func requireOneDuePush(t *testing.T, service *webpushtest.Service, device webpushtest.Subscription) {
	t.Helper()
	requests := service.Requests()
	if len(requests) != 1 {
		t.Fatalf("the loopback push service received %d pushes, want one", len(requests))
	}
	if requests[0].Err != nil || requests[0].Endpoint != device.Endpoint {
		t.Fatalf("the push to %s was refused or went to another endpoint: %v", requests[0].Endpoint, requests[0].Err)
	}
	var message struct {
		Notification struct {
			Data struct {
				AskID string `json:"ask_id"`
			} `json:"data"`
		} `json:"notification"`
	}
	if err := json.Unmarshal(requests[0].Plaintext, &message); err != nil || message.Notification.Data.AskID != duePushAsk {
		t.Fatalf("the push names ask %q, want %s: %v", message.Notification.Data.AskID, duePushAsk, err)
	}
}

func (r *workerAloneRig) seedMergeWindowJournal() {
	r.exec(`insert into merge_window_events (repo, number, head, kind, source, event_at)
		values ('acme/alone', 1, 'h', 'push', 'github', now() - interval '31 days')`)
	r.exec(`insert into merge_window_dispatch_changes (issue, kind, source_id, changed_at)
		values ('ACME-1', 'result', 'alone', now() - interval '2 days')`)
}

func (r *workerAloneRig) seedResume() {
	var message string
	r.scan(`with made as (
		insert into comments (issue_key, author, body, moved)
		values ('ACME-1', `+workerAloneActor+`, 'Owed to a session before the worker starts.', true)
		returning id
	)
	insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
	select id, 'session:' || $1, 'steer', $1 from made returning comment_id::text`, []any{resumeSession.SessionID}, &message)
	r.exec(`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, requested_by, queues_unknown_session)
		select id, 'session:' || $2, 1, 'steer', $2, 'pending', author, true from comments where id = $1::uuid`, message, resumeSession.SessionID)
	backDatePendingAttempts(r.t, r.db)
	r.owed = commentDelivery("the worker's owed delivery", message+":steer")
	r.scan(`with comment as (
		insert into comments (issue_key, author, body)
		values ('ACME-1', `+workerAloneActor+`, 'A mention its comment no longer holds.')
		returning id
	)
	insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at)
	select id, 'session:' || $1, 1, 'steer', $1, 'pending', now() - interval '10 minutes', now() - interval '10 minutes'
	from comment returning comment_id::text`, []any{resumeSession.SessionID}, &r.unsendable)
}

func (r *workerAloneRig) checkResume() {
	r.waitSQL(`select exists (select from comment_deliveries where comment_id = $1::uuid and attempt = 1 and state = 'sent')`,
		strings.TrimSuffix(r.owed.key, ":steer"))
	requireDeliveredOnce(r.t, &dispatchPair{database: r.db, a: r.p, b: r.p}, r.listener, 0, r.owed)
	r.waitSQL(`select exists (select from comment_deliveries where comment_id = $1::uuid and attempt = 1
		and state = 'failed' and error = 'not sent: the comment no longer mentions this target')`, r.unsendable)
	var receipts int
	r.scan(`select count(*) from events where type = 'comment.delivery' and payload->>'comment_id' = $1`,
		[]any{r.unsendable}, &receipts)
	if receipts != 1 {
		r.t.Errorf("the settled attempt of comment %s has %d receipts, want one", r.unsendable, receipts)
	}
}

func backDatePendingAttempts(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update comment_deliveries
		set claimed_at = claimed_at - interval '2 minutes', created_at = created_at - interval '2 minutes'
		where state = 'pending'
	`); err != nil {
		t.Fatalf("back-date the pending attempts: %v", err)
	}
}

func (r *workerAloneRig) seedOutbox() {
	for i, issue := range []string{"ACME-1", "ACME-2"} {
		kind := []string{"issue.created", "issue.updated"}[i]
		sub, err := r.conn.SubscribeSync(contracts.DispatchIssueSubject("ACME", issue, kind))
		if err != nil {
			r.t.Fatal(err)
		}
		r.subs = append(r.subs, sub)
		id := textversionstest.CommitEvents(r.t, r.db, events.NewBroker(), model.Event{
			IssueKey: &issue, Type: kind, Notify: true, Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.IssueEventPayload{Issue: model.Issue{Key: issue, Title: "The outbox's " + kind}},
		})[0]
		r.outboxIDs = append(r.outboxIDs, id)
	}
	if err := r.conn.FlushWithContext(r.ctx); err != nil {
		r.t.Fatal(err)
	}
	r.exec(`insert into outbox_role_undelivered_notes
		(event_id, role, issue_key, event_type, keeps, reason, window_opened_at)
		values ($1, 'reviewer', 'ACME-1', 'issue.created', 1, 'expired', now() - interval '2 hours')`, r.outboxIDs[0])
}

func (r *workerAloneRig) checkOutbox() {
	r.waitSQL(`select count(*) = $2 from event_delivery where id = any($1::bigint[]) and published_at is not null`, r.outboxIDs, len(r.outboxIDs))
	r.waitSQL(`select exists (select from outbox_role_undelivered_notes n join comments c on c.id = n.comment_id
		where n.event_id = $1 and n.role = 'reviewer' and n.posted_at is not null and c.issue_key = 'ACME-1'
		and c.body like '%reviewer%' and c.body like '%issue.created%')`, r.outboxIDs[0])
	for i, sub := range r.subs {
		msg, err := sub.NextMsgWithContext(r.ctx)
		if err != nil {
			r.t.Fatalf("no publication on %s: %v", sub.Subject, err)
		}
		var env contracts.Envelope
		var event model.Event
		if err := json.Unmarshal(msg.Data, &env); err != nil {
			r.t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(env.Payload), &event); err != nil {
			r.t.Fatal(err)
		}
		if want := r.outboxIDs[i]; event.ID != want {
			r.t.Errorf("subscription %s got event %d, want %d", sub.Subject, event.ID, want)
		}
		info, err := r.js.StreamInfo(testnatsstream.NotificationsStream, &natsgo.StreamInfoRequest{SubjectsFilter: sub.Subject}, natsgo.Context(r.ctx))
		if err != nil {
			r.t.Fatal(err)
		}
		if count := info.State.Subjects[sub.Subject]; count != 1 {
			r.t.Errorf("stream has %d copies on %s, want one", count, sub.Subject)
		}
	}
}

func (r *workerAloneRig) seedSuggestion() {
	textversionstest.Commit(r.t, r.db, func(tx pgx.Tx) {
		textversionstest.InsertIssue(r.t, tx, 5, "Suggestion source")
		textversionstest.InsertIssue(r.t, tx, 6, "Suggested issue for the lower event")
		textversionstest.InsertIssue(r.t, tx, 7, "Issue for the higher event")
	})
	r.exec(`insert into write_suggestions
		(source_kind, source_issue_key, actor_kind, actor_id, role, rank, suggested_kind, suggested_id, suggested_issue_key, created_at)
		values ('issue', 'ACME-5', 'session', 'worker-alone', 'related', 0, 'issue', 'ACME-6', 'ACME-6', now() - interval '2 minutes')`)
}

func (r *workerAloneRig) openEventGap() {
	ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
	defer cancel()
	var err error
	r.lowTx, err = r.db.Pool.Begin(ctx)
	if err != nil {
		r.t.Fatalf("begin the lower event: %v", err)
	}
	rollback := func(tx pgx.Tx) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.t.Context()), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(ctx)
	}
	r.t.Cleanup(func() { rollback(r.lowTx) })
	appendEvent := func(tx pgx.Tx, issue string) int64 {
		event, err := events.NewBroker().Append(ctx, tx, model.PlanRecorded.New(
			model.Event{IssueKey: &issue}, model.Actor{Kind: "session", ID: "worker-alone"}, model.PlanRecordedEventPayload{}))
		if err != nil {
			r.t.Fatalf("append an event on %s: %v", issue, err)
		}
		return event.ID
	}
	r.low = appendEvent(r.lowTx, "ACME-6")
	higher, err := r.db.Pool.Begin(ctx)
	if err != nil {
		r.t.Fatalf("begin the higher event while the lower one is open: %v", err)
	}
	defer rollback(higher)
	r.high = appendEvent(higher, "ACME-7")
	if r.low >= r.high {
		r.t.Fatalf("expected ordered ids low < high; got %d, %d", r.low, r.high)
	}
	if _, err := higher.Exec(ctx, `insert into write_suggestions
		(source_kind, source_issue_key, actor_kind, actor_id, role, rank, suggested_kind, suggested_id, suggested_issue_key, created_at)
		select 'issue', 'ACME-7', 'session', 'sweep-witness', 'related', 0, 'issue', 'ACME-5', 'ACME-5', max(created_at)
		from events where id <= $1`, r.high); err != nil {
		r.t.Fatalf("write the held sweep's witness: %v", err)
	}
	if err := higher.Commit(ctx); err != nil {
		r.t.Fatalf("commit the higher event while the lower one is open: %v", err)
	}
}

const workerAloneCursorSQL = `select coalesce((select event_id from suggestion_outcome_cursor), 0),
	exists (select from write_suggestions where actor_id = 'sweep-witness' and swept)`

func (r *workerAloneRig) checkHeldCursors() {
	r.waitFor("the suggestion outcome sweep to pass while the lower event is still open", func() bool {
		var suggestions int64
		var suggestionsRan bool
		r.scan(workerAloneCursorSQL, nil, &suggestions, &suggestionsRan)
		if suggestions >= r.low {
			r.t.Fatalf("the suggestion cursor passed uncommitted event %d (later event %d is committed): suggestion=%d",
				r.low, r.high, suggestions)
		}
		return suggestionsRan
	})
	var higherVisible, lowerVisible bool
	var outcome string
	r.scan(`select exists (select from events where id = $1), exists (select from events where id = $2),
		(select outcome from write_suggestions where source_issue_key = 'ACME-5' and suggested_id = 'ACME-6')`,
		[]any{r.high, r.low}, &higherVisible, &lowerVisible, &outcome)
	if !higherVisible || lowerVisible || outcome != "ignored" {
		r.t.Fatalf("before the lower commit: higher event %d visible=%t, lower event %d visible=%t, suggestion=%q; want true, false, ignored",
			r.high, higherVisible, r.low, lowerVisible, outcome)
	}
}

func (r *workerAloneRig) checkSuggestion() {
	r.waitSQL(`select event_id >= $1 from suggestion_outcome_cursor`, r.high)
	r.waitSQL(`select exists (select from write_suggestions where source_issue_key = 'ACME-5' and suggested_id = 'ACME-6'
		and outcome = 'acted_on' and outcome_detail = 'the suggested issue was updated directly')`)
}

const workerAloneBuild = "a10ea10ea10ea10ea10ea10ea10ea10ea10ea10e"

func (r *workerAloneRig) seedGitHubReads() {
	dispatchgithubtest.SeedFailedRead(r.t, r.db.Pool, githubreads.ArchitectureImport, time.Minute, "the worker-alone stored failure")
}

func (r *workerAloneRig) checkGitHubReads() {
	r.waitFor("/healthz to name the failed GitHub read already in the database", func() bool {
		answer := r.p.readHealthz(r.t, r.ctx)
		read := answer.reads["architecture_import"]
		return answer.status == http.StatusOK && read.State == "failed" &&
			read.Cause != nil && *read.Cause == githubreads.PublicCause("the worker-alone stored failure")
	})
}

func (r *workerAloneRig) seedRedelivery() {
	attempt := r.webhook.Record(githubtest.Attempt{GUID: "worker-alone-redelivery", Event: "push", Payload: []byte(`{}`)},
		"", 7, http.StatusServiceUnavailable, time.Now().Add(-time.Minute))
	r.redelivery = attempt.ID
}

func (r *workerAloneRig) checkRedelivery() {
	r.waitFor("one request to redeliver the failed webhook", func() bool { return len(r.webhook.Requests()) > 0 })
	r.waitFor("the worker's completed redelivery pass", func() bool {
		return countLease(r.p, leaseRan, "webhook-redelivery") > 0
	})
	if got := r.webhook.Requests(); !slices.Equal(got, []int64{r.redelivery}) {
		r.t.Errorf("webhook redelivery requests = %v, want only %d", got, r.redelivery)
	}
}

func (r *workerAloneRig) seedCI() {
	seedCIReconcileHead(r.t, r.db)
}

func (r *workerAloneRig) checkCI() {
	r.waitFor("a CI reconcile pass with one unread head and two requests", func() bool {
		return slices.ContainsFunc(ciReconcilePasses(r.p), func(pass map[string]string) bool {
			return pass["heads_unread"] == "1" && pass["heads"] == "1" && pass["requests"] == "2" && pass["heads_failed"] == "0"
		})
	})
	r.waitSQL(`select exists (select from ci_reconcile_passes where instance = $1 and outcome = 'complete')`, r.instance)
	key := cirecord.Key(ciReconcileOwner, ciReconcileName, "7", ciReconcileHeadSHA)
	entry, err := r.ci.Get(key)
	if err != nil {
		r.t.Fatal(err)
	}
	var state cirecord.State
	if err := json.Unmarshal(entry.Value(), &state); err != nil {
		r.t.Fatal(err)
	}
	suite := false
	for _, s := range state.Suites {
		suite = suite || (s.ID == "21" && s.Conclusion == "success")
	}
	if state.Checks["build"].Conclusion != "success" || state.Checks["tester"].Conclusion != "success" || !suite {
		r.t.Errorf("CI state lacks the two checks and the successful suite: %s", entry.Value())
	}
}

var workerAloneMergeState = mergestate.PullRequest{Owner: "acme", Repo: "merge-state", Number: "7"}

const workerAloneMergeStateHead = "7777777777777777777777777777777777777777"

func workerAloneMergeStateAnswer(body []byte) (string, bool) {
	var request struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	p := workerAloneMergeState
	query, variables := mergestate.Query([]mergestate.PullRequest{p})
	if json.Unmarshal(body, &request) != nil || request.Query != query || !maps.Equal(request.Variables, variables) {
		return "", false
	}
	return fmt.Sprintf(`{"data":{"r0":{"p%s":{"number":%s,"state":"OPEN","headRefOid":%q,"baseRefName":"main","mergeable":%q}}}}`,
		p.Number, p.Number, workerAloneMergeStateHead, mergestate.Conflicting), true
}

type natsConnection struct {
	conn *natsgo.Conn
	js   natsgo.JetStreamContext
}

func (c natsConnection) Connection() *natsgo.Conn    { return c.conn }
func (c natsConnection) JS() natsgo.JetStreamContext { return c.js }

func (r *workerAloneRig) seedMergeState() {
	if err := mergestate.Open(r.ctx, natsConnection{r.conn, r.js}, 1); err != nil {
		r.t.Fatalf("make the merge-state bucket: %v", err)
	}
	bucket, err := r.js.KeyValue(envoybustest.MergeStateBucket)
	if err != nil {
		r.t.Fatalf("open the merge-state bucket: %v", err)
	}
	record, err := json.Marshal(mergestate.Record{PullRequest: workerAloneMergeState, Base: "main", Owed: true, OwedSeq: 1})
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := bucket.Create(mergestate.Key(workerAloneMergeState), record); err != nil {
		r.t.Fatalf("seed the merge-state record: %v", err)
	}
}

func (r *workerAloneRig) checkMergeState() {
	bucket, err := r.js.KeyValue(envoybustest.MergeStateBucket)
	if err != nil {
		r.t.Fatalf("open the merge-state bucket: %v", err)
	}
	var record mergestate.Record
	r.waitFor("the worker's read of the seeded merge-state record", func() bool {
		entry, err := bucket.Get(mergestate.Key(workerAloneMergeState))
		if err != nil {
			r.t.Fatalf("read the merge-state record: %v", err)
		}
		record = mergestate.Record{}
		if err := json.Unmarshal(entry.Value(), &record); err != nil {
			r.t.Fatalf("decode the merge-state record %s: %v", entry.Value(), err)
		}
		return !record.Owed && record.Claim == nil
	})
	first := record.First != nil && record.First.Head == workerAloneMergeStateHead && record.First.Base == "main"
	confirmed := record.Standing != nil && record.Standing.Head == workerAloneMergeStateHead && record.Standing.Base == "main"
	if !first && !confirmed {
		r.t.Errorf("merge-state record after the read = %+v, want a conflicting read of %s against main",
			record, workerAloneMergeStateHead)
	}
}

func (r *workerAloneRig) seedArchitecture() {
	r.exec(`insert into projects (key, name, default_assignee) values ('ALONEARCH', 'Worker architecture', 'alice')`)
	r.exec(`insert into architecture_sources (project_key, repo, branch, enabled, installation_id, created_by)
		values ('ALONEARCH', 'acme/arch', 'main', true, 77, ` + workerAloneActor + `)`)
}

func (r *workerAloneRig) checkArchitecture() {
	r.waitSQL(`select exists (select from architecture_sources where project_key = 'ALONEARCH' and last_commit = $1)
		and exists (select from components where project_key = 'ALONEARCH' and id = 'queue')
		and exists (select from events where project_key = 'ALONEARCH' and type = 'architecture.synced' and payload->>'commit' = $1)`,
		takeoverArchitecture)
}

func (r *workerAloneRig) checkRateReading() {
	reading := logLine("github_rate_reading")
	r.waitFor("the GitHub rate reading JSON line", func() bool { return r.p.loggedLine(reading) })
	lines := r.p.linesMatching(reading)
	for i, line := range lines {
		var got struct {
			ID            string `json:"installation_id"`
			Installations int    `json:"installations"`
			Error         string `json:"error"`
			BeforeReset   bool   `json:"before_reset"`
		}
		if err := json.Unmarshal([]byte(line.Raw), &got); err != nil || got.ID != "1" || got.Installations != 1 || got.Error != "" {
			r.t.Fatalf("GitHub rate reading %d = %s (%v), want one successful installation reading", i, line.Raw, err)
		}
		if got.BeforeReset != (i > 0) {
			r.t.Fatalf("GitHub rate reading %d has before_reset=%t, want the boot reading first and only pre-reset readings after it: %v", i, got.BeforeReset, rawLines(lines))
		}
	}
}

func (r *workerAloneRig) seedDeliverySettings() {
	seedDeliverySettings(r.t, r.db)
	addPopulationAuthor(r.t, r.db, mergedPullRequestAuthor)
}

func (r *workerAloneRig) checkDeliveryReconcile() {
	r.waitSQL(`select exists (select from delivery_settings where last_reconcile_at is not null and last_error is null)`)
	r.waitFor("the delivery reconcile pass to finish", func() bool { return countLease(r.p, leaseRan, "delivery-reconcile") > 0 })
	if lines := r.p.linesMatching(logLineStarting("dispatch delivery:").at("ERROR")); len(lines) != 0 {
		r.t.Errorf("worker logged delivery errors:\n%s", rawLines(lines))
	}
}

func (r *workerAloneRig) seedDeployFanOut() {
	var issue textversionstest.WrittenIssue
	textversionstest.Commit(r.t, r.db, func(tx pgx.Tx) {
		issue = textversionstest.InsertIssue(r.t, tx, 9, "Deploy fan-out", "A live production check.")
	})
	r.exec(`update issues set repo = 'acme/fan-out' where key = $1`, issue.Key)
	r.exec(`insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
		check_version, check_sha256, role, commit_sha, verdict, actor, check_subject, check_program)
		values ($1, $1, $2, 'live', 1, 'digest', 'tester', $3, 'pass', `+workerAloneActor+`, 'production', 'worker-alone')`,
		issue.Key, issue.Artifact, strings.Repeat("5", 40))
	if _, created, err := delivery.RecordDeploy(r.ctx, r.db.Pool, events.NewBroker(), model.Deploy{
		Repo: "acme/fan-out", Program: "worker-alone", Commit: strings.Repeat("5", 40),
		DeployedAt: time.Now().UTC(), Source: "route", RecordedBy: model.Actor{Kind: "user", ID: "alice"},
	}); err != nil || !created {
		r.t.Fatalf("seed the deploy whose live check needs an announcement: created %t, %v", created, err)
	}
}

func (r *workerAloneRig) publishDelivery() {
	publishMergedPullRequests(r.t, r.js, "worker-alone", 9, 1, 0)
}

func (r *workerAloneRig) checkHorizonObserver() {
	r.waitFor("/metrics to serve the lag of the event horizon", func() bool {
		return strings.Contains(scrapeMetrics(r.t, r.p), "\nenvoy_dispatch_horizon_lag_seconds ")
	})
}

func (r *workerAloneRig) checkDeliveryIntakes() {
	reading := testwait.ReadingContext(r.t)
	r.waitFor("the live delivery-intake hold and a fetch of pull request 9 by the worker", func() bool {
		return r.hasIntakeHold(reading, consumernames.DispatchDeliveryDurable) &&
			slices.ContainsFunc(r.pulls.handled()[9], func(h pullRequestHandling) bool { return h.process == "worker" })
	})
	r.waitSQL(`select exists (select from pull_request_heads where repo = 'acme/deploy' and number = 9 and state = 'merged')`)
	r.waitWebhookTime("pr", "head")
}

func (r *workerAloneRig) seedLegionIntake() {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /legion/v1/state", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"daemon":{"project":"ACME","schemaVersion":%d,"stateSeq":1,"stateId":%q,"stateRun":%q},
			"settings":{"dispatch_url":"http://dispatch.internal.example"},
			"issues":{"ACME-1":{"key":"ACME-1","phase":"planning","tree":"ACME-1","status":"doing","slot":{"index":0}}}}`,
			takeoverStateSchema, takeoverStateID, takeoverStateRun)
	})
	server := httptest.NewServer(mux)
	r.t.Cleanup(server.Close)
	r.exec(`insert into legion_settings (project, state_url, created_by) values ('ACME', $1, `+workerAloneActor+`)`, server.URL)
}

func (r *workerAloneRig) publishLegion() {
	r.waitSQL(`select exists (select from legion_reads where project = 'ACME' and ok)`)
	publishEnvelope(r.t, r.js, "agent", contracts.LegionStateSubject("acme"), "alone-state", fmt.Sprintf(
		`{"project":"ACME","run":%q,"stateId":%q,"firstSeq":2,"seq":2,"at":%q,"events":[
			{"seq":2,"kind":"change","issue":"ACME-1","changes":[{"field":"phase","old":"planning","new":"implementing"}]}]}`,
		takeoverStateRun, takeoverStateID, time.Now().UTC().Format(time.RFC3339Nano)))
}

func (r *workerAloneRig) checkLegionIntake() {
	reading := testwait.ReadingContext(r.t)
	r.waitFor("the Legion state intake hold", func() bool { return r.hasIntakeHold(reading, envoybustest.DispatchLegionStateDurable) })
	r.waitSQL(`select exists (select from legion_reads where project = 'ACME' and ok)
		and exists (select from legion_observations where project = 'ACME' and issue_key = 'ACME-1'
			and field = 'phase' and value = '"implementing"')`)
}

func (r *workerAloneRig) hasIntakeHold(reading context.Context, name string) bool {
	r.t.Helper()
	binding := readDurableBinding(reading, &dispatchPair{database: r.db, natsServer: r.natsServer}, r.js, name)
	if binding.err != nil {
		r.t.Fatal(binding.err)
	}
	return binding.bound() && len(deliveryOutcomeFor(r.p, name).bound) != 0
}
