package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/rolecaller"
	"github.com/sjawhar/envoy/topology"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	signInServed      = "legion-capture-capture-1-architect"
	signInRoleService = "system:serviceaccount:legion-example:envoy-role-service"
	signInShared      = "the-token-that-every-caller-shares"
)

type realServiceRig struct {
	*signInRig
	holders int
}

func newRealServiceRig(t *testing.T) *realServiceRig {
	t.Helper()
	return newRealServiceRigFor(t, signInProject, nil, signInServed)
}

func newRealServiceRigFor(t *testing.T, project string, broker *ciphertest.Rig, served ...string) *realServiceRig {
	t.Helper()
	r := &realServiceRig{signInRig: newSignInRig(t, project, "role-service/-/*="+signInRoleService, "role-storage/-/*="+signInRoleService)}
	r.hub.ProvisionRoleStores(t, r.admin, project, served...)
	row, err := os.ReadFile("testdata/role-service-daemon-row.json")
	if err != nil {
		t.Fatal(err)
	}
	row = []byte(strings.NewReplacer(signInProject, project, signInToken, strings.ToLower(project)).Replace(string(row)))
	binary := testbuild.EnvoyBinary(t, "./cmd/role-service")
	free, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("find a free port for the role service: %v", err)
	}
	address := free.Addr().String()
	_ = free.Close()
	service := exec.CommandContext(t.Context(), binary)
	logs := &syncBuffer{}
	service.Stdout, service.Stderr = logs, logs
	service.Env = []string{
		"NATS_URLS=" + r.hub.URL(), natscred.ServiceTokenFileEnvVar + "=" + r.token(t, signInRoleService),
		"ENVOY_ROLE_LISTEN_ADDR=" + address,
		"ENVOY_ROLE_TRUSTED_SCOPES=[" + string(row) + "]",
	}
	if err := service.Start(); err != nil {
		t.Fatalf("start the role service: %v", err)
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_ = service.Wait()
	}()
	t.Cleanup(func() {
		_ = service.Process.Kill()
		<-ended
		if t.Failed() {
			t.Logf("the role service logged:\n%s\nthe auth service logged:\n%s", logs, r.hub.ServiceLog())
		}
	})
	env := []string{"ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION=1"}
	if broker != nil {
		env = append(env, "ENVOY_API_TOKEN="+signInShared, "ENVOY_AGENT_SECRETS_URL="+broker.URL,
			"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="+tokenFile(t, broker.ListenerToken), "ENVOY_PUBLIC_URL=http://127.0.0.1:"+strconv.Itoa(r.port))
	}
	r.startListener(t, env...)
	if broker != nil {
		r.listener.bearer = signInShared
	}
	client := &http.Client{Timeout: 5 * time.Second}
	testwait.Eventually(t, "the role service to be ready", func() bool {
		select {
		case <-ended:
			t.Fatalf("the role service ended before it was ready: %v", service.ProcessState)
		default:
		}
		response, err := client.Get("http://" + address + "/readyz")
		if err != nil {
			return false
		}
		_ = response.Body.Close()
		return response.StatusCode == http.StatusOK
	})
	return r
}

func (r *realServiceRig) holds(t *testing.T, role string) string {
	t.Helper()
	session, _ := r.claimsAtTheListener(t, role)
	return session
}

func (r *realServiceRig) claimsAtTheListener(t *testing.T, role string) (session string, epoch uint64) {
	t.Helper()
	r.holders++
	session = "ses_holder_" + strconv.Itoa(r.holders)
	if _, err := r.admin.Subscribe(idleRigDeliverSubjectPrefix+session, func(msg *nats.Msg) { _ = msg.Respond([]byte(idleRigRelayDone)) }); err != nil {
		t.Fatal(err)
	}
	if err := r.admin.Flush(); err != nil {
		t.Fatal(err)
	}
	var claimed struct {
		HolderEpoch uint64 `json:"holder_epoch"`
	}
	for _, call := range []struct {
		path string
		body map[string]any
	}{
		{"/v1/interests/subscribe", map[string]any{"session_id": session, "topics": []string{}, "self_subscribed": true, "delivery": map[string]any{"consumer": true, "epoch": "epoch-1"}}},
		{"/v1/roles/set", map[string]any{"session_id": session, "role": role}},
	} {
		status, body := r.listener.call(call.path, call.body)
		if err := json.Unmarshal([]byte(body), &claimed); status != http.StatusOK || err != nil {
			t.Fatalf("%s of %s = %d %s, %v", call.path, session, status, body, err)
		}
	}
	if claimed.HolderEpoch == 0 {
		t.Fatalf("the claim of %s for %s names no epoch", session, role)
	}
	return session, claimed.HolderEpoch
}

func (r *realServiceRig) callerOf(t *testing.T, session string) (scope native.CanonicalScope, contextID string) {
	t.Helper()
	scope = native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{r.project}, Owner: "owner-1", OnBehalfOf: "person:ada@example.com"}
	contextID, err := scope.ContextID(session)
	if err != nil {
		t.Fatal(err)
	}
	return scope, contextID
}

func (r *realServiceRig) calls(t *testing.T, session, verb string, request []byte) []byte {
	t.Helper()
	scope, contextID := r.callerOf(t, session)
	subject, err := native.RoleCallSubject(verb, session, contextID)
	if err != nil {
		t.Fatal(err)
	}
	replies, err := native.RoleServiceReplyPrefix(native.RoleCallerSession, session, contextID)
	if err != nil {
		t.Fatal(err)
	}
	authority, err := native.EncodeRoleRequestAuthority(native.RoleRequestAuthority{Scope: &scope})
	if err != nil {
		t.Fatal(err)
	}
	answers, err := r.admin.SubscribeSync(replies + "." + verb)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = answers.Unsubscribe() }()
	var said []byte
	testwait.Eventually(t, "the role service to answer the "+verb+" of "+session, func() bool {
		if err := r.admin.PublishMsg(&nats.Msg{Subject: subject, Reply: answers.Subject, Header: nats.Header{rolecaller.AuthorityHeader: {string(authority)}}, Data: request}); err != nil {
			t.Fatal(err)
		}
		message, err := answers.NextMsg(2 * time.Second)
		if err != nil {
			return false
		}
		said = message.Data
		return true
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

func (r *realServiceRig) silences(t *testing.T, role, session string) {
	t.Helper()
	stores, err := r.admin.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	envoybustest.AgeRegistration(t, stores, session, 10*time.Minute)
	listener := notify.New(r.listener.url, r.listener.bearer)
	testwait.Eventually(t, "the listener to call "+session+" unresponsive", func() bool {
		holder, err := listener.RoleHolder(t.Context(), role)
		if err != nil {
			t.Fatal(err)
		}
		return holder.Session == session && holder.State == notify.StateUnresponsive
	})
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

func TestAMessageSentAgainTheOtherWayReachesItsHolderOnce(t *testing.T) {
	t.Parallel()
	broker := newBrokerRig(t)
	roleOf := func(issue int) string {
		project := strings.ToLower(ciphertest.ExchangeProject)
		return fmt.Sprintf("legion-%s-%s-%d-implementer", project, project, issue)
	}
	served := map[bool]string{true: roleOf(101), false: roleOf(102)}
	r := newRealServiceRigFor(t, ciphertest.ExchangeProject, broker, served[true], served[false])
	conn := r.daemon(t, tokenAccount, true)
	service, err := notify.NewRoleService(r.project, func() *nats.Conn { return conn })
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{Project: r.project, EnvoyURL: r.listener.url, Runtime: config.Runtime{Name: "kubernetes",
		Kubernetes: &config.Kubernetes{AgentSecrets: &config.AgentSecretsConfig{ExchangeAudience: "https://broker.example"}}}}
	getenv := getenvOf(map[string]string{cipherclient.BrokerURLVar: broker.URL, cipherclient.IdentityVar: cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar: tokenFile(t, broker.MintSubjectToken(t, ciphertest.DaemonExchangeAccount, "the-daemons-pod"))})
	settled, err := settleCredentials(t.Context(), cfg, "", "", contractDeclarationEvery, getenv, quietLogger())
	if err != nil {
		t.Fatalf("settle the credentials of a daemon with a broker token: %v", err)
	}
	pool := isolatedOutboxPool(t)
	sendsBothWays := func(t *testing.T, credential listenerCredential, serviceFirst bool, role, session, text, key string, listener, mailbox int) {
		t.Helper()
		sends := r.daemonCalls(t, native.RoleSendVerb)
		ways := []plan{{listener: credential, roleService: service}, {listener: credential}}
		if !serviceFirst {
			slices.Reverse(ways)
		}
		for attempt, way := range ways {
			taken, err := way.roles(r.listener.url, pool, quietLogger()).Publish(t.Context(), notify.RoleTopicPrefix+role, text, map[string]string{"kind": "example"}, key)
			if err != nil || taken.Kept || taken.Holder != session {
				t.Fatalf("attempt %d = %+v, %v; want the message with %s", attempt+1, taken, err, session)
			}
			r.wantStored(t, fmt.Sprintf("after attempt %d", attempt+1), text, listener, mailbox)
			want := 0
			if way.roleService != nil {
				want = 1
			}
			if sent := len(sends()); sent != want {
				t.Fatalf("attempt %d sent the role service %d messages, want %d", attempt+1, sent, want)
			}
		}
	}
	for serviceFirst, role := range served {
		t.Run(fmt.Sprintf("a role that the service serves, first to the role service: %t", serviceFirst), func(t *testing.T) {
			session, epoch := r.claims(t, role)
			text := "words for " + role
			sendsBothWays(t, settled.listener, serviceFirst, role, session, text, "legion-outbox:"+role, 0, 1)
			request, err := native.EncodeRoleCatchupRequest(native.RoleCatchupRequest{HeldRole: native.HeldRole{Role: role, Project: r.project, HolderEpoch: epoch}})
			if err != nil {
				t.Fatal(err)
			}
			page, err := native.DecodeRoleCatchupAnswer(r.calls(t, session, native.RoleCallVerbCatchup, request))
			if err != nil || page.Result != native.RoleCatchupResultPage || len(page.Copies) != 1 || !strings.Contains(page.Copies[0].Body, text) {
				t.Fatalf("%s reads %+v, %v; want a page with the one message", session, page, err)
			}
		})
	}
	issue := 0
	for token, credential := range map[string]listenerCredential{"the shared token": {bearer: signInShared}, "the daemon's broker token": settled.listener} {
		for _, serviceFirst := range []bool{true, false} {
			issue++
			role := roleOf(issue)
			key := fmt.Sprintf("legion-outbox:%d:1", issue)
			t.Run(fmt.Sprintf("%s at the listener, first to the role service: %t", token, serviceFirst), func(t *testing.T) {
				session, text := r.holds(t, role), "words for "+role
				hears, err := r.admin.SubscribeSync(idleRigDeliverSubjectPrefix + session)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = hears.Unsubscribe() })
				if err := r.admin.Flush(); err != nil {
					t.Fatal(err)
				}
				sendsBothWays(t, credential, serviceFirst, role, session, text, key, 1, 0)
				const last = "words that come after both attempts"
				if taken, err := (plan{listener: credential}).roles(r.listener.url, pool, quietLogger()).Publish(t.Context(), notify.RoleTopicPrefix+role, last, map[string]string{"kind": "example"}, key+":last"); err != nil || taken.Holder != session {
					t.Fatalf("the last message = %+v, %v; want it with %s", taken, err, session)
				}
				copies, message := 0, &nats.Msg{}
				for !strings.Contains(string(message.Data), last) {
					if message, err = hears.NextMsg(30 * time.Second); err != nil {
						t.Fatalf("%s hears the message %d times, and not the last one: %v", session, copies, err)
					}
					if strings.Contains(string(message.Data), text) {
						copies++
					}
				}
				if copies != 1 {
					t.Fatalf("%s hears the message %d times, want once", session, copies)
				}
			})
		}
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
	r := newRealServiceRigFor(t, "LEGION", nil, role)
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
		session := r.holds(t, role("implementer"))
		if taken, err := send(t, service, role("implementer")); err != nil || taken.Kept || taken.Holder != session {
			t.Fatalf("the send = %+v, %v; want it delivered to %s", taken, err, session)
		}
		r.wantStored(t, "after the send", "words for "+role("implementer"), 1, 0)
	})
	t.Run("a role that nobody holds", func(t *testing.T) {
		taken, err := send(t, service, role("tester"))
		wantNobodyHolds(t, taken, err)
		r.wantStored(t, "after the refusal", "words for "+role("tester"), 0, 0)
	})
	t.Run("a role whose holder is unresponsive", func(t *testing.T) {
		r.silences(t, role("reviewer"), r.holds(t, role("reviewer")))
		if taken, err := send(t, service, role("reviewer")); !errors.Is(err, notify.ErrHolderUnresponsive) {
			t.Fatalf("the send = %+v, %v; want a refusal that names its unresponsive holder", taken, err)
		}
		r.wantStored(t, "after the refusal", "words for "+role("reviewer"), 0, 0)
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
		_, contextID := r.callerOf(t, session)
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
	t.Run("the question who holds a role that the listener serves", func(t *testing.T) {
		if nobody := asks(t, controller); nobody.Session != "" || nobody.Epoch != 0 {
			t.Fatalf("before any claim the holder = %+v, want nobody", nobody)
		}
		session, epoch := r.claimsAtTheListener(t, controller)
		want := notify.Holder{Session: session, State: notify.StateLive, Epoch: epoch, Side: notify.RoleService}
		if holder := asks(t, controller); holder != want {
			t.Fatalf("the holder = %+v, want %+v as the listener has it", holder, want)
		}
		if said := starts(t); !strings.Contains(said, `"role service: it said who holds the controller's role","holder":"`+session+`"`) {
			t.Fatalf("the start logged %q, want the line that names %s as the holder of the controller's role", said, session)
		}
	})

	r.givesTheRoleRightsOfItsOwnProjectAlone(t)

	t.Run("the question who holds a role of a listener that does not run", func(t *testing.T) {
		r.listener.stop()
		var undecided *notify.UndecidedError
		if holder, err := service.RoleHolder(t.Context(), controller); !errors.As(err, &undecided) ||
			undecided.Answer != string(native.LeaseResultUnavailable) || undecided.AfterMS != 5000 {
			t.Fatalf("the holder = %+v, %v; want unavailable for 5 seconds, and not the 60 seconds of a question that the service cannot read", holder, err)
		}
		if said := starts(t); !strings.Contains(said, "role service: it answers, and does not say who holds the controller's role") {
			t.Fatalf("the start logged %q, want the line that the service does not say who holds the controller's role", said)
		}
	})
}
