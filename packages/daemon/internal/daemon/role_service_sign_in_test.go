package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/topology"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	signInServed      = "legion-capture-capture-1-architect"
	signInRoleService = "system:serviceaccount:legion-example:envoy-role-service"
)

type realServiceRig struct {
	*signInRig
	holders int
}

func newRealServiceRig(t *testing.T) *realServiceRig {
	t.Helper()
	return newRealServiceRigFor(t, signInProject)
}

func newRealServiceRigFor(t *testing.T, project string) *realServiceRig {
	t.Helper()
	r := &realServiceRig{signInRig: newSignInRig(t, project, "role-service/-/*="+signInRoleService, "role-storage/-/*="+signInRoleService)}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the auth service logged:\n%s", r.hub.ServiceLog())
		}
	})
	row, err := os.ReadFile("testdata/role-service-daemon-row.json")
	if err != nil {
		t.Fatal(err)
	}
	row = []byte(strings.NewReplacer(signInProject, project, signInToken, strings.ToLower(project)).Replace(string(row)))
	startRoleService(t, r.hub.URL(), r.token(t, signInRoleService), "ENVOY_ROLE_TRUSTED_SCOPES=["+string(row)+"]")
	r.startListener(t)
	return r
}

func (r *realServiceRig) calls(t *testing.T, session, verb string, request []byte) []byte {
	t.Helper()
	var said []byte
	testwait.Eventually(t, "the role service to answer the "+verb+" of "+session, func() bool {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		answer, err := callRoleService(ctx, r.admin, session, r.project, verb, request)
		said = answer
		return err == nil
	})
	return said
}

func (r *realServiceRig) claims(t *testing.T, role string) (session string, epoch uint64) {
	t.Helper()
	r.holders++
	session = "ses_claims_" + strconv.Itoa(r.holders)
	return session, r.claimsAs(t, role, session)
}

func (r *realServiceRig) claimsAs(t *testing.T, role, session string) (epoch uint64) {
	t.Helper()
	const process = "process-1"
	request, err := native.EncodeRoleClaimRequest(native.RoleClaimRequest{Role: role, Project: r.project, ClientInstanceID: process, Mode: native.RoleClaimModeSoft})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := presence.Write(t.Context(), r.admin, session, native.Presence{SessionID: session, ClientInstanceID: process,
		Plugin: "example", PluginVersion: "1", MachineID: signInMachine, Host: "example", Dir: "/", Title: "example"}); err != nil {
		t.Fatalf("say that %s is live: %v", session, err)
	}
	testwait.Eventually(t, "the role service to give "+role+" to "+session, func() bool {
		said := r.calls(t, session, native.RoleCallVerbClaim, request)
		answer, err := native.DecodeRoleClaimAnswer(said)
		if err != nil || answer.Result == native.RoleClaimResultRefused {
			t.Fatalf("%s claims %s and hears %q: %+v, %v", session, role, said, answer, err)
		}
		epoch = answer.HolderEpoch
		return answer.Result == native.RoleClaimResultHeld
	})
	return epoch
}

func (r *realServiceRig) daemonCalls(t *testing.T, verb string) (heard func() []*nats.Msg) {
	t.Helper()
	subject, err := native.RoleServiceSubject(verb, native.RoleCallerDaemon, strings.ToLower(r.project), "")
	if err != nil {
		t.Fatal(err)
	}
	calls, err := r.admin.SubscribeSync(subject)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = calls.Unsubscribe() })
	if err := r.admin.Flush(); err != nil {
		t.Fatal(err)
	}
	return func() []*nats.Msg {
		t.Helper()
		if err := r.admin.Flush(); err != nil {
			t.Fatal(err)
		}
		waiting, _, err := calls.Pending()
		if err != nil {
			t.Fatal(err)
		}
		messages := make([]*nats.Msg, waiting)
		for i := range messages {
			if messages[i], err = calls.NextMsg(time.Second); err != nil {
				t.Fatal(err)
			}
		}
		return messages
	}
}

func (r *realServiceRig) wantStored(t *testing.T, when, text string, listener, mailbox int) {
	t.Helper()
	inMailboxes := 0
	for n := range topology.RoleMailStreams {
		inMailboxes += r.storedIn(t, n.Name(), text)
	}
	if l := r.stored(t, text); l != listener || inMailboxes != mailbox {
		t.Fatalf("%s the listener's stream holds the message %d times and the role mailboxes %d times, want %d and %d", when, l, inMailboxes, listener, mailbox)
	}
}

func wantNobodyHolds(t *testing.T, taken notify.Published, err error) {
	t.Helper()
	if !errors.Is(err, notify.ErrNoHolder) || !strings.Contains(err.Error(), "("+native.RoleSendRefusalUnclaimed+")") {
		t.Fatalf("the send = %+v, %v; want a refusal with the reason %q", taken, err, native.RoleSendRefusalUnclaimed)
	}
}

type lostAnswer struct{ loses atomic.Bool }

func (l *lostAnswer) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := http.DefaultTransport.RoundTrip(request)
	if err == nil && l.loses.CompareAndSwap(true, false) {
		_ = response.Body.Close()
		return nil, errors.New("the connection ended before the answer")
	}
	return response, err
}

func TestARoleMessageWhoseAnswerWasLostEndsAtItsRepeatAndTheNextOneGoesOut(t *testing.T) {
	t.Parallel()
	role := string(mustClaimToken(t, "LEGION-208", claim.RoleImplementer))
	r := newRealServiceRigFor(t, "LEGION")
	way := &lostAnswer{}
	runner, pool, _, queue := roleMessageOrderRig(t, notify.NewWithTransport(r.listener.url, way, ""))
	clock := time.Now().UTC()
	runner.now = func() time.Time { return clock }
	const text, next = "words whose first answer is lost", "words that come after them"
	rows := []record.OutboxRow{queue(record.RoleMessage{Role: role, Body: text}), queue(record.RoleMessage{Role: role, Body: next})}
	runs := func(when string, row record.OutboxRow, left int) {
		t.Helper()
		if err := runner.runRow(t.Context(), row); err != nil {
			t.Fatalf("%s the run = %v", when, err)
		}
		if queued := outboxRows(t, pool); queued != left {
			t.Fatalf("%s the outbox holds %d messages, want %d: %+v", when, queued, left, outboxRowsAt(t, runner, clock))
		}
	}
	session, epoch := r.claims(t, role)

	way.loses.Store(true)
	runs("after the lost answer", rows[0], 2)
	r.wantStored(t, "after the lost answer", text, 0, 1)

	outcomes, err := r.stream.Stream(t.Context(), "KV_"+topology.RoleOutcomesBucket)
	if err != nil {
		t.Fatal(err)
	}
	if err := outcomes.Purge(t.Context()); err != nil {
		t.Fatal(err)
	}
	request, err := native.EncodeRoleReleaseRequest(native.RoleReleaseRequest{
		HeldRole: native.HeldRole{Role: role, Project: r.project, HolderEpoch: epoch}, Mode: native.RoleReleaseModeRelease,
	})
	if err != nil {
		t.Fatal(err)
	}
	if done, err := native.DecodeRoleEndAnswer(r.calls(t, session, native.RoleCallVerbRelease, request)); err != nil || done.Result != native.RoleEndResultDone {
		t.Fatalf("the release of %s is answered %+v, %v; want it done", session, done, err)
	}

	clock = clock.Add(time.Hour)
	runs("after the repeat", rows[0], 1)
	r.wantStored(t, "after the repeat", text, 0, 1)
	r.claims(t, role)
	runs("after the next message", rows[1], 0)
	r.wantStored(t, "after the next message", next, 0, 1)
}

func TestADaemonSignsInWithTheRightsOfItsOwnProjectAlone(t *testing.T) {
	t.Parallel()
	r := newRealServiceRig(t)
	conn := r.daemon(t, tokenAccount, true)
	service, err := notify.NewRoleService(signInProject, func() *nats.Conn { return conn })
	if err != nil {
		t.Fatal(err)
	}
	role := func(name string) string { return "legion-" + signInToken + "-capture-1-" + name }
	send := func(t *testing.T, service *notify.RoleServiceClient, role string) (notify.Published, error) {
		t.Helper()
		return service.Publish(t.Context(), notify.RoleTopicPrefix+role, "words for "+role, map[string]string{"kind": "example"}, "legion-outbox:"+role)
	}
	asks := func(t *testing.T, role string) (holder notify.Holder) {
		t.Helper()
		testwait.Eventually(t, "the role service to say who holds "+role, func() bool {
			var err error
			var undecided *notify.UndecidedError
			if holder, err = service.RoleHolder(t.Context(), role); err != nil && !errors.As(err, &undecided) {
				t.Fatal(err)
			}
			return err == nil
		})
		return holder
	}
	controller := string(claim.ControllerToken(signInToken))
	starts := func(t *testing.T) string {
		t.Helper()
		p, logs := plan{project: signInToken, roleService: service}, &syncBuffer{}
		questions := r.daemonCalls(t, native.RoleCallVerbRead)
		if err := p.askRoleService(t.Context(), "", isolatedOutboxPool(t), slog.New(slog.NewJSONHandler(logs, nil))); err != nil {
			t.Fatalf("the start check = %v, want it passed", err)
		}
		asked := questions()
		if len(asked) != 1 {
			t.Fatalf("the start check asked the role service %d questions, want one", len(asked))
		}
		if question, err := native.DecodeRoleLeaseReadRequest(asked[0].Data); err != nil || question.Role != controller {
			t.Fatalf("the start check asks %s, which reads as %+v, %v; want the controller's role", asked[0].Data, question, err)
		}
		return logs.String()
	}

	t.Run("a role with a live holder", func(t *testing.T) {
		session, _ := r.claims(t, role("implementer"))
		if taken, err := send(t, service, role("implementer")); err != nil || taken.Kept || taken.Holder != session {
			t.Fatalf("the send = %+v, %v; want it delivered to %s", taken, err, session)
		}
		r.wantStored(t, "after the send", "words for "+role("implementer"), 0, 1)
	})
	t.Run("a role that nobody holds", func(t *testing.T) {
		taken, err := send(t, service, role("tester"))
		wantNobodyHolds(t, taken, err)
		r.wantStored(t, "after the refusal", "words for "+role("tester"), 0, 0)
	})
	t.Run("a role that the service serves, from the question to the receipt", func(t *testing.T) {
		if nobody := asks(t, signInServed); nobody.Session != "" || nobody.Epoch != 0 {
			t.Fatalf("before any claim the holder = %+v, want nobody", nobody)
		}
		const first = "legion-outbox:1:1"
		text := "words for " + signInServed
		publish := func(key string) (notify.Published, error) {
			return service.Publish(t.Context(), notify.RoleTopicPrefix+signInServed, text, map[string]string{"kind": "example"}, key)
		}
		taken, err := publish(first)
		wantNobodyHolds(t, taken, err)
		r.wantStored(t, "after the refusal before any claim", text, 0, 0)
		session, epoch := r.claims(t, signInServed)
		if holder := asks(t, signInServed); holder.Session != session || holder.Epoch != epoch || epoch == 0 || holder.State != notify.StateLive {
			t.Fatalf("the holder = %+v; want %s live with the epoch %d of its claim", holder, session, epoch)
		}
		contextID, err := rigSessionScope(r.project).ContextID(session)
		if err != nil {
			t.Fatal(err)
		}
		live, err := native.SessionLiveSubject(session, contextID)
		if err != nil {
			t.Fatal(err)
		}
		pushes, err := r.admin.SubscribeSync(live)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.admin.Flush(); err != nil {
			t.Fatal(err)
		}
		for attempt := range 2 {
			if taken, err := publish(record.AfterRefusals(first, 1)); err != nil || taken != (notify.Published{Holder: session, Epoch: epoch}) {
				t.Fatalf("send %d under the next id = %+v, %v; want it delivered to %s with the epoch %d", attempt+1, taken, err, session, epoch)
			}
			r.wantStored(t, fmt.Sprintf("after send %d under the next id", attempt+1), text, 0, 1)
		}
		push, err := pushes.NextMsg(5 * time.Second)
		if err != nil {
			t.Fatalf("%s hears of no message: %v", session, err)
		}
		if told, err := native.DecodeRolePush(push.Data); err != nil || told.Role != signInServed || told.HolderEpoch != epoch {
			t.Fatalf("%s hears %+v, %v; want its role with the epoch %d", session, told, err, epoch)
		}
		held := native.HeldRole{Role: signInServed, Project: r.project, HolderEpoch: epoch}
		request, err := native.EncodeRoleCatchupRequest(native.RoleCatchupRequest{HeldRole: held})
		if err != nil {
			t.Fatal(err)
		}
		page, err := native.DecodeRoleCatchupAnswer(r.calls(t, session, native.RoleCallVerbCatchup, request))
		if err != nil || page.Result != native.RoleCatchupResultPage || len(page.Copies) != 1 || !strings.Contains(page.Copies[0].Body, text) {
			t.Fatalf("%s reads %+v, %v; want a page with the one message", session, page, err)
		}
		request, err = native.EncodeRoleReceiptRequest(native.RoleReceiptRequest{HeldRole: held, Copy: page.Copies[0].Copy, Seq: page.Copies[0].Seq})
		if err != nil {
			t.Fatal(err)
		}
		if done, err := native.DecodeRoleEndAnswer(r.calls(t, session, native.RoleCallVerbReceipt, request)); err != nil || done.Result != native.RoleEndResultDone {
			t.Fatalf("the receipt of %s is answered %+v, %v; want it done", session, done, err)
		}
		r.wantStored(t, "after the receipt", text, 0, 0)
	})
	t.Run("the question who holds the controller's role, and the start that asks it", func(t *testing.T) {
		if nobody := asks(t, controller); nobody.Session != "" || nobody.Epoch != 0 {
			t.Fatalf("before any claim the holder = %+v, want nobody", nobody)
		}
		session, epoch := r.claims(t, controller)
		want := notify.Holder{Session: session, State: notify.StateLive, Epoch: epoch, Side: notify.RoleService}
		if holder := asks(t, controller); holder != want {
			t.Fatalf("the holder = %+v, want %+v", holder, want)
		}
		if said := starts(t); !strings.Contains(said, `"role service: it said who holds the controller's role","holder":"`+session+`"`) {
			t.Fatalf("the start logged %q, want the line that names %s as the holder of the controller's role", said, session)
		}
	})

	r.givesTheRoleRightsOfItsOwnProjectAlone(t)
}
