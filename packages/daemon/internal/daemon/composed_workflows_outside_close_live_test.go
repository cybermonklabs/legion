//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // The composed driver owns the NATS server and evidence directory.
func TestComposedOutsideGrantDeliversVerifiedClose(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" {
		t.Skip("the composed driver supplies the real services")
	}
	composedOutsideGrantDeliversVerifiedClose(t)
}

//nolint:paralleltest // The composed driver owns the NATS server and evidence directory.
func TestComposedExternallyDeliveredChildClosesWithoutWork(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" {
		t.Skip("the composed driver supplies the real services")
	}
	composedExternallyDeliveredChildClosesWithoutWork(t)
}

func composedExternallyDeliveredChildClosesWithoutWork(t *testing.T) {
	t.Helper()
	f := newComposedOutside(t, "unplanned-child-close")
	f.sourceApp(f.home, f.other)
	queues := make(chan *taskIssueQueue, 1)
	tune := f.home.tune
	f.home.tune = func(o *overrides) {
		if tune != nil {
			tune(o)
		}
		o.taskQueueReady = func(queue *taskIssueQueue) { queues <- queue }
	}
	f.home.boot()
	queue := testwait.Receive(t, "the owning daemon's task issue queue", queues)
	owner := f.team(f.home, "Architect of the held child")
	architect, architectSession := f.architectClient(owner)
	f.home.setStatus(owner.issue, "backlog")
	requireHeldParent := func() {
		t.Helper()
		settled(t, f.home.d, "the parent to stay in Backlog with its original architect", func(state api.State) bool {
			parent, ok := state.Issues[owner.issue]
			return ok && parent.Status == "backlog" && parent.Architect != nil && parent.Architect.Session == architectSession
		})
	}
	requireHeldParent()
	child := f.issue(f.home, "Child whose change came from another issue", "backlog", owner.issue)
	outside := f.issue(f.other, "Issue that delivered the change", "backlog", "")
	assertNoWork := func(label string) {
		t.Helper()
		view := f.workflow(label, child.Key)
		if view.Plan != nil || len(view.Tasks) != 0 || len(view.Attempts) != 0 {
			t.Fatalf("%s: the child acquired a plan, task or attempt: %+v", label, view)
		}
		for _, call := range f.home.rt.Calls() {
			if key, ok := call.Spec.Claim.IssueKey(); ok && key == child.Key && (call.Method == "Spawn" || call.Method == "Resume") {
				t.Fatalf("%s: closing the child started a worker: %s", label, call.Spec.Claim)
			}
		}
	}
	assertNoWork("unplanned-child-before-delivery")
	requireOpen := func(label, rule string) composedCloseState {
		t.Helper()
		current := f.readClose(label, child.Key)
		if current.State != "open" || current.Disposition != nil ||
			(rule != "" && !slices.ContainsFunc(current.Blockers, func(b composedCloseBlocker) bool { return b.Rule == rule })) {
			t.Fatalf("%s: expected the child to stay open (%s), got %+v", label, rule, current)
		}
		assertNoWork(label + "-work")
		return current
	}
	requireOpen("before-any-attribution", "CLOSE_DELIVERY_MISSING")
	listener := f.deliveryListener()
	pull := f.openDeliveryPull(listener, outside.Key, claim.IssueBranch(outside.Key), "main")
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the outside issue to hold the original pull", func() bool {
		return slices.ContainsFunc(f.workflow("outside-owns-open-pull", outside.Key).PullRequests, func(known composedOutsidePull) bool {
			return known.Repository == composedSourceRepo && known.Number == pull.number && known.Head == pull.head
		})
	})
	requireOpen("pull-attributed-only-to-the-other-issue", "CLOSE_DELIVERY_MISSING")
	link := fmt.Sprintf("https://github.com/%s/pull/%d", composedSourceRepo, pull.number)
	openMark := f.proxy.count()
	f.home.patch(child.Key, asPerson, map[string]any{"external_links": []map[string]string{{"url": link}}})
	closePath := "/api/v2/issues/" + child.Key + "/close"
	reconcile := func(label string, basis composedCloseState) {
		t.Helper()
		if basis.Revision == nil {
			t.Fatalf("%s has no issue revision to reconcile", label)
		}
		done := make(chan error, 1)
		testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "queue a read after "+label, func() bool {
			return queue.offer(t.Context(), intake.IssueHint{Issue: child.Key, Revision: *basis.Revision, Reload: true}, func(err error) { done <- err })
		})
		if err := testwait.Receive(t, "the owning daemon to finish reconciling "+label, done); err != nil {
			t.Fatalf("reconcile %s at revision %d: %v", label, *basis.Revision, err)
		}
	}
	closeWrites := func(label string, want int) []byte {
		t.Helper()
		var queued bool
		if err := f.home.pool.QueryRow(t.Context(), `select exists (
			select from outbox where issue = $1 and kind = 'dispatch_status' and payload->>'status' = 'done')`, child.Key).Scan(&queued); err != nil || queued {
			t.Fatalf("%s: a Done write may still be queued: present=%t (%v)", label, queued, err)
		}
		var writes int
		var original []byte
		for _, hit := range f.proxy.since(t, 0) {
			if hit.Fixture {
				continue
			}
			path, _, _ := strings.Cut(hit.Route, "?")
			if hit.Method == http.MethodPatch && hit.IssueStatus == "done" &&
				(path == "/api/v2/issues/"+child.Key || path == "/api/v1/issues/"+child.Key) {
				t.Fatalf("%s: the daemon attempted an ordinary Done (HTTP %d)", label, hit.Status)
			}
			if hit.Method == http.MethodPost && path == closePath {
				if hit.Scheme != "DPoP" || hit.Status != http.StatusOK || len(hit.CloseReply) == 0 {
					t.Fatalf("%s: the daemon submitted an unexpected Close (%s, HTTP %d)", label, hit.Scheme, hit.Status)
				}
				writes++
				original = hit.CloseReply
			}
		}
		if writes != want {
			t.Fatalf("%s: the daemon submitted %d Close requests, want %d", label, writes, want)
		}
		return original
	}
	requireRefused := func(label string, state composedCloseState, code string) {
		t.Helper()
		refused := f.closeRequest(label, owner, state, uuid.NewString(), http.StatusConflict)
		if refused.Outcome != "refused" || refused.Code == nil || *refused.Code != code {
			t.Fatalf("%s: signed Close got %+v, want %s", label, refused, code)
		}
	}
	requireDaemonRefusal := func(label string, mark int, basis composedCloseState, rule string) {
		t.Helper()
		testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the owning daemon to read "+label, func() bool {
			read := f.proxy.completedCloseRead(mark, child.Key, *basis.Revision)
			return read != nil && !read.HeldChildReady && slices.ContainsFunc(read.Blockers, func(b dispatch.CloseBlocker) bool {
				return b.Rule == rule
			})
		})
		reconcile(label, basis)
		closeWrites(label, 0)
	}
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "an open pull from another issue to be attributed to the child", func() bool {
		state := f.readClose("open-attributed-pull", child.Key)
		return state.State == "open" && slices.ContainsFunc(state.Blockers, func(b composedCloseBlocker) bool { return b.Rule == "CLOSE_PULL_REQUEST_OPEN" })
	})
	openPull := requireOpen("attributed-pull-still-open", "CLOSE_PULL_REQUEST_OPEN")
	requireDaemonRefusal("the open pull", openMark, openPull, "CLOSE_PULL_REQUEST_OPEN")
	requireRefused("open-pull-refused", openPull, "CLOSE_PULL_REQUEST_OPEN")

	const first, second = "delivery-proof", "deployment-proof"
	verification := f.home.uploadDocument(child.Key, "verification.md",
		":::check{#"+first+" when=\"after_merge\"}\nVerify the delivered change.\n:::\n\n"+
			":::check{#"+second+" when=\"after_merge\"}\nVerify the deployment for that change.\n:::\n")
	f.home.approve(verification)
	pull.issue = child.Key
	landed := f.landDeliveryPull(listener, "external-child-protected-merge", pull, true)
	before := requireOpen("protected-merge-without-required-results", "CLOSE_CHECK_PENDING")
	readProof := func(label string) dispatch.CloseState {
		t.Helper()
		body := f.callWith(f.clients[f.home], label, http.MethodGet, "/api/v2/issues/"+child.Key+"/close?verification=all", nil, http.StatusOK)
		var state dispatch.CloseState
		if err := json.Unmarshal(body, &state); err != nil || state.Issue != child.Key {
			t.Fatalf("%s read the wrong Close proof: %s (%v)", label, body, err)
		}
		return state
	}
	proved := readProof("signed-child-delivery")
	if proved.Verification == nil || len(proved.Verification.Deliveries) != 1 ||
		proved.Verification.Deliveries[0].PullRequest != pull.number || proved.Verification.Deliveries[0].MergeCommit != landed.Merge {
		t.Fatalf("the signed pull was not a delivery of the child: %+v", proved.Verification)
	}
	pool, err := pgxpool.New(t.Context(), f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	setFinalizationProof := func(protected bool) {
		t.Helper()
		tag, err := pool.Exec(t.Context(), `update events set payload = jsonb_set(payload, '{protected}', to_jsonb($3::boolean))
			where issue_key = $1 and id::text = $2 and type = 'pull_request.finalized'`, child.Key, landed.Evidence, protected)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("change exactly the observed protected outcome %s: %s (%v)", landed.Evidence, tag, err)
		}
	}
	postResult := func(check, commit string) {
		t.Helper()
		status, body := dispatchAnswerAs(t, f.board.base, http.MethodPost, "/api/v1/issues/"+child.Key+"/results", map[string]any{
			"check": check, "verdict": "pass", "commit": commit,
			"observed": "Verified the recorded change.", "negative_control": "Remove the delivered change and the check fails.",
		}, asPerson)
		if status != http.StatusCreated || !json.Valid(body) {
			t.Fatalf("record %s for the child: HTTP %d %s", check, status, body)
		}
		composedCapture(t, f.name+"-"+check+"-"+commit+".json", json.RawMessage(body))
	}
	postResult(first, landed.Merge)
	wrongHeadMark := f.proxy.count()
	postResult(second, pull.head)
	ready := requireOpen("second-result-at-the-wrong-revision", "CLOSE_CHECK_PENDING")
	pending := readProof("wrong-head-check-basis")
	if !slices.ContainsFunc(pending.Blockers, func(blocker dispatch.CloseBlocker) bool {
		return blocker.Rule == "CLOSE_CHECK_PENDING" && len(blocker.Checks) == 1 &&
			blocker.Checks[0].Check == second && blocker.Checks[0].MergeCommit == landed.Merge &&
			blocker.Checks[0].PullRequest == pull.number
	}) {
		t.Fatalf("only %s must be pending at the exact protected delivery, got %+v", second, pending.Blockers)
	}
	requireDaemonRefusal("the wrong-head result", wrongHeadMark, ready, "CLOSE_CHECK_PENDING")
	requireRefused("wrong-revision-result-refused", ready, "CLOSE_CHECK_PENDING")
	requestBody := func() map[string]any {
		return map[string]any{"request_id": uuid.NewString(), "expected_revision": *ready.Revision}
	}

	requireForbidden := func(body []byte) {
		t.Helper()
		var reply struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(body, &reply); err != nil || reply.Code != "CLOSE_CALLER_FORBIDDEN" {
			t.Fatalf("a non-owner session was refused for the wrong reason: %s (%v)", body, err)
		}
	}
	requireForbidden(f.callWith(f.clients[f.other], "different-project-cannot-close", http.MethodPost, closePath, requestBody(), http.StatusForbidden))
	requireForbidden(f.callWith(architect, "architect-session-cannot-close", http.MethodPost, closePath, requestBody(), http.StatusForbidden))
	personSession := "held-close-person-" + uuid.NewString()
	personKey := ciphertest.NewSigningKey(t)
	subject := f.broker.MintSubjectToken(t, composedPersonAccount, uuid.NewString())
	traded := ciphertest.TokenForm(t, f.broker.URL, personKey, ciphertest.PodExchangeForm(subject, personSession))
	if traded.Status != http.StatusOK || traded.AccessToken == "" || traded.TokenType != "DPoP" {
		t.Fatalf("the broker did not issue a signed person-pod token: HTTP %d", traded.Status)
	}
	person := &http.Client{Timeout: 30 * time.Second, Transport: &signedNoticeTransport{
		token: traded.AccessToken, next: cipherclient.NewDPoPTransport(personKey, http.DefaultTransport),
	}}
	identity := f.callWith(person, "broker-person-session-identity", http.MethodGet, "/api/v1/whoami", nil, http.StatusOK)
	var caller struct {
		Kind, Owner, Session string
		Scopes               []string
	}
	if err := json.Unmarshal(identity, &caller); err != nil || caller.Kind != "agent" || caller.Session != personSession ||
		caller.Owner != ciphertest.DelegationDaemonPerson || !slices.Equal(caller.Scopes, []string{"person"}) {
		t.Fatal("Dispatch did not confirm an agent with the exact session and person scope")
	}
	requireForbidden(f.callWith(person, "person-scoped-session-cannot-close", http.MethodPost, closePath, requestBody(), http.StatusForbidden))
	stale := f.closeRequest("stale-child-close", owner, before, uuid.NewString(), http.StatusConflict)
	if stale.Code == nil || *stale.Code != "CLOSE_REVISION_STALE" {
		t.Fatalf("a stale child close must be refused at the signed route: %+v", stale)
	}
	requireOpen("after-refusals", "CLOSE_CHECK_PENDING")
	setFinalizationProof(false)
	unprovedMark := f.proxy.count()
	postResult(second, landed.Merge)
	unproved := requireOpen("both-results-cannot-replace-finalization-proof", "CLOSE_DELIVERY_MISSING")
	requireDaemonRefusal("the unverified finalization", unprovedMark, unproved, "CLOSE_DELIVERY_MISSING")
	requireRefused("unverified-finalization-refused", unproved, "CLOSE_DELIVERY_MISSING")
	var pullID int64
	if err := pool.QueryRow(t.Context(), `select pull_request_id from pull_request_heads
		where issue_key = $1 and repo = $2 and number = $3 and head_sha = $4`,
		child.Key, composedSourceRepo, pull.number, pull.head).Scan(&pullID); err != nil || pullID <= 0 {
		t.Fatalf("read the immutable identity of the child's pull: %d (%v)", pullID, err)
	}
	setPullID := func(id *int64) {
		t.Helper()
		tag, err := pool.Exec(t.Context(), `update pull_request_heads set pull_request_id = $5
			where issue_key = $1 and repo = $2 and number = $3 and head_sha = $4 and pull_request_id is distinct from $5`,
			child.Key, composedSourceRepo, pull.number, pull.head, id)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("change the immutable identity of the child's one pull: %s (%v)", tag, err)
		}
	}
	setPullID(nil)
	setFinalizationProof(true)
	unreadMark := f.proxy.count()
	f.home.patch(child.Key, asPerson, map[string]any{"title": "Externally delivered child with an unread pull"})
	unread := requireOpen("link-without-a-complete-pull-read", "CLOSE_DELIVERY_MISSING")
	requireDaemonRefusal("the pull without confirmed identity", unreadMark, unread, "CLOSE_DELIVERY_MISSING")
	requireRefused("unread-pull-refused", unread, "CLOSE_DELIVERY_MISSING")
	unfinished := f.issue(f.home, "Unfinished work below the child", "backlog", child.Key)
	setPullID(&pullID)
	unfinishedMark := f.proxy.count()
	f.home.patch(child.Key, asPerson, map[string]any{"title": "Externally delivered child with unfinished work"})
	blocked := requireOpen("verified-delivery-does-not-close-unfinished-work", "CLOSE_CHILD_OPEN")
	if len(blocked.Blockers) != 1 || blocked.Blockers[0].Rule != "CLOSE_CHILD_OPEN" ||
		!slices.Equal(blocked.Blockers[0].Keys, []string{unfinished.Key}) {
		t.Fatalf("Close did not name the unfinished child %s: %+v", unfinished.Key, blocked.Blockers)
	}
	requireDaemonRefusal("the unfinished descendant", unfinishedMark, blocked, "CLOSE_CHILD_OPEN")
	requireRefused("open-descendant-refused", blocked, "CLOSE_CHILD_OPEN")
	mark := f.proxy.count()
	f.home.patch(unfinished.Key, asPerson, map[string]any{"parent": nil})
	f.home.patch(child.Key, asPerson, map[string]any{"title": "Externally delivered child with no unfinished work"})
	var closed composedCloseState
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the owning daemon to close the child without a plan or launch", func() bool {
		closed = f.readClose("child-with-exact-approved-results", child.Key)
		return closed.State == "closed"
	})
	actor := scratchActor{Kind: "session", ID: dispatch.DaemonSession(f.home.cfg.Project)}
	if closed.Disposition == nil || *closed.Disposition != "verified" || closed.Request == nil || closed.Request.Actor != actor ||
		closed.Request.Outcome != "closed" || closed.Request.Code != nil || closed.Request.ExpectedRevision == nil ||
		closed.Request.Revision == nil || closed.Request.RequestID == "" {
		t.Fatalf("the child did not retain the owning daemon's verified Close: %+v", closed)
	}
	if read := f.proxy.completedCloseRead(mark, child.Key, *closed.Request.ExpectedRevision); read == nil ||
		!read.HeldChildReady || len(read.Blockers) != 0 {
		t.Fatalf("the owning daemon did not read a ready decision at Close revision %d: %+v", *closed.Request.ExpectedRevision, read)
	}
	reconcile("the verified Close", closed)
	original := closeWrites("the verified Close", 1)
	request := *closed.Request
	evidence := f.verifiedCloseEvent(child.Key, request.RequestID, actor)
	receiptBody := map[string]any{"request_id": request.RequestID, "expected_revision": *request.ExpectedRevision}
	readReceipt := func(label string) []byte {
		t.Helper()
		return f.callWith(f.clients[f.home], label, http.MethodPost, closePath, receiptBody, http.StatusOK)
	}
	if body := readReceipt("child-close-saved-answer"); !bytes.Equal(body, original) {
		t.Fatal("the stored Close answer differs from the daemon's original response")
	}
	requireReplayUnchanged := func(label string) {
		t.Helper()
		reconcile(label, f.readClose(label+"-close-state", child.Key))
		closeWrites(label, 1)
		var closedEvents, finalizations int
		for _, event := range scratchEventsOf(t, f.board.base, child.Key) {
			switch event.Type {
			case "issue.closed":
				closedEvents++
			case "pull_request.finalized":
				var delivery composedFinalization
				if err := json.Unmarshal(event.Payload, &delivery); err != nil {
					t.Fatal(err)
				}
				if delivery.Repository == landed.Repository && delivery.Number == landed.Number {
					finalizations++
					delivery.Evidence, delivery.Webhook = fmt.Sprint(event.ID), landed.Webhook
					if delivery != landed {
						t.Fatalf("%s changed the protected finalization: %+v", label, delivery)
					}
				}
			}
		}
		if finalizations != 1 || closedEvents != 1 || f.home.issue(child.Key).Status != "done" || f.home.issue(owner.issue).Status != "backlog" {
			t.Fatalf("%s left %d matching protected finalizations and %d Close events, or changed issue status", label, finalizations, closedEvents)
		}
		if got := f.verifiedCloseEvent(child.Key, request.RequestID, actor); got != evidence {
			t.Fatalf("%s changed the verified Close event from %s to %s", label, evidence, got)
		}
		if body := readReceipt(label + "-saved-answer"); !bytes.Equal(body, original) {
			t.Fatalf("%s changed the stored Close answer", label)
		}
		requireHeldParent()
		assertNoWork(label)
	}
	f.replayChildDelivery(listener, pool, landed, requireReplayUnchanged)
	composedCapture(t, f.name+"-complete.json", map[string]any{
		"case": f.name, "complete": true, "child": child.Key, "parent": owner.issue,
		"delivery": landed, "close": request, "close_event": evidence,
	})
	t.Logf("external child %s: protected merge %s, one signed Close %s at event %s, no task launch; replay unchanged",
		child.Key, landed.Merge, request.RequestID, evidence)
}

func (f *composedOutside) replayChildDelivery(listener *statesListener, pool *pgxpool.Pool, landed composedFinalization, compare func(string)) {
	t := f.t
	t.Helper()
	js, err := testnats.Connect(t, f.board.natsURL).JetStream()
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.StreamInfo(statesNotificationStream)
	if err != nil || stream.Config.Retention != nats.LimitsPolicy || stream.Config.Duplicates <= 0 {
		t.Fatalf("read the notification stream with a deduplication window: %v", err)
	}
	subject := fmt.Sprintf("notifications.github.example-org.source.pr.%d", landed.Number)
	read := func(delivery string) *nats.RawStreamMsg {
		t.Helper()
		message, err := js.GetLastMsg(statesNotificationStream, subject)
		if err != nil {
			t.Fatalf("read the close delivery on %s: %v", subject, err)
		}
		var envelope struct {
			Source   string `json:"source"`
			Delivery string `json:"source_event_id"`
			Dedupe   string `json:"dedupe_key"`
		}
		if err := json.Unmarshal(message.Data, &envelope); err != nil || envelope.Source != "github" ||
			envelope.Delivery != delivery || envelope.Dedupe != "github."+delivery || message.Sequence == 0 ||
			message.Header.Get(nats.MsgIdHdr) != envelope.Dedupe+":"+subject {
			t.Fatalf("the notification at %s did not identify the delivery %s", subject, delivery)
		}
		return message
	}
	var consumerCreated time.Time
	settled := func(message *nats.RawStreamMsg, delivery string) {
		t.Helper()
		testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "Dispatch to acknowledge "+delivery, func() bool {
			info, err := js.ConsumerInfo(statesNotificationStream, consumernames.DispatchDeliveryDurable)
			if err != nil {
				t.Fatal(err)
			}
			if consumerCreated.IsZero() {
				consumerCreated = info.Created
			}
			if !info.Created.Equal(consumerCreated) {
				t.Fatal("the Dispatch delivery consumer changed during replay")
			}
			return info.AckFloor.Stream >= message.Sequence
		})
		var applied bool
		if err := pool.QueryRow(t.Context(), `select exists (
			select 1 from applied_deliveries where delivery_id = $1 and effect in ('pull_request_head', 'pull_request_event'))`,
			delivery).Scan(&applied); err != nil || !applied {
			t.Fatalf("the acknowledged delivery %s did not record a pull request effect: %v", delivery, err)
		}
	}
	notice := landed.Webhook
	original := read(notice.id)
	settled(original, notice.id)
	compare("before-delivery-replay")
	if time.Since(original.Time) >= stream.Config.Duplicates {
		t.Fatal("the original delivery left the notification stream's deduplication window")
	}
	listener.postEncoded("pull_request", notice.id, []byte(notice.body))
	replay := read(notice.id)
	if replay.Sequence != original.Sequence || !bytes.Equal(replay.Data, original.Data) {
		t.Fatalf("the exact replay stored a new copy at stream sequence %d rather than %d", replay.Sequence, original.Sequence)
	}
	settled(replay, notice.id)
	compare("after-exact-delivery-replay")
	redelivery := uuid.NewString()
	listener.postEncoded("pull_request", redelivery, []byte(notice.body))
	newCopy := read(redelivery)
	if newCopy.Sequence <= original.Sequence {
		t.Fatal("the stream check cannot see a newly stored delivery")
	}
	settled(newCopy, redelivery)
	compare("after-new-delivery-reaches-dispatch")
}

func composedOutsideGrantDeliversVerifiedClose(t *testing.T) {
	f := newComposedOutside(t, "outside-verified-close")
	f.sourceApp(f.home, f.other)
	f.home.boot()
	f.other.boot()
	incoming := f.team(f.other, "Outside team delivering the source task")
	contender := f.team(f.home, "Second team contesting the source task")
	source := composedOutsideRaceSource(t, f, incoming, contender)
	parent := f.issue(f.home, "Parent waiting for the original issue", "backlog", "")
	parentTeam := composedTeam{rig: f.home, issue: parent.Key}
	hasOpenChild := func(blocker composedCloseBlocker) bool { return blocker.Rule == "CLOSE_CHILD_OPEN" }
	if before := f.readClose("parent-before-binding", parent.Key); before.State != "open" || slices.ContainsFunc(before.Blockers, hasOpenChild) {
		t.Fatalf("the unbound parent already has an open child: %+v", before)
	}
	status, response := dispatchAnswerAs(t, f.board.base, http.MethodPatch, "/api/v2/issues/"+source.Key,
		map[string]any{"parent": parent.Key}, asPerson)
	if status != http.StatusOK {
		t.Fatalf("attach the original issue to the parent: HTTP %d %s", status, response)
	}
	source = f.home.issue(source.Key)
	if source.Parent == nil || *source.Parent != parent.Key || source.Status != "backlog" {
		t.Fatalf("the parent link must precede the Take on the unchanged backlogged issue: %+v", source)
	}
	parentPlan := uuid.NewString()
	boundChild := map[string]any{"id": "delegated", "role": "implementer", "child_issue": source.Key, "merges": false}
	f.selectAs("parent-plan-with-original-child", parentTeam, parent.Key, parentPlan,
		composedPlanBody("default", "", 0, boundChild), http.StatusOK)
	if view := f.workflow("parent-delegates-original-issue", parent.Key); view.Plan == nil || view.Plan.ID != parentPlan ||
		len(view.Plan.Tasks) != 1 || view.Plan.Tasks[0].ChildIssue != source.Key {
		t.Fatalf("parent did not select the original child: %+v", view.Plan)
	}
	f.home.approve(source.PrimaryArtifactID)
	const check = "delivery-proof"
	verification := f.home.uploadDocument(source.Key, "verification.md",
		":::check{#"+check+" when=\"after_merge\"}\nVerify the reported change on the protected merge.\n:::\n")
	f.home.approve(verification)
	listener := f.deliveryListener()
	pull := f.openDeliveryPull(listener, source.Key, claim.IssueBranch(source.Key), "main")
	const work = "work"
	task := composedOutsideTask(work)
	task["repository"], task["pull_request"], task["merges"] = composedSourceRepo, pull.number, true
	planID := f.ownerPlan("source-plan", source.Key, f.document(source.Key, work), 1, task)

	ready := f.workflow("source-ready", source.Key).slot(t, work)
	if !ready.Ready || ready.Attempt != "" {
		t.Fatalf("the source task was not open to either team: %+v", ready)
	}
	grant := raceComposedOutsideCloseTakes(t, f, source.Key, ready, incoming, contender)
	worker := f.worker(f.other, source.Key, claim.RoleImplementer)
	view := f.workflow("source-launch", source.Key)
	held := view.slot(t, work)
	f.assertStart(worker, source.Key, held)
	if held.TeamRun != incoming.run || held.Attempt != grant.Attempt || worker.start.TeamIssue != incoming.issue {
		t.Fatalf("the granted task ran outside its winning team: slot %+v, grant %+v, worker %+v", held, grant, worker.start)
	}
	assertComposedOutsideCloseCustody(t, f, view, incoming, worker, planID)

	wrong := f.registerRole(f.home, contender.architectSession, contender.rig.architects[contender.issue].launch.Generation)
	facts := report.Facts{Summary: "Deliver the original work", Commit: pull.head, Body: `{}`, PullRequest: pull.result()}
	receipt := f.submitWorkerReport(worker, composedWorkerReportInput{
		Facts: facts, Replay: true,
		OtherSession: wrong.session, OtherSubject: wrong.subject, OtherKeyDir: wrong.keyDir,
	})
	if !receipt.Facts.SameAs(facts) {
		t.Fatalf("the worker report did not preserve source pull %s#%d at %s: %+v", composedSourceRepo, pull.number, pull.head, receipt)
	}
	f.completed("original-report-before-merge", source.Key, worker, receipt)
	f.sourceUnchanged(source)
	if state := f.readClose("before-external-merge", source.Key); state.State != "open" || state.Disposition != nil {
		t.Fatalf("reporting the source pull closed the issue before its merge: %+v", state)
	}
	f.refuseOpenChild(parentTeam, source.Key)
	if held := f.workflow("parent-after-original-report", parent.Key).slot(t, "delegated"); held.Attempt != "" {
		t.Fatalf("parent replaced its delegated child with a new attempt after the report: %+v", held)
	}

	landed := f.landDeliveryPull(listener, "outside-protected-merge", pull, true)
	var pending composedCloseState
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "verified close to wait for the original required check after the protected merge", func() bool {
		pending = f.readClose("withheld-check", source.Key)
		if pending.State != "open" || pending.Disposition != nil {
			t.Fatalf("the external merge closed the source before its required check: %+v", pending)
		}
		return len(pending.Blockers) == 1 && pending.Blockers[0].Rule == "CLOSE_CHECK_PENDING" &&
			pending.Blockers[0].Count == 1 && slices.Equal(pending.Blockers[0].Keys, []string{check})
	})
	refused := f.callWith(f.clients[f.other], "outside-close-refused", http.MethodPost, "/api/v2/issues/"+source.Key+"/close", map[string]any{
		"request_id": uuid.NewString(), "expected_revision": *pending.Revision,
	}, http.StatusForbidden)
	var refusal struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(refused, &refusal); err != nil || refusal.Code != "CLOSE_CALLER_FORBIDDEN" {
		t.Fatalf("the executing daemon's source close was refused for the wrong reason: %s (%v)", refused, err)
	}
	recordCheck := func(label, commit, observed string) {
		t.Helper()
		status, answer := dispatchAnswerAs(t, f.board.base, http.MethodPost, "/api/v1/issues/"+source.Key+"/results", map[string]any{
			"check": check, "verdict": "pass", "commit": commit, "observed": observed,
			"negative_control": "Record the pass on the pull head instead of the protected merge. The issue must stay open.",
		}, asPerson)
		if status != http.StatusCreated || !json.Valid(answer) {
			t.Fatalf("record the source check on %s: HTTP %d %s", commit, status, answer)
		}
		composedCapture(t, f.name+"-"+label+".json", json.RawMessage(answer))
	}
	recordCheck("pull-head-check-result", pull.head, "The check passes on the pull head before it joins main.")
	wrongHead := f.readClose("wrong-head-check-still-pending", source.Key)
	if wrongHead.State != "open" || wrongHead.Disposition != nil || len(wrongHead.Blockers) != 1 ||
		wrongHead.Blockers[0].Rule != "CLOSE_CHECK_PENDING" || !slices.Equal(wrongHead.Blockers[0].Keys, []string{check}) {
		t.Fatalf("a check on the pull head changed the required protected merge check: %+v", wrongHead)
	}
	var snapshot dispatch.WorkflowSnapshot
	snapshotBody := f.callWith(f.clients[f.home], "owner-workflow-before-required-check", http.MethodGet,
		"/api/v2/issues/"+source.Key+"/workflow", nil, http.StatusOK)
	if err := json.Unmarshal(snapshotBody, &snapshot); err != nil || snapshot.Issue != source.Key || snapshot.Project != f.home.cfg.Project {
		t.Fatalf("read the owner's workflow for %s: %s (%v)", source.Key, snapshotBody, err)
	}
	retroIndex := slices.IndexFunc(snapshot.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
		return slot.Role == "retro" && slot.Serves != nil && *slot.Serves == held.Key && slot.MergeOccurrence != nil
	})
	if retroIndex < 0 || !snapshot.Tasks[retroIndex].Ready || snapshot.Tasks[retroIndex].Attempt != "" {
		t.Fatalf("the delivered task %s has no pending generated retro: %+v", held.Key, snapshot.Tasks)
	}
	retro := snapshot.Tasks[retroIndex]
	closeMark := f.proxy.count()
	recordCheck("source-check-result", landed.Merge, "The recorded main merge has the exact reported change as its second parent.")
	var closed composedCloseState
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the running owner daemon to close the original issue after its required check", func() bool {
		closed = f.readClose("required-check-passed", source.Key)
		return closed.State == "closed"
	})
	actor := scratchActor{Kind: "session", ID: dispatch.DaemonSession(f.home.cfg.Project)}
	if closed.Disposition == nil || *closed.Disposition != "verified" || closed.Request == nil ||
		closed.Request.Outcome != "closed" || closed.Request.Actor != actor || closed.Request.Code != nil {
		t.Fatalf("the running owner daemon did not verify the original issue: %+v", closed)
	}
	request := *closed.Request
	if request.Issue != source.Key || request.RequestID == "" || request.ExpectedRevision == nil ||
		request.Revision == nil || request.AnsweredAt.IsZero() {
		t.Fatalf("the automatic close did not retain its exact request: %+v", request)
	}
	if !slices.ContainsFunc(f.proxy.landedSince(closeMark), func(write proxyRecord) bool {
		return write.Method == http.MethodPost && write.Route == "/api/v2/issues/"+source.Key+"/close" &&
			write.Scheme == "DPoP" && write.Status == http.StatusOK
	}) {
		t.Fatalf("the running owner daemon did not send a signed close for %s", source.Key)
	}
	evidence := f.verifiedCloseEvent(source.Key, request.RequestID, actor)
	closed.Revision = request.ExpectedRevision
	replay := f.closeRequest("verified-close-replay", composedTeam{rig: f.home, issue: source.Key}, closed, request.RequestID, http.StatusOK)
	if replay.Outcome != request.Outcome || replay.Code != nil || *replay.Revision != *request.Revision ||
		!replay.AnsweredAt.Equal(request.AnsweredAt) {
		t.Fatalf("replaying the daemon's original close changed its response: first %+v, replay %+v", request, replay)
	}
	f.captureRetroAfterCloseReplay(source.Key, retro)
	var closeEvents []scratchEvent
	for _, event := range scratchEventsOf(t, f.board.base, source.Key) {
		if event.Type == "issue.closed" {
			closeEvents = append(closeEvents, event)
		}
	}
	if len(closeEvents) != 1 {
		t.Fatalf("the original issue should have one close event after the exact replay: %+v", closeEvents)
	}
	f.completed("original-report-after-close", source.Key, worker, receipt)
	assertComposedOutsideCloseCustody(t, f, f.workflow("closed-source-workflow", source.Key), incoming, worker, planID)
	if closed := f.home.issue(source.Key); closed.Status != "done" || !sameComposedParent(closed.Parent, source.Parent) {
		t.Fatalf("verified close changed the wrong issue or reparented it: %+v", closed)
	}
	if after := f.readClose("parent-after-verified-child-close", parent.Key); slices.ContainsFunc(after.Blockers, hasOpenChild) {
		t.Fatalf("the verified original child still blocks the parent's close: %+v", after)
	}
	for _, team := range []composedTeam{incoming, contender} {
		if current := f.readClose("team-remains-open-"+team.issue, team.issue); current.State != "open" || current.Disposition != nil {
			t.Fatalf("closing the source also closed team %s: %+v", team.issue, current)
		}
	}
	composedCapture(t, f.name+"-source-delivery.json", map[string]any{
		"parent": parent.Key, "source": source.Key, "worker_team": incoming.issue, "plan": planID, "attempt": grant.Attempt,
		"receipt": receipt.ID, "repository": composedSourceRepo, "pull_request": pull.number, "head": pull.head,
		"merge": landed.Merge, "finalization_event": landed.Evidence, "verified_close_event": evidence,
	})
	f.finish([]composedWorkerStart{worker.start}, []report.Receipt{receipt})
}

func (f *composedOutside) captureRetroAfterCloseReplay(issue string, retro dispatch.WorkflowTaskSlot) {
	t := f.t
	t.Helper()
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var row struct {
		Issue                 string  `json:"issue"`
		TaskKey               string  `json:"task_key"`
		TaskID                string  `json:"task_id"`
		SignedMergeOccurrence string  `json:"signed_merge_occurrence"`
		CurrentAttempt        *string `json:"current_attempt"`
		ResultAttempt         *string `json:"result_attempt"`
		Cancelled             bool    `json:"cancelled"`
		AttemptCount          int     `json:"attempt_count"`
	}
	err = pool.QueryRow(ctx, `
		select s.issue_key, s.task_key, s.task_id, s.attempt::text, s.result_attempt::text, s.cancelled,
		       (select count(*) from workflow_task_attempts a where a.issue_key = s.issue_key and a.task_key = s.task_key)
		from workflow_task_slots s where s.issue_key = $1 and s.task_key = $2`, issue, retro.Key).
		Scan(&row.Issue, &row.TaskKey, &row.TaskID, &row.CurrentAttempt, &row.ResultAttempt, &row.Cancelled, &row.AttemptCount)
	if err != nil {
		t.Fatalf("read the generated retro for %s after close and replay: %v", issue, err)
	}
	row.SignedMergeOccurrence = *retro.MergeOccurrence
	composedCapture(t, f.name+"-retro-after-close-replay.json", row)
	if row.Issue != issue || row.TaskKey != retro.Key || row.TaskID != retro.ID ||
		row.CurrentAttempt != nil || row.ResultAttempt != nil || row.Cancelled || row.AttemptCount != 0 {
		t.Fatalf("verified close and replay did not preserve %s with no attempts: %+v", retro.Key, row)
	}
}

func composedOutsideRaceSource(t *testing.T, f *composedOutside, first, second composedTeam) scratchIssue {
	t.Helper()
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var teamHash int32
	if err := pool.QueryRow(ctx, `select greatest(hashtext($1), hashtext($2))`,
		"issue:"+first.issue, "issue:"+second.issue).Scan(&teamHash); err != nil {
		t.Fatal(err)
	}
	// Dispatch locks owners in hash order. A take waiting at the source must already hold
	// its own team's lock so each blocked transaction can be attributed to its team.
	for range 32 {
		issue := f.issue(f.home, "Original issue with one planned delivery", "backlog", "")
		var sourceHash int32
		if err := pool.QueryRow(ctx, `select hashtext($1)`, "issue:"+issue.Key).Scan(&sourceHash); err != nil {
			t.Fatal(err)
		}
		if sourceHash > teamHash {
			return issue
		}
	}
	t.Fatalf("no source lock sorted after both teams' locks (%s and %s)", first.issue, second.issue)
	return scratchIssue{}
}

func raceComposedOutsideCloseTakes(t *testing.T, f *composedOutside, issue string, task composedOutsideSlot, first, second composedTeam) api.TaskTakeResponse {
	t.Helper()
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	lock, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(ctx)
	owner := "issue:" + issue
	if _, err := lock.Exec(ctx, `select pg_advisory_xact_lock(x'4F574E52'::int, hashtext($1))`, owner); err != nil {
		t.Fatal(err)
	}
	mark := f.proxy.count()
	var replies [2]chan composedPlanResponse
	var waiters [2]int32
	for i, team := range []composedTeam{first, second} {
		architect := team.rig.architects[team.issue]
		body := map[string]string{
			"grantId": sessionGrants(t, team.rig.d, architect.session, architect.secret, team.issue)(),
			"issue":   issue,
			"task":    task.Key,
		}
		reply := make(chan composedPlanResponse, 1)
		replies[i] = reply
		go func() {
			status, data := team.rig.d.requestUnder(ctx, http.MethodPost, "/legion/v1/tasks/take", body, false)
			reply <- composedPlanResponse{status: status, body: data}
		}()
		testwait.Eventually(t, team.issue+" to hold its team lock and queue at "+owner, func() bool {
			select {
			case early := <-reply:
				t.Fatalf("%s took before the owner lock opened: HTTP %d %s", team.issue, early.status, early.body)
			default:
			}
			var waiting int
			if err := pool.QueryRow(ctx, `select coalesce(min(source.pid), 0), count(*)
				from pg_locks source join pg_locks team on team.pid = source.pid and team.locktype = source.locktype
					and team.database = source.database and team.classid = source.classid and team.objsubid = source.objsubid
				where source.locktype = 'advisory' and source.objsubid = 2 and not source.granted
					and source.database = (select oid from pg_database where datname = current_database())
					and source.classid = x'4F574E52'::int::oid and source.objid = hashtext($1)::oid
					and team.objid = hashtext($2)::oid and team.granted and team.mode = 'ExclusiveLock'`,
				owner, "issue:"+team.issue).Scan(&waiters[i], &waiting); err != nil {
				t.Fatal(err)
			}
			return waiting == 1 && waiters[i] > 0
		})
	}
	var blocked int
	if err := pool.QueryRow(ctx, `select count(*) from pg_locks
		where pid = any($1::int[]) and locktype = 'advisory' and objsubid = 2 and not granted
		  and database = (select oid from pg_database where datname = current_database())
		  and classid = x'4F574E52'::int::oid and objid = hashtext($2)::oid`, waiters[:], owner).Scan(&blocked); err != nil {
		t.Fatal(err)
	}
	if waiters[0] == waiters[1] || blocked != 2 {
		t.Fatalf("source %s has %d blocked takes with backends %v, want two distinct waiting backends", issue, blocked, waiters)
	}
	if err := lock.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	won := testwait.Receive(t, "the executing daemon's take", replies[0])
	lost := testwait.Receive(t, "the competing daemon's take", replies[1])
	composedCapture(t, f.name+"-concurrent-takes.json", map[string]any{
		"issue": issue, "task": task.Key,
		"executing_backend_pid": waiters[0], "competing_backend_pid": waiters[1],
		"executing_team": first.issue, "executing_status": won.status, "executing_body": string(won.body),
		"competing_team": second.issue, "competing_status": lost.status, "competing_body": string(lost.body),
	})
	var grant api.TaskTakeResponse
	if won.status != http.StatusOK || json.Unmarshal(won.body, &grant) != nil || grant.Issue != issue ||
		grant.Task != task.Key || grant.Attempt == "" {
		t.Fatalf("one outside grant and one conflict required, got HTTP %d %s and HTTP %d %s", won.status, won.body, lost.status, lost.body)
	}
	var denial api.Failure
	want := fmt.Sprintf("%s: Dispatch refused the take of %s task %q", api.ErrTaskTakeRefused, issue, task.Key)
	if lost.status != http.StatusConflict || json.Unmarshal(lost.body, &denial) != nil ||
		denial.Code != "TASK_TAKE_REFUSED" || denial.Error != want {
		t.Fatalf("the losing daemon did not report the original task's Dispatch conflict: HTTP %d %s, want %s", lost.status, lost.body, want)
	}
	path := "/api/v2/issues/" + issue + "/tasks/" + url.PathEscape(task.Key) + "/take"
	var grants, conflicts int
	for _, reply := range f.proxy.since(t, mark) {
		if reply.Method != http.MethodPost || reply.Route != path || reply.Scheme != "DPoP" {
			continue
		}
		switch {
		case reply.Status == http.StatusOK:
			grants++
		case reply.Status == http.StatusConflict && reply.Code == "RUN_REPORT_CONFLICT":
			conflicts++
		}
	}
	if grants != 1 || conflicts != 1 {
		t.Fatalf("the named task got %d signed grants and %d signed RUN_REPORT_CONFLICT replies, want one each", grants, conflicts)
	}
	return grant
}

func assertComposedOutsideCloseCustody(t *testing.T, f *composedOutside, view composedOutsideWorkflow, team composedTeam, worker composedWorker, plan string) {
	t.Helper()
	if view.Plan == nil || view.Plan.ID != plan || len(view.Plan.Tasks) != 1 || view.Plan.Tasks[0].ID != "work" {
		t.Fatalf("the selected source plan changed during outside delivery: %+v", view.Plan)
	}
	var original []dispatch.WorkflowAttempt
	for _, raw := range view.Attempts {
		var attempt dispatch.WorkflowAttempt
		if err := json.Unmarshal(raw, &attempt); err != nil {
			t.Fatal(err)
		}
		if attempt.TaskKey == worker.start.Task {
			original = append(original, attempt)
		}
	}
	if len(original) != 1 || original[0].ID != worker.start.Attempt || original[0].TeamRun != team.run ||
		original[0].TeamIssue != team.issue || original[0].TeamProject != team.rig.cfg.Project {
		t.Fatalf("Dispatch did not preserve one original task attempt in the winning team: %+v", original)
	}
	var launches []composedLaunch
	for _, rig := range []*personHandoverRig{f.home, f.other} {
		for _, launch := range f.workerRuntimes[rig].launchesFor(view.Issue) {
			switch launch.spec.Role {
			case claim.RoleImplementer:
				launches = append(launches, launch)
				if rig != f.other {
					t.Fatalf("the source daemon launched the held outside task: %+v", launch)
				}
			case claim.RoleReviewer:
				t.Fatalf("outside delivery started a reviewer absent from the selected plan: %+v", launch)
			}
		}
	}
	if len(launches) != 1 || launches[0].attempt != worker.start.Attempt || launches[0].teamRun != team.run ||
		launches[0].spec.Claim != worker.start.Claim || launches[0].spec.Generation != worker.start.Generation ||
		launches[0].spec.Repository.String() != composedSourceRepo {
		t.Fatalf("the original task did not have exactly one launch in the source repository: %+v", launches)
	}
}
