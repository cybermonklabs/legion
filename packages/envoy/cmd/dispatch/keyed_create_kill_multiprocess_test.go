//go:build multiprocess && testhooks

package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	createKillQuote    = "A committed comment keeps its own identity."
	createKillBody     = `{"body":"The create whose answer can be lost.","anchor":{"artifact":"spec","quote":"A committed comment keeps its own identity."}}`
	createKillMarker   = "The create whose answer can be lost."
	createPrefixBody   = `{"body":"An acknowledged create before the kill."}`
	createPrefixMarker = "An acknowledged create before the kill."
)

func TestACommittedCreateSurvivesAProcessKillBeforeItsAnswer(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	run := newCreateKillRun(t)
	const prefixKey, killedKey = "create-acknowledged-prefix", "create-killed-after-commit"
	prefix := run.pair.a.send(t, http.MethodPost, run.path, createPrefixBody, asKeyed(dispatchTestLogin, prefixKey))
	prefixACK := recordCreateACK(t, "prefix", createPrefixBody, prefix)
	run.requirePopulation(t, createPrefixMarker, 1)

	held := run.park(t, asKeyed(dispatchTestLogin, killedKey))
	committed := run.requirePopulation(t, createKillMarker, 1)[0]
	run.requireUnansweredKey(t, killedKey, committed.ID)
	held.requireNoAnswer(t, "at the independently observed commit")
	before := run.events(t)
	live := run.pair.a.send(t, http.MethodPost, run.path, createKillBody, asKeyed(dispatchTestLogin, killedKey))
	requireCreateInFlight(t, "while the original process is alive and parked", live)
	run.pair.a.awaitLiveWriteParked(t, run.artifactID, docs.PauseAfterCommit)
	run.requireUnansweredKey(t, killedKey, committed.ID)
	held.requireNoAnswer(t, "after the live same-key refusal and immediately before the kill")
	run.requireEventsUnchanged(t, before)

	run.kill(t, held, committed.ID)
	replacement := startReplacement(t, run.pair)
	run.requirePopulation(t, createKillMarker, 1)
	repeat := func() httpAnswer {
		return replacement.send(t, http.MethodPost, run.path, createKillBody, asKeyed(dispatchTestLogin, killedKey))
	}
	refusals := []httpAnswer{live}
	if left := run.leaseLeft(t, killedKey); left > leaseMargin {
		refusals = append(refusals, repeat())
		requireCreateInFlight(t, "after restart inside the dead holder's lease", refusals[1])
		run.requireUnansweredKey(t, killedKey, committed.ID)
		setKeyLeaseAge(t, run.pair.database, killedKey, contracts.IdempotencyLease-leaseMargin)
		requireCreateInFlight(t, "before the dead holder's lease ends", repeat())
	} else {
		t.Logf("the restart left %v of the dead holder's lease, so no repeat was sent inside it", left)
	}
	if run.leaseLeft(t, killedKey) >= 0 {
		setKeyLeaseAge(t, run.pair.database, killedKey, contracts.IdempotencyLease+time.Second)
	}
	recovered := repeat()
	recoveryACK := recordCreateACK(t, "post-lease recovery, not the killed request", createKillBody, recovered)
	if recoveryACK.ID != committed.ID || recovered.header.Get(contracts.IdempotencyReplayedHeader) != "?1" {
		t.Fatalf("post-lease recovery = %v, id %s replayed %q; want the committed comment %s replayed", recovered,
			recoveryACK.ID, recovered.header.Get(contracts.IdempotencyReplayedHeader), committed.ID)
	}
	prefixReplay := replacement.send(t, http.MethodPost, run.path, createPrefixBody, asKeyed(dispatchTestLogin, prefixKey))
	prefixAgain := recordCreateACK(t, "prefix replay", createPrefixBody, prefixReplay)
	if prefixAgain.ID != prefixACK.ID || prefixReplay.header.Get(contracts.IdempotencyReplayedHeader) != "?1" ||
		!reflect.DeepEqual(prefixAgain.Comment, prefixACK.Comment) {
		t.Fatalf("prefix replay = %v, comment %+v; want the first acknowledged comment %+v replayed", prefixReplay,
			prefixAgain.Comment, prefixACK.Comment)
	}
	run.requirePopulation(t, createPrefixMarker, 1)
	run.requirePopulation(t, createKillMarker, 1)
	run.requireDocument(t, []createProofComment{committed})
	run.requireEventsUnchanged(t, before)
	t.Logf("refusals_not_ACKs=%v; killed_request_ACK=false; recovery_ACK_is_separate=true", refusals)
	run.reconcile(t, "keyed-crash", []createProofACK{prefixACK, recoveryACK, prefixAgain}, []string{committed.ID}, 0, 0)
}

func TestUnkeyedCreateControlStoresBothCreations(t *testing.T) {
	for _, scenario := range []struct {
		name string
		kill bool
	}{
		{name: "no-fault"},
		{name: "postcommit-kill", kill: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			dispatchSlots.reserve(t, 2)
			run := newCreateKillRun(t)
			process := run.pair.a
			var acknowledgements []createProofACK
			var unacknowledged []string
			var first createProofComment
			if scenario.kill {
				held := run.park(t, asUser(dispatchTestLogin))
				first = run.requirePopulation(t, createKillMarker, 1)[0]
				held.requireNoAnswer(t, "at the unkeyed independently observed commit")
				run.requireNoRequestKeys(t)
				run.kill(t, held, first.ID)
				unacknowledged = append(unacknowledged, first.ID)
				process = startReplacement(t, run.pair)
				run.requirePopulation(t, createKillMarker, 1)
			} else {
				answer := process.send(t, http.MethodPost, run.path, createKillBody, asUser(dispatchTestLogin))
				ack := recordCreateACK(t, "first unkeyed create", createKillBody, answer)
				acknowledgements = append(acknowledgements, ack)
				first = run.requirePopulation(t, createKillMarker, 1)[0]
				if first.ID != ack.ID {
					t.Fatalf("independently stored first comment %s differs from ACK %s", first.ID, ack.ID)
				}
			}
			beforeRetry := run.documentHead(t)
			answer := process.send(t, http.MethodPost, run.path, createKillBody, asUser(dispatchTestLogin))
			ack := recordCreateACK(t, "second unkeyed call", createKillBody, answer)
			acknowledgements = append(acknowledgements, ack)
			if ack.ID == first.ID || answer.header.Get(contracts.IdempotencyReplayedHeader) != "" {
				t.Fatalf("second unkeyed call = %v, id %s replayed %q; want a fresh comment distinct from %s", answer,
					ack.ID, answer.header.Get(contracts.IdempotencyReplayedHeader), first.ID)
			}
			comments := run.requirePopulation(t, createKillMarker, 2)
			if head := run.documentHead(t); head <= beforeRetry {
				t.Fatalf("second unkeyed create left document head at %d, previously %d; want another document write", head, beforeRetry)
			}
			run.requireDocument(t, comments)
			run.requireNoRequestKeys(t)
			wantDoubled := 0
			if scenario.kill {
				wantDoubled = 1
			}
			run.reconcile(t, "unkeyed-"+scenario.name, acknowledgements, unacknowledged, 1, wantDoubled)
		})
	}
}

type createKillRun struct {
	pair        *dispatchPair
	observer    *pgx.Conn
	issue       string
	artifactID  string
	path        string
	initialHead int64
	consumer    *natsgo.Subscription
	subject     string
}

func newCreateKillRun(t *testing.T) *createKillRun {
	t.Helper()
	pair := startPair(t, nil)
	project := uniqueProjectKey(t, "CKP")
	pair.a.createProject(t, project, "Committed create process proof")
	issue, artifactID := pair.a.createIssueIn(t, project, "A create committed before its answer", createKillQuote)
	pair.openSyncedEditor(t, pair.a, dispatchTestLogin, artifactID, createKillQuote+"\n")
	observer, err := pgx.Connect(t.Context(), pair.databaseURL(t))
	if err != nil {
		t.Fatalf("connect the independent commit observer: %v", err)
	}
	t.Cleanup(func() { _ = observer.Close(context.Background()) })
	_, js := streamCheckBus(t, pair.nats)
	subject := contracts.DispatchIssueSubject(project, issue, "comment.created")
	const durable = "create-kill-proof"
	if _, err := js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: durable, FilterSubject: subject, AckPolicy: natsgo.AckExplicitPolicy,
	}); err != nil {
		t.Fatalf("create the comment event consumer: %v", err)
	}
	consumer, err := js.PullSubscribe(subject, durable, natsgo.Bind(bus.Stream, durable))
	if err != nil {
		t.Fatalf("bind the comment event consumer: %v", err)
	}
	t.Cleanup(func() { _ = consumer.Unsubscribe() })
	run := &createKillRun{pair: pair, observer: observer, issue: issue, artifactID: artifactID,
		path: "/api/v1/issues/" + issue + "/comments", consumer: consumer, subject: subject}
	run.initialHead = run.documentHead(t)
	return run
}

type createProofComment struct {
	ID     string        `json:"id"`
	Body   string        `json:"body"`
	Anchor *model.Anchor `json:"anchor"`
}

func (comment createProofComment) String() string {
	if comment.Anchor == nil {
		return fmt.Sprintf("%s body=%q unanchored", comment.ID, comment.Body)
	}
	return fmt.Sprintf("%s body=%q anchor=%+v", comment.ID, comment.Body, *comment.Anchor)
}

type createProofACK struct {
	Phase         string
	ID            string
	RequestDigest string
	AnswerDigest  string
	Comment       createProofComment
}

func recordCreateACK(t *testing.T, phase, body string, answer httpAnswer) createProofACK {
	t.Helper()
	if answer.status != http.StatusCreated {
		t.Fatalf("%s = %v; only a successful 201 is a create ACK", phase, answer)
	}
	var comment createProofComment
	if err := json.Unmarshal(answer.body, &comment); err != nil || comment.ID == "" {
		t.Fatalf("%s has no creation identity: %v: %s", phase, err, answer.body)
	}
	ack := createProofACK{Phase: phase, ID: comment.ID, RequestDigest: fmt.Sprintf("%x", sha256.Sum256([]byte(body))),
		AnswerDigest: fmt.Sprintf("%x", sha256.Sum256(answer.body)), Comment: comment}
	t.Logf("client_ACK phase=%q id=%s request_sha256=%s answer_sha256=%s replayed=%q", phase, ack.ID,
		ack.RequestDigest, ack.AnswerDigest, answer.header.Get(contracts.IdempotencyReplayedHeader))
	return ack
}

type createProofCall struct {
	firstByte atomic.Bool
	done      chan createProofResult
}

type createProofResult struct {
	answer httpAnswer
	err    error
}

func (run *createKillRun) park(t *testing.T, header http.Header) *createProofCall {
	t.Helper()
	run.pair.a.armLiveWritePause(t, run.artifactID, docs.PauseAfterCommit)
	call := &createProofCall{done: make(chan createProofResult, 1)}
	trace := &httptrace.ClientTrace{GotFirstResponseByte: func() { call.firstByte.Store(true) }}
	ctx := httptrace.WithClientTrace(t.Context(), trace)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, run.pair.a.url(run.path), strings.NewReader(createKillBody))
	if err != nil {
		t.Fatalf("build the traced create request: %v", err)
	}
	request.Header = header.Clone()
	request.Header.Set("Content-Type", "application/json")
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableKeepAlives = true
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport}
	go func() {
		response, err := client.Do(request)
		if err != nil {
			call.done <- createProofResult{err: err}
			return
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		call.done <- createProofResult{answer: httpAnswer{status: response.StatusCode, header: response.Header, body: body}, err: err}
	}()
	run.pair.a.awaitLiveWriteParked(t, run.artifactID, docs.PauseAfterCommit)
	call.requireNoAnswer(t, "at PauseAfterCommit")
	return call
}

func (call *createProofCall) requireNoAnswer(t *testing.T, when string) {
	t.Helper()
	if call.firstByte.Load() {
		t.Fatalf("the held create received its first response byte %s", when)
	}
	select {
	case result := <-call.done:
		t.Fatalf("the held create finished %s: %v, %v", when, result.answer, result.err)
	default:
	}
	t.Logf("original_client first_response_byte=false answer=false %s", when)
}

func (run *createKillRun) kill(t *testing.T, call *createProofCall, committedID string) {
	t.Helper()
	run.pair.a.awaitLiveWriteParked(t, run.artifactID, docs.PauseAfterCommit)
	call.requireNoAnswer(t, "immediately before Process.Kill")
	if err := run.pair.a.Cmd.Process.Kill(); err != nil {
		t.Fatalf("kill the serving process after comment %s committed: %v", committedID, err)
	}
	testwait.Receive(t, "the actual serving process exit", run.pair.a.Exited)
	result := testwait.Receive(t, "the killed create client's failure", call.done)
	if result.err == nil || result.answer.status != 0 || call.firstByte.Load() {
		t.Fatalf("killed create %s returned %v, %v, first byte %t; want failure without any response", committedID,
			result.answer, result.err, call.firstByte.Load())
	}
	t.Logf("killed_request id=%s ACK=false first_response_byte=false process_exited=true client_error=%v", committedID, result.err)
}

func requireCreateInFlight(t *testing.T, when string, answer httpAnswer) {
	t.Helper()
	if answer.status != http.StatusConflict || answer.code() != contracts.IdempotencyKeyInFlight ||
		answer.header.Get("Retry-After") != "1" || answer.header.Get(contracts.IdempotencyReplayedHeader) != "" {
		t.Fatalf("repeat %s = %v, retry-after %q replayed %q; want 409 KEY_IN_FLIGHT, Retry-After: 1, not an ACK",
			when, answer, answer.header.Get("Retry-After"), answer.header.Get(contracts.IdempotencyReplayedHeader))
	}
	t.Logf("refusal_not_ACK when=%q answer=%v", when, answer)
}

func (run *createKillRun) leaseLeft(t *testing.T, key string) time.Duration {
	t.Helper()
	var seconds float64
	if err := run.observer.QueryRow(t.Context(), `
		select extract(epoch from leased_at - now()) from request_keys where login = $1 and idempotency_key = $2`,
		dispatchTestLogin, key).Scan(&seconds); err != nil {
		t.Fatalf("read the lease of key %s: %v", key, err)
	}
	return contracts.IdempotencyLease + time.Duration(seconds*float64(time.Second))
}

func (run *createKillRun) requireUnansweredKey(t *testing.T, key, commentID string) {
	t.Helper()
	var committedAt time.Time
	var unanswered, leased bool
	var recoveryID, digest string
	if err := run.observer.QueryRow(t.Context(), `
		select committed_at, status is null and headers is null and response is null,
			leased_at is not null, recovery->>'comment_id', request_digest
		from request_keys where login = $1 and idempotency_key = $2
	`, dispatchTestLogin, key).Scan(&committedAt, &unanswered, &leased, &recoveryID, &digest); err != nil {
		t.Fatalf("independently read the committed unanswered key %s: %v", key, err)
	}
	if committedAt.IsZero() || !unanswered || !leased || recoveryID != commentID || digest == "" {
		t.Fatalf("key %s: commit %v unanswered %t leased %t recovery %s digest %q; want committed %s without any retained answer",
			key, committedAt, unanswered, leased, recoveryID, digest, commentID)
	}
	t.Logf("independent_key key=%s committed_at=%s status=NULL headers=NULL response=NULL recovery_comment=%s request_digest=%s",
		key, committedAt.Format(time.RFC3339Nano), recoveryID, digest)
}

func (run *createKillRun) requireNoRequestKeys(t *testing.T) {
	t.Helper()
	var count int
	if err := run.observer.QueryRow(t.Context(), `select count(*) from request_keys where path = $1`, run.path).Scan(&count); err != nil {
		t.Fatalf("read the unkeyed control's request-key population: %v", err)
	}
	if count != 0 {
		t.Fatalf("unkeyed control stored %d request keys for %s, want none", count, run.path)
	}
}

func (run *createKillRun) comments(t *testing.T) []createProofComment {
	t.Helper()
	rows, err := run.observer.Query(t.Context(), `select id::text, body, anchor from comments where issue_key = $1 order by created_at, id`, run.issue)
	if err != nil {
		t.Fatalf("independently read created comments: %v", err)
	}
	defer rows.Close()
	var comments []createProofComment
	for rows.Next() {
		var comment createProofComment
		if err := rows.Scan(&comment.ID, &comment.Body, &comment.Anchor); err != nil {
			t.Fatalf("read a created comment: %v", err)
		}
		comments = append(comments, comment)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return comments
}

func (run *createKillRun) requirePopulation(t *testing.T, body string, want int) []createProofComment {
	t.Helper()
	var selected []createProofComment
	for _, comment := range run.comments(t) {
		if comment.Body == body {
			selected = append(selected, comment)
		}
	}
	if len(selected) != want {
		t.Fatalf("independent comments with body %q = %+v, want %d", body, selected, want)
	}
	if body == createKillMarker {
		run.requireDocument(t, selected)
	}
	t.Logf("independent_creations body=%q rows=%+v", body, selected)
	return selected
}

func (run *createKillRun) documentHead(t *testing.T) int64 {
	t.Helper()
	var head int64
	if err := run.observer.QueryRow(t.Context(), `select coalesce(max(version), 0) from doc_updates where artifact_id = $1`, run.artifactID).Scan(&head); err != nil {
		t.Fatalf("independently read the document head: %v", err)
	}
	return head
}

func (run *createKillRun) requireDocument(t *testing.T, comments []createProofComment) {
	t.Helper()
	rows, err := run.observer.Query(t.Context(), `select version, update from doc_updates where artifact_id = $1 order by version`, run.artifactID)
	if err != nil {
		t.Fatalf("independently read committed document updates: %v", err)
	}
	defer rows.Close()
	document := crdt.New()
	var versions []int64
	for rows.Next() {
		var version int64
		var update []byte
		if err := rows.Scan(&version, &update); err != nil {
			t.Fatal(err)
		}
		if err := crdt.ApplyUpdateV1(document, update, nil); err != nil {
			t.Fatalf("apply committed document update %d: %v", version, err)
		}
		versions = append(versions, version)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	tree, err := pmdoc.Read(document.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatalf("read the independently reconstructed document: %v", err)
	}
	if len(versions) == 0 || versions[len(versions)-1] <= run.initialHead {
		t.Fatalf("comment creation added no document update: versions %v, initial head %d", versions, run.initialHead)
	}
	for _, comment := range comments {
		if comment.Anchor == nil || comment.Anchor.ArtifactID != run.artifactID || comment.Anchor.MarkID != comment.ID ||
			comment.Anchor.Quote != createKillQuote || comment.Anchor.Version <= 0 {
			t.Fatalf("comment %s has anchor %+v; want its own mark on %s quoting %q", comment.ID, comment.Anchor, run.artifactID, createKillQuote)
		}
		if _, quote, found := pmdoc.FindMark(tree, "proofComment", comment.ID); !found || quote != createKillQuote {
			t.Fatalf("committed document mark for %s: quote %q found %t, want %q", comment.ID, quote, found, createKillQuote)
		}
		var versionID string
		if err := run.observer.QueryRow(t.Context(), `select id::text from artifact_versions where artifact_id = $1 and number = $2`,
			run.artifactID, comment.Anchor.Version).Scan(&versionID); err != nil {
			t.Fatalf("read comment %s's committed anchor version: %v", comment.ID, err)
		}
		t.Logf("document_effect comment=%s artifact=%s mark=%s anchor_version=%d version_id=%s updates=%v",
			comment.ID, run.artifactID, comment.Anchor.MarkID, comment.Anchor.Version, versionID, versions)
	}
}

type createProofEvent struct {
	ID       int64
	Seq      int
	Issue    string
	Artifact string
	Project  string
	Comment  createProofComment
}

func (run *createKillRun) events(t *testing.T) []createProofEvent {
	t.Helper()
	rows, err := run.observer.Query(t.Context(), `
		select id, seq, coalesce(issue_key, ''), coalesce(artifact_id::text, ''), coalesce(project_key, ''), payload
		from events where issue_key = $1 and type = 'comment.created' order by seq, id
	`, run.issue)
	if err != nil {
		t.Fatalf("independently read committed creation events: %v", err)
	}
	defer rows.Close()
	var events []createProofEvent
	for rows.Next() {
		var event createProofEvent
		if err := rows.Scan(&event.ID, &event.Seq, &event.Issue, &event.Artifact, &event.Project, &event.Comment); err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return events
}

func (run *createKillRun) requireEventsUnchanged(t *testing.T, before []createProofEvent) {
	t.Helper()
	if after := run.events(t); !reflect.DeepEqual(after, before) {
		t.Fatalf("refusal/recovery/replay changed committed creation events: before %+v, after %+v", before, after)
	}
}

func (run *createKillRun) reconcile(t *testing.T, scenario string, acks []createProofACK, killed []string, wantDuplicates, wantDoubled int) {
	t.Helper()
	if len(acks) == 0 {
		t.Fatal("a zero-ACK scenario supplies no passing evidence")
	}
	comments, events := run.comments(t), run.events(t)
	if len(events) == 0 {
		t.Fatal("a scenario without committed creation events supplies no passing evidence")
	}
	byID := make(map[string]createProofComment, len(comments))
	byBody := make(map[string]int)
	for _, comment := range comments {
		byID[comment.ID] = comment
		byBody[comment.Body]++
	}
	eventsByComment := make(map[string]int)
	for index, event := range events {
		if event.ID <= 0 || event.Seq <= 0 || event.Issue != run.issue || event.Artifact != "" || event.Project != "" ||
			(index > 0 && (event.Seq <= events[index-1].Seq || event.ID <= events[index-1].ID)) {
			t.Fatalf("invalid creation event identity/owner/order: %+v", events)
		}
		if stored, exists := byID[event.Comment.ID]; !exists || !reflect.DeepEqual(stored, event.Comment) {
			t.Fatalf("creation event %+v does not match an independently stored creation: %+v", event, comments)
		}
		eventsByComment[event.Comment.ID]++
		t.Logf("committed_event scenario=%s id=%d owner=issue:%s owner_seq=%d comment=%s", scenario, event.ID,
			event.Issue, event.Seq, event.Comment.ID)
	}
	consumed := run.requireConsumerEvents(t, scenario, events)
	lost, doubled := 0, 0
	acknowledgedIDs := make(map[string]bool, len(acks))
	for _, ack := range acks {
		stored, exists := byID[ack.ID]
		if acknowledgedIDs[ack.ID] {
			continue
		}
		acknowledgedIDs[ack.ID] = true
		if !exists || !reflect.DeepEqual(stored, ack.Comment) || eventsByComment[ack.ID] == 0 || consumed[ack.ID] == 0 {
			lost++
		}
		if eventsByComment[ack.ID] > 1 || consumed[ack.ID] > 1 {
			doubled++
		}
	}
	for _, id := range killed {
		stored, exists := byID[id]
		if !exists || acknowledgedIDs[id] {
			continue
		}
		for _, ack := range acks {
			if ack.ID != id && ack.Comment.Body == stored.Body {
				doubled++
				break
			}
		}
	}
	duplicates := 0
	for _, count := range byBody {
		duplicates += max(0, count-1)
	}
	t.Logf("scenario=%s acknowledged=%d successful_answers=%d lost=%d doubled=%d duplicate_creations=%d stored=%d eligible_events=%d killed_unacknowledged_attempt_ids=%v ACKs=%+v",
		scenario, len(acknowledgedIDs), len(acks), lost, doubled, duplicates, len(comments), len(events), killed, acks)
	if lost != 0 || doubled != wantDoubled || duplicates != wantDuplicates || len(comments) != len(events) {
		t.Fatalf("%s reconciliation: lost=%d doubled=%d (want %d) duplicate_creations=%d (want %d), creations=%d events=%d",
			scenario, lost, doubled, wantDoubled, duplicates, wantDuplicates, len(comments), len(events))
	}
	for _, comment := range comments {
		if eventsByComment[comment.ID] != 1 {
			t.Fatalf("creation %s has %d committed events, want exactly one", comment.ID, eventsByComment[comment.ID])
		}
	}
	for _, id := range killed {
		if _, exists := byID[id]; !exists {
			t.Fatalf("independently committed killed request %s was lost", id)
		}
	}
}

func (run *createKillRun) requireConsumerEvents(t *testing.T, scenario string, events []createProofEvent) map[string]int {
	t.Helper()
	consumed := make(map[string]int, len(events))
	testwait.Eventually(t, "every committed creation event to reach the durable consumer", func() bool {
		info, err := run.consumer.ConsumerInfo()
		if err != nil {
			t.Fatalf("read the comment consumer: %v", err)
		}
		return info.NumPending >= uint64(len(events))
	})
	info, err := run.consumer.ConsumerInfo()
	if err != nil || info.NumPending != uint64(len(events)) {
		t.Fatalf("consumer population = %+v, %v; want exactly %d eligible creation events", info, err, len(events))
	}
	messages, err := run.consumer.Fetch(len(events), natsgo.Context(testwait.Context(t)))
	if err != nil || len(messages) != len(events) {
		t.Fatalf("consume creation events: got %d, want %d: %v", len(messages), len(events), err)
	}
	var previousStreamSeq uint64
	for index, message := range messages {
		var envelope contracts.Envelope
		if err := json.Unmarshal(message.Data, &envelope); err != nil {
			t.Fatalf("decode consumed creation envelope: %v", err)
		}
		var carried struct {
			ID       int64              `json:"id"`
			Issue    *string            `json:"issue_key"`
			Artifact *string            `json:"artifact_id"`
			Seq      int                `json:"seq"`
			Type     string             `json:"type"`
			Comment  createProofComment `json:"payload"`
		}
		if err := json.Unmarshal([]byte(envelope.Payload), &carried); err != nil {
			t.Fatalf("decode consumed creation event: %v", err)
		}
		meta, err := message.Metadata()
		want := events[index]
		if err != nil {
			t.Fatalf("read consumed event metadata: %v", err)
		}
		if message.Subject != run.subject || envelope.Topic != run.subject || envelope.Source != "dispatch" ||
			envelope.EventID != fmt.Sprintf("dispatch-%d", want.ID) || envelope.SourceEventID != fmt.Sprint(want.ID) ||
			carried.ID != want.ID || carried.Issue == nil || *carried.Issue != want.Issue || carried.Artifact != nil ||
			carried.Seq != want.Seq || carried.Type != "comment.created" || !reflect.DeepEqual(carried.Comment, want.Comment) ||
			meta.NumDelivered != 1 || meta.Sequence.Stream <= previousStreamSeq {
			t.Fatalf("consumed event %d = %+v, envelope %+v, metadata %+v; want %+v on %s in owner order", index,
				carried, envelope, meta, want, run.subject)
		}
		previousStreamSeq = meta.Sequence.Stream
		consumed[want.Comment.ID]++
		if err := message.AckSync(natsgo.Context(testwait.Context(t))); err != nil {
			t.Fatalf("acknowledge consumed creation event %d: %v", want.ID, err)
		}
		t.Logf("consumer_event scenario=%s subject=%s event=%d comment=%s owner=issue:%s owner_seq=%d stream_seq=%d deliveries=%d",
			scenario, message.Subject, want.ID, want.Comment.ID, want.Issue, want.Seq, meta.Sequence.Stream, meta.NumDelivered)
	}
	info, err = run.consumer.ConsumerInfo()
	if err != nil || info.NumPending != 0 || info.NumAckPending != 0 {
		t.Fatalf("consumer after reconciliation = %+v, %v; want no missing or unacknowledged creation events", info, err)
	}
	return consumed
}
