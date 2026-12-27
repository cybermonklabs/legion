//go:build natslive

package catchup_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// readerLimit is R1's number of readers on each replica.
const readerLimit = 32

// rigSession is the session id every rig's cluster gives a session user; a test takes a context of
// it with newContext.
const rigSession = "ses_catchup_rig"

// queuedReplies is the operator's reply prefix of the requests a test writes into the queue itself
// (rig.queue), under its _INBOX_envoy. prefix, which the answering identity publishes on: the queue's
// runs answer it, and no endpoint's reply check sees it.
const queuedReplies = "_INBOX_envoy.operator.catchup-test.queued"

// newContext is a fresh context id: 64 lowercase hexadecimal characters, the form of a SHA-256.
func newContext() string { return id.New() + id.New() }

// newRequestID is a fresh request id: 128 random bits as 32 lowercase hexadecimal characters.
func newRequestID() string { return id.New() }

// newChangeID is a fresh change id, of a request id's form, kept by every retry of its change.
func newChangeID() string { return id.New() }

// own is an own-mailbox catch-up request under requestID from the cursor mailboxSeq.
func own(requestID string, mailboxSeq uint64) listenerwire.CatchupCatchupRequest {
	return listenerwire.CatchupCatchupRequest{RequestID: requestID, MailboxSeq: &mailboxSeq}
}

// merged is a merged-view catch-up request under requestID from the cursor readSeq, which counts in
// the mailbox stream identity identity.
func merged(requestID, identity string, readSeq uint64) listenerwire.CatchupCatchupRequest {
	return listenerwire.CatchupCatchupRequest{RequestID: requestID, MailboxStreamID: identity, ReadSeq: &readSeq}
}

// rig is a catch-up cluster with every store the service reads, made from their declarations, the
// role service's bucket of role leases holding one lease, which the service never reads or writes,
// so a rig fails its test when that bucket's stream ends the test with another first or last
// sequence or message count than the lease left it, a writer of stored state (catchuptest.Writer),
// and the operator's connection, on which the test reads the stores and takes the answers of the
// requests it writes into the queue itself.
type rig struct {
	t        *testing.T
	cluster  *testnats.CatchupCluster
	writer   *catchuptest.Writer
	operator *natsgo.Conn
	js       jetstream.JetStream
	// queued records each answer on queuedReplies, in arrival order.
	queued *recorder[queuedAnswer]
	// replicas is every replica the rig started, shared by each rig on makes of it.
	replicas *replicaSet
}

// replicaSet is the replicas a rig started, in the order it started them.
type replicaSet struct {
	mu  sync.Mutex
	all []*replica
}

// awaitOwed waits until each oldest-owed observation that a tail check of the replicas started has
// ended (catchup.OwedObservationsRunning). A tail check is answered before its observation reads
// the context's position and mailboxes, so a test that writes one of them, answers their reads or
// counts read misses after the check would otherwise meet those reads.
func (s *replicaSet) awaitOwed(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	replicas := slices.Clone(s.all)
	s.mu.Unlock()
	testwait.Until(t, "the tail checks' oldest-owed observations to end", func() (int64, bool) {
		var running int64
		for _, p := range replicas {
			n, _ := catchup.OwedObservationsRunning(p.service)
			running += n
		}
		return running, running == 0
	})
}

// membersAlike waits until every member of r's cluster holds stream as its leader does
// (testnats.Cluster.AwaitMembersAlike), so no consumer delivers a message that has left it.
func (r *rig) membersAlike(stream string) {
	r.t.Helper()
	r.cluster.AwaitMembersAlike(r.t, r.js, testnats.CatchupStoreAccount, stream)
}

// purge purges stream as opt selects, and returns once no member holds a message that left
// (membersAlike).
func (r *rig) purge(stream string, opt jetstream.StreamPurgeOpt) {
	r.t.Helper()
	handle, err := r.js.Stream(testnats.Context(r.t), stream)
	if err != nil {
		r.t.Fatalf("read %s: %v", stream, err)
	}
	if err := handle.Purge(testnats.Context(r.t), opt); err != nil {
		r.t.Fatalf("purge %s: %v", stream, err)
	}
	r.membersAlike(stream)
}

// rigConfig is what a rig holds beyond its defaults.
type rigConfig struct {
	// responseThreshold is the session export's response threshold, responseThreshold when zero.
	responseThreshold time.Duration
	// daemonTokens are the Legion project tokens each given a daemon user in the store account.
	daemonTokens []string
	// dispatchIdentities are Dispatch's identities, each a machine id in the listener's spelling
	// (bus.ListenerSpelling), each given a Dispatch user in the store account.
	dispatchIdentities []string
	// sessions are the sessions given a session user in the session account beside rigSession.
	sessions []string
	bound    []testnats.SessionContext
	// store, when not nil, changes each store's declaration before it is made.
	store func(store *topology.Store)
	// storeRoom is the room, in bytes, the cluster's stores need free under /dev/shm, as the
	// sampling measured it for the test (testnats.CatchupClusterConfig.StoreRoom); 0 for a test it
	// did not measure, which states the largest measured room.
	storeRoom uint64
	// memberProcesses runs each member as an OS process of its own, so a test can kill one
	// (testnats.CatchupCluster.KillMemberProcess); the cluster then has no Servers.
	memberProcesses bool
}

// queuedAnswer is an answer to a request the test wrote into the queue: the reply subject it came
// on and its body.
type queuedAnswer struct {
	subject string
	body    listenerwire.CatchupCatchupAnswer
	err     error
}

func newRig(t *testing.T, config rigConfig) *rig {
	t.Helper()
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{
		ResponseThreshold:  cmp.Or(config.responseThreshold, responseThreshold),
		DaemonTokens:       config.daemonTokens,
		DispatchIdentities: config.dispatchIdentities,
		SessionIDs:         append([]string{rigSession}, config.sessions...),
		SessionContexts:    config.bound,
		StoreRoom:          config.storeRoom,
		MemberProcesses:    config.memberProcesses,
	})
	stores := catchuptest.Stores()
	for i := range stores {
		if config.store != nil {
			config.store(&stores[i])
		}
	}
	catchuptest.CreateAll(t, cluster, append(stores, catchuptest.RoleLeases())...)
	operator := cluster.Connect(t, 0, cluster.Operator, natsgo.CustomInboxPrefix(natsgrant.OperatorInbox))
	js, err := jetstream.New(operator, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the operator's JetStream: %v", err)
	}
	if _, err := js.Publish(testnats.Context(t), "$KV."+catchuptest.RoleLeasesBucket+".role.lease", []byte("held")); err != nil {
		t.Fatalf("store a role lease: %v", err)
	}
	r := &rig{t: t, cluster: cluster, writer: catchuptest.NewWriter(t, cluster), operator: operator, js: js, queued: &recorder[queuedAnswer]{}, replicas: &replicaSet{}}
	// Registered after the cluster's and the operator's cleanups, so it runs before they stop what
	// it reads, and after every cleanup the test registers, its replicas' stops among them.
	leased := r.roleLeases()
	t.Cleanup(func() {
		if state := r.roleLeases(); state != leased {
			t.Errorf("the role leases' stream moved from %+v, where the rig left it after its lease, to %+v", leased, state)
		}
	})
	if _, err := operator.Subscribe(queuedReplies+".>", func(msg *natsgo.Msg) {
		body, err := listenerwire.DecodeCatchup[listenerwire.CatchupCatchupAnswer](msg.Data)
		r.queued.add(queuedAnswer{subject: msg.Subject, body: body, err: err})
	}); err != nil {
		t.Fatalf("subscribe to the queued requests' answers: %v", err)
	}
	if err := operator.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the operator's subscription: %v", err)
	}
	return r
}

// replica is one catch-up replica a rig started. Its storage connection reaches the cluster through
// a proxy of its own, its answering connection through a second proxy in front of that one
// (Hooks.AnswerURLs), and its pinned connection through a third (Hooks.PinnedURLs). proxy records
// every publish of the storage and answering connections, and pinned every one of the pinned
// connection; a cut of proxy cuts the answering connection too, and a cut of answer that one
// alone. A replica whose config is direct has none of the three.
type replica struct {
	name string
	// member is the cluster member the replica's connections reach.
	member  int
	proxy   *testnats.Proxy
	pinned  *testnats.Proxy
	answer  *testnats.Proxy
	service *catchup.Service
	// slotRun is the run of the replica's slot clock where the rig gave it one, its config naming
	// none: the clock stands still but where cover steps it, so the replica covers no rate slot,
	// and gets no stored read, until a test covers it.
	slotRun *catchuptest.RunClock

	mu sync.Mutex
	// published is every subject the replica published on through proxy so far, and
	// pinnedPublished every one through pinned, each in order.
	published, pinnedPublished []string
}

// replicaConfig is what a replica runs with beyond the cluster's environment.
type replicaConfig struct {
	hooks catchup.Hooks
	// slots are the replica's rate slots' hooks, its slot clock among them.
	slots catchup.SlotHooks
	// step is the replica's reader of Dispatch's native removal step, catchuptest.StepOn when nil.
	step catchup.DispatchStep
	// now is the replica's clock, time.Now when nil.
	now func() time.Time
	// histories is the replica's reader of the sessions' verified transition histories, a fresh
	// catchuptest.Histories when nil.
	histories catchup.ProfileHistory
	chain     catchup.ChainReader
	noChain   bool
	// sweepWatermarks is the replica's reader of role mailbox subjects' sweep watermarks, none
	// when nil.
	sweepWatermarks catchup.SweepWatermarkReader
	// logger takes the replica's lines, slog.Default() when nil.
	logger *slog.Logger
	// env is more of the program's environment, after the rig's.
	env []string
	// responseThreshold is the replica's R where its cluster's export shortens R below what New
	// allows; zero keeps the settings'.
	responseThreshold time.Duration
	// hubGate makes the replica's hub gate, bus.NewHubGate when nil.
	hubGate bus.HubGateMaker
	// passEvery is how often the replica's own collection starts a pass, collectionEvery when zero.
	passEvery time.Duration
	// announce, when not nil, is called with the replica's proxies before it starts, so a test
	// sets the build each of its connections first reads (testnats.Proxy.AnnounceBuild).
	announce  func(p *replica)
	configure func(*catchup.Config)
	direct    bool
}

// start starts a replica named name whose connections reach member through proxies of their own,
// or with no proxy where config is direct, and returns once it serves its endpoints and every
// member holds the interest of each.
func (r *rig) start(name string, member int, config replicaConfig) *replica {
	r.t.Helper()
	p := r.made(name, member, config)
	catchuptest.StartService(r.t, r.cluster, p.service)
	return p
}

// awaitHeld waits for hold to hold what the call that ends with ended sends, and fails t with the
// call's own end where it ends before, as a step whose wait for a landing timed out does.
func awaitHeld(t *testing.T, what string, hold *testnats.Withheld, ended <-chan error) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, what, "the call that sends it", ended, func() (bool, bool) {
		select {
		case <-hold.Held():
			return true, true
		default:
			return false, false
		}
	})
}

// standDown stops the endpoints of p, a replica that start started, and returns once the servers
// send it no request: its own member has read the end of its subscriptions, and, where that member
// lists no other replica's, no other member routes a request there. A request sent sooner can still
// reach p, which answers it unavailable.
func (r *rig) standDown(p *replica) {
	r.t.Helper()
	catchup.StopContextEndpointsForTest(p.service)
	if err := catchup.FlushForTest(testnats.Context(r.t), p.service); err != nil {
		r.t.Fatalf("flush the connections of replica %s: %v", p.name, err)
	}
	endpoints := catchuptest.EndpointSubjects()
	if slices.ContainsFunc(listedSubscriptions(r.t, r.cluster, p.member), func(sub listedSubscription) bool { return slices.Contains(endpoints, sub.Subject) }) {
		return
	}
	r.cluster.AwaitNoRoutedInterest(r.t, p.member, testnats.CatchupStoreAccount, endpoints...)
}

// launch starts a replica as start does, and returns once its Start returns, whether it then
// serves or not.
func (r *rig) launch(name string, member int, config replicaConfig) *replica {
	r.t.Helper()
	p := r.made(name, member, config)
	if err := p.service.Start(testnats.Context(r.t)); err != nil {
		r.t.Fatalf("start the replica %s: %v", name, err)
	}
	return p
}

// made is a replica named name, not yet started, whose connections reach member through proxies
// of their own, or with no proxy where config is direct.
func (r *rig) made(name string, member int, config replicaConfig) *replica {
	r.t.Helper()
	url := r.cluster.URLs()[member]
	var proxy, pinned, answer *testnats.Proxy
	if config.direct {
		if config.announce != nil || config.hooks.PinnedURLs != nil || config.hooks.AnswerURLs != nil || config.hooks.SendingURLs != nil ||
			slices.ContainsFunc(config.env, func(setting string) bool { return strings.HasPrefix(setting, catchup.NATSURLsSetting+"=") }) {
			r.t.Fatalf("replica %s is direct, and its config also says what its connections dial or read through a proxy", name)
		}
	} else {
		proxy = testnats.StartProxy(r.t, url, testnats.ProxyRecordSubjects())
		pinned = testnats.StartProxy(r.t, url, testnats.ProxyRecordSubjects())
		answer = testnats.StartProxy(r.t, proxy.URL())
		url = proxy.URL()
		config.hooks.PinnedURLs = []string{pinned.URL()}
		config.hooks.AnswerURLs = []string{answer.URL()}
		if config.hooks.SendingURLs == nil {
			config.hooks.SendingURLs = []string{answer.URL()}
		}
	}
	var slotRun *catchuptest.RunClock
	if config.slots.Clock == nil {
		slotRun = catchuptest.NewRunClock()
		config.slots.Clock = slotRun.Clock(1)
	}
	env := append([]string{catchup.NATSURLsSetting + "=" + url}, config.env...)
	service := catchuptest.NewWith(r.t, r.cluster, func(c *catchup.Config) {
		c.Logger = config.logger
		if config.chain != nil {
			c.Chain = config.chain
		}
		if config.noChain {
			c.Chain = nil
		}
		if config.histories != nil {
			c.ProfileHistory = config.histories
		}
		c.SweepWatermarks = config.sweepWatermarks
		if config.hubGate != nil {
			c.HubGate = config.hubGate
		}
		catchup.SetHooks(c, config.hooks)
		if config.now != nil {
			catchup.SetClock(c, config.now)
		}
		catchup.SetSlotHooks(c, config.slots)
		if config.configure != nil {
			config.configure(c)
		}
		if config.step != nil {
			c.Step = config.step
		}
	}, env...)
	if config.responseThreshold != 0 {
		catchup.SetResponseThresholdForTest(service, config.responseThreshold)
	}
	if config.passEvery != 0 {
		catchup.SetPassEveryForTest(service, config.passEvery)
	}
	p := &replica{name: name, member: member, proxy: proxy, pinned: pinned, answer: answer, service: service, slotRun: slotRun}
	if config.announce != nil {
		config.announce(p)
	}
	r.replicas.mu.Lock()
	r.replicas.all = append(r.replicas.all, p)
	r.replicas.mu.Unlock()
	return p
}

// proxies is every proxy of every replica the rig started. It fails the test where one is direct,
// since a cut of the rest would leave that one connected.
func (r *rig) proxies() []*testnats.Proxy {
	r.t.Helper()
	r.replicas.mu.Lock()
	defer r.replicas.mu.Unlock()
	var proxies []*testnats.Proxy
	for _, p := range r.replicas.all {
		if p.proxy == nil {
			r.t.Fatalf("replica %s is direct: it has no proxies", p.name)
		}
		proxies = append(proxies, p.proxy, p.pinned, p.answer)
	}
	return proxies
}

// cover steps p's slot clock, the one the rig gave it, until p covers its share of the rate slots,
// and returns once every member holds the interest of each stored-read subject, so a stored read
// through any member reaches a replica that covers a slot (catchuptest.Cover).
func (r *rig) cover(p *replica) {
	r.t.Helper()
	if p.slotRun == nil {
		r.t.Fatalf("replica %s runs its rate slots on a clock of its test's, which the test steps", p.name)
	}
	catchuptest.Cover(r.t, r.cluster, p.service, p.slotRun)
}

// on is r for the subtest t: its waits fail t, and its writer is a connection of t's own.
func (r *rig) on(t *testing.T) *rig {
	t.Helper()
	sub := *r
	sub.t = t
	sub.writer = catchuptest.NewWriter(t, r.cluster)
	return &sub
}

// subjects is every subject the replica published on its answering and storage connections so far,
// in the order its proxy read them.
func (p *replica) subjects(t *testing.T) []string {
	t.Helper()
	if p.proxy == nil {
		t.Fatalf("replica %s is direct: no proxy records what it publishes", p.name)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.published = append(p.published, p.proxy.TakeSubjects(t)...)
	return slices.Clone(p.published)
}

// pinnedSubjects is every subject the replica published on its pinned connection so far, in the
// order its proxy read them.
func (p *replica) pinnedSubjects(t *testing.T) []string {
	t.Helper()
	if p.pinned == nil {
		t.Fatalf("replica %s is direct: no proxy records what it publishes", p.name)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pinnedPublished = append(p.pinnedPublished, p.pinned.TakeSubjects(t)...)
	return slices.Clone(p.pinnedPublished)
}

// count counts the publishes of subject among the replica's subjects so far, on all its
// connections.
func (p *replica) count(t *testing.T, subject string) int {
	t.Helper()
	n := 0
	for _, published := range slices.Concat(p.subjects(t), p.pinnedSubjects(t)) {
		if published == subject {
			n++
		}
	}
	return n
}

// queue writes a request of sid's context ctx into the queue as the endpoint stores one, received
// now, whose answer comes to the operator on queuedReplies, and returns its reply subject.
func (r *rig) queue(sid, ctx string, request listenerwire.CatchupCatchupRequest) string {
	r.t.Helper()
	reply := queuedReplies + "." + request.RequestID
	r.writer.QueuedRequest(listenerwire.CatchupQueuedRequest{SessionID: sid, ContextID: ctx, Request: &request, ReplySubject: reply, ReceivedAt: time.Now()})
	return reply
}

// register writes a registration record of session sid's context ctx that sees
// catchuptest.CopyProject and accepts topics, with the pair a registration keeps: ENVOY_MAILBOXES'
// identity and tail, and the time now, and the registration_stream of ENVOY_NOTIFICATIONS'
// identity now. It returns the record's sequence. A context a test checks the tail of is
// registered so, since the tail check answers a context with no record unknown.
func (r *rig) register(sid, ctx string, topics ...string) uint64 {
	r.t.Helper()
	return r.writer.ContextRecord(listenerwire.CatchupContextRecord{
		SessionID:       sid,
		ContextID:       ctx,
		Kind:            listenerwire.CatchupContextRegistration,
		Change:          newChangeID(),
		Scope:           "person",
		Projects:        []string{catchuptest.CopyProject},
		Topics:          append([]string{}, topics...),
		MailboxStreamID: r.writer.MailboxIdentity(),
		TailSeq:         r.writer.MailboxTail(),
		TailAt:          time.Now(),
	})
}

func (r *rig) registerContext(sid string, topics ...string) (string, uint64) {
	r.t.Helper()
	cid, err := native.ContextID(sid, "person", false, []string{catchuptest.CopyProject})
	if err != nil {
		r.t.Fatal(err)
	}
	return cid, r.register(sid, cid, topics...)
}

func (r *rig) ownContext() string {
	r.t.Helper()
	project := "Z" + strings.ToUpper(newRequestID()[:8])
	projects := []string{catchuptest.CopyProject, project}
	cid := catchuptest.ContextID(r.t, rigSession, projects...)
	r.writer.ContextRecord(listenerwire.CatchupContextRecord{
		SessionID: rigSession, ContextID: cid, Kind: listenerwire.CatchupContextRegistration,
		Change: newChangeID(), Scope: native.ProjectScopePerson, Projects: projects, Topics: []string{},
		MailboxStreamID: r.writer.MailboxIdentity(), TailSeq: r.writer.MailboxTail(), TailAt: time.Now(),
	})
	return cid
}

// queuedAnswerOf waits for the answer to the queued request requestID.
func (r *rig) queuedAnswerOf(requestID string) listenerwire.CatchupCatchupAnswer {
	r.t.Helper()
	got := waitFor(r.t, "the answer to the queued request "+requestID, r.queued, func(answers []queuedAnswer) (queuedAnswer, bool) {
		for _, a := range answers {
			if a.subject == queuedReplies+"."+requestID {
				return a, true
			}
		}
		return queuedAnswer{}, false
	})
	if got.err != nil {
		r.t.Fatalf("the answer to the queued request %s does not decode: %v", requestID, got.err)
	}
	return got.body
}

// requests is ENVOY_CATCHUP_REQUESTS' information now.
func (r *rig) requests() *jetstream.StreamInfo {
	r.t.Helper()
	return r.streamInfo(topology.CatchupRequestsStream)
}

func (r *rig) streamInfo(name string) *jetstream.StreamInfo {
	r.t.Helper()
	stream, err := testnats.ReadAgain(testnats.Context(r.t), testnats.NewReadLimit(), func(ctx context.Context) (jetstream.Stream, error) {
		return r.js.Stream(ctx, name)
	})
	if err != nil {
		r.t.Fatalf("read %s: %v", name, err)
	}
	return stream.CachedInfo()
}

// roleLeasesLast is the last sequence of the role leases' stream, which the rig made.
func (r *rig) roleLeasesLast() uint64 {
	r.t.Helper()
	return r.roleLeases().last
}

// roleLeasesState is the first and last sequences and the message count of the role leases'
// stream: a write moves the last, and a purge or a delete the first or the count.
type roleLeasesState struct{ first, last, msgs uint64 }

// roleLeases is the role leases' stream's state now.
func (r *rig) roleLeases() roleLeasesState {
	r.t.Helper()
	state := r.streamInfo("KV_" + catchuptest.RoleLeasesBucket).State
	return roleLeasesState{first: state.FirstSeq, last: state.LastSeq, msgs: state.Msgs}
}

// durable is the queue's durable's information now.
func (r *rig) durable() *jetstream.ConsumerInfo {
	r.t.Helper()
	durable, err := r.js.Consumer(testnats.Context(r.t), topology.CatchupRequestsStream, topology.CatchupRequestsDurable)
	if err != nil {
		r.t.Fatalf("read the durable %s: %v", topology.CatchupRequestsDurable, err)
	}
	info, err := durable.Info(testnats.Context(r.t))
	if err != nil {
		r.t.Fatalf("read the durable %s's information: %v", topology.CatchupRequestsDurable, err)
	}
	return info
}

// readers is the names of ENVOY_MAILBOXES' consumers now: the readers that have not been deleted.
func (r *rig) readers() []string {
	r.t.Helper()
	return r.consumers(native.MailboxStream)
}

// consumers is the names of stream's consumers now.
func (r *rig) consumers(stream string) []string {
	r.t.Helper()
	handle, err := r.js.Stream(testnats.Context(r.t), stream)
	if err != nil {
		r.t.Fatalf("read %s: %v", stream, err)
	}
	var names []string
	lister := handle.ConsumerNames(testnats.Context(r.t))
	for name := range lister.Name() {
		names = append(names, name)
	}
	if err := lister.Err(); err != nil {
		r.t.Fatalf("list %s's consumers: %v", stream, err)
	}
	return names
}

// idle waits until the queue holds no request of the rig session's context ctx, so the request a
// test sends next is not refused for an earlier one still on the context's subject: the reply to a
// request comes before its acknowledgement.
func (r *rig) idle(ctx string) {
	r.t.Helper()
	r.idleOf(rigSession, ctx)
}

// idleOf is idle for a context ctx of session sid.
func (r *rig) idleOf(sid, ctx string) {
	r.t.Helper()
	subject := topology.CatchupRequestsSubjectPrefix + sid + "." + ctx
	testwait.Until(r.t, "the context's earlier request to leave the queue", func() (uint64, bool) {
		stream, err := r.js.Stream(testnats.Context(r.t), topology.CatchupRequestsStream)
		if err != nil {
			r.t.Fatalf("read %s: %v", topology.CatchupRequestsStream, err)
		}
		info, err := stream.Info(testnats.Context(r.t), jetstream.WithSubjectFilter(subject))
		if err != nil {
			r.t.Fatalf("read %s's information: %v", topology.CatchupRequestsStream, err)
		}
		held := info.State.Subjects[subject]
		return held, held == 0
	})
}

// storedAt is the time ENVOY_MAILBOXES stored its message seq.
func (r *rig) storedAt(seq uint64) time.Time {
	r.t.Helper()
	stream, err := r.js.Stream(testnats.Context(r.t), native.MailboxStream)
	if err != nil {
		r.t.Fatalf("read %s: %v", native.MailboxStream, err)
	}
	msg, err := stream.GetMsg(testnats.Context(r.t), seq)
	if err != nil {
		r.t.Fatalf("read the message at %d of %s: %v", seq, native.MailboxStream, err)
	}
	return msg.Time
}

// recorder holds what a source adds, in order, and tells a wait of each addition.
type recorder[T any] struct {
	mu      sync.Mutex
	items   []T
	changed chan struct{}
}

func (r *recorder[T]) add(item T) {
	r.mu.Lock()
	r.items = append(r.items, item)
	changed := r.changed
	r.changed = nil
	r.mu.Unlock()
	if changed != nil {
		close(changed)
	}
}

// read is every item so far and the channel the next addition closes.
func (r *recorder[T]) read() ([]T, <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.changed == nil {
		r.changed = make(chan struct{})
	}
	return slices.Clone(r.items), r.changed
}

// all is every item so far.
func (r *recorder[T]) all() []T {
	items, _ := r.read()
	return items
}

// waitFor waits until match finds what it looks for among the items of r, and returns it.
func waitFor[T, V any](t *testing.T, what string, r *recorder[T], match func([]T) (V, bool)) V {
	t.Helper()
	return testwait.UntilChanged(t, what, func() (V, bool, <-chan struct{}) {
		items, changed := r.read()
		found, ok := match(items)
		return found, ok, changed
	})
}

// client is one context of a session, connected through the session account as a native library
// connects: it takes its live subject and its replies in the one order its connection delivers
// them, and sends its catch-up requests through the session account's import, each on a reply
// subject of its own under the context's reply prefix.
type client struct {
	t        *testing.T
	conn     *natsgo.Conn
	sid, ctx string
	live     string
	// catchups is the reply prefix of the client's catch-up attempts, each answered on
	// catchups.<request id>.
	catchups string
	// log is every frame and answer the client received, in the order its connection delivered
	// them.
	log *recorder[delivery]
	// lose, where a test sets it, is a network that loses deliveries: catchUpBy passes over each
	// one it reports true for, as a delivery that never reached the library. It is asked once of
	// each delivery catchUpBy reads, in order.
	lose func(delivery) bool
	// js reads the catch-up queue, in the store account (awaitDequeued).
	js jetstream.JetStream
	// replicas are the rig's, whose observations a tail check leaves running (awaitOwed).
	replicas *replicaSet
}

// delivery is one message a client received: a frame on its live subject, or an answer on the
// reply subject of one of its attempts.
type delivery struct {
	msg *natsgo.Msg
	// requestID is the attempt an answer came for; empty for a frame.
	requestID string
	frame     native.Frame
	answer    listenerwire.CatchupCatchupAnswer
	inherited listenerwire.CatchupInheritedAnswer
	err       error
}

func (d delivery) isFrame() bool { return d.requestID == "" }

// client connects a context ctx of the rig's session to member, and returns once the store account
// holds the interest of its live subject on every member, so a frame reaches it.
func (r *rig) client(member int, ctx string) *client {
	r.t.Helper()
	return r.clientOf(member, rigSession, ctx)
}

// clientOf is client for a context ctx of session sid, one of the rig's sessions.
func (r *rig) clientOf(member int, sid, ctx string) *client {
	r.t.Helper()
	conn := r.cluster.Connect(r.t, member, r.cluster.Session(r.t, sid, ctx))
	live, err := native.SessionLiveSubject(sid, ctx)
	if err != nil {
		r.t.Fatalf("the live subject: %v", err)
	}
	prefix, err := native.SessionReplyPrefix(sid, ctx)
	if err != nil {
		r.t.Fatalf("the reply prefix: %v", err)
	}
	c := &client{t: r.t, conn: conn, sid: sid, ctx: ctx, live: live, catchups: prefix + ".catchup", log: &recorder[delivery]{}, js: r.js, replicas: r.replicas}
	deliveries := make(chan *natsgo.Msg, 8192)
	for _, subject := range []string{live, c.catchups + ".>"} {
		if _, err := conn.ChanSubscribe(subject, deliveries); err != nil {
			r.t.Fatalf("subscribe the client to %s: %v", subject, err)
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for msg := range deliveries {
			c.log.add(c.read(msg))
		}
	}()
	r.t.Cleanup(func() {
		conn.Close()
		close(deliveries)
		<-done
	})
	if err := conn.FlushWithContext(testnats.Context(r.t)); err != nil {
		r.t.Fatalf("flush the client's subscriptions: %v", err)
	}
	r.cluster.AwaitAccountInterest(r.t, testnats.CatchupStoreAccount, live)
	return c
}

// read is msg as a delivery: an answer when it came on an attempt's reply subject, else a frame.
func (c *client) read(msg *natsgo.Msg) delivery {
	if requestID, ok := strings.CutPrefix(msg.Subject, c.catchups+"."); ok {
		if id, inherited := strings.CutPrefix(requestID, "inherited."); inherited {
			answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupInheritedAnswer](msg.Data)
			return delivery{msg: msg, requestID: id, inherited: answer, err: err}
		}
		answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupCatchupAnswer](msg.Data)
		return delivery{msg: msg, requestID: requestID, answer: answer, err: err}
	}
	frame, err := native.DecodeFrame(msg.Header, msg.Data)
	return delivery{msg: msg, frame: frame, err: err}
}

// send sends request as a catch-up request of the client's context, answered on its own reply
// subject, catchups.<request id>.
func (c *client) send(request listenerwire.CatchupCatchupRequest) {
	c.t.Helper()
	c.sendAs(request.RequestID, request)
}

// sendAs is send answered on catchups.<token>, so a test that sends one request id twice tells the
// answers to each send apart: answerOf(token) takes them.
func (c *client) sendAs(token string, request listenerwire.CatchupCatchupRequest) {
	c.t.Helper()
	subject, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbCatchup), c.sid, c.ctx)
	if err != nil {
		c.t.Fatalf("the catch-up subject: %v", err)
	}
	body, err := listenerwire.EncodeCatchup(request)
	if err != nil {
		c.t.Fatalf("encode a catch-up request: %v", err)
	}
	if err := c.conn.PublishRequest(subject, c.catchups+"."+token, body); err != nil {
		c.t.Fatalf("send a catch-up request: %v", err)
	}
	if err := c.conn.FlushWithContext(testnats.Context(c.t)); err != nil {
		c.t.Fatalf("flush a catch-up request: %v", err)
	}
}

// answerOf waits for the first answer to requestID, and returns it with its place in the log.
func (c *client) answerOf(requestID string) (listenerwire.CatchupCatchupAnswer, int) {
	c.t.Helper()
	type found struct {
		answer listenerwire.CatchupCatchupAnswer
		at     int
	}
	got := waitFor(c.t, "the answer to request "+requestID, c.log, func(log []delivery) (found, bool) {
		for i, d := range log {
			if d.requestID == requestID {
				if d.err != nil {
					if kind := d.msg.Header.Get(native.HeaderFrame); kind != "" {
						c.t.Fatalf("a %s frame (Envoy-Frame-Request %s, Nats-Sequence %s) came on the reply subject %s of request %s, where only its answer may come",
							kind, d.msg.Header.Get(native.HeaderFrameRequest), d.msg.Header.Get(native.HeaderNatsSequence), d.msg.Subject, requestID)
					}
					c.t.Fatalf("the answer to request %s does not decode: %v", requestID, d.err)
				}
				return found{d.answer, i}, true
			}
		}
		return found{}, false
	})
	return got.answer, got.at
}

// answersOf is every answer to requestID so far.
func (c *client) answersOf(requestID string) []listenerwire.CatchupCatchupAnswer {
	var answers []listenerwire.CatchupCatchupAnswer
	for _, d := range c.log.all() {
		if d.requestID == requestID {
			answers = append(answers, d.answer)
		}
	}
	return answers
}

// framesOf is every frame of requestID in the log before index end (all of them where end is -1).
func (c *client) framesOf(requestID string, end int) []delivery {
	c.t.Helper()
	log := c.log.all()
	if end >= 0 {
		log = log[:end]
	}
	var frames []delivery
	for _, d := range log {
		if !d.isFrame() {
			continue
		}
		if d.err != nil {
			c.t.Fatalf("a frame on %s does not decode with the contracts' decoder: %v (headers %v)", c.live, d.err, d.msg.Header)
		}
		if d.frame.CatchupRequestID == requestID {
			frames = append(frames, d)
		}
	}
	return frames
}

// tail asks the client's context's tail check. A tail check whose read is inconsistent, or whose
// value has not landed within landing_wait, answers unavailable with a retry interval, which a
// loaded test machine reaches; a library asks again, and so does tail, at most tailRetries times. It
// returns once the check's oldest-owed observation has ended (awaitOwed); askTail does not wait for it.
func (c *client) tail() listenerwire.CatchupTailResult {
	c.t.Helper()
	subject, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbTail), c.sid, c.ctx)
	if err != nil {
		c.t.Fatalf("the tail subject: %v", err)
	}
	for attempt := 0; ; attempt++ {
		requestID := newRequestID()
		body, err := listenerwire.EncodeCatchup(listenerwire.CatchupTailRequest{RequestID: requestID})
		if err != nil {
			c.t.Fatalf("encode a tail request: %v", err)
		}
		msg, err := c.conn.RequestWithContext(testnats.Context(c.t), subject, body)
		if err != nil {
			c.t.Fatalf("ask the tail check: %v", err)
		}
		answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailAnswer](msg.Data)
		if err != nil {
			c.t.Fatalf("the tail answer %q does not decode: %v", msg.Data, err)
		}
		if answer.RequestID == requestID && answer.Refusal != nil && answer.Refusal.Code == listenerwire.CatchupRefusalUnavailable && attempt < tailRetries {
			continue
		}
		if answer.RequestID != requestID || answer.Result == nil {
			c.t.Fatalf("the tail check answered %s for request %s, want its result", msg.Data, requestID)
		}
		c.replicas.awaitOwed(c.t)
		return *answer.Result
	}
}

// tailRetries bounds how many times tail asks again after an unavailable answer.
const tailRetries = 2

// caughtUp is what a client's catch-up following the library's rule ended with.
type caughtUp struct {
	// handled is the mailbox sequence of each frame the client took, in the order it took them.
	handled []uint64
	// cursor is the client's durable cursor at the end: for an own-mailbox catch-up the last frame
	// it took, or where it began; for a merged one the tail of the read that completed, since the
	// view's excluded copies up to it are accounted for.
	cursor uint64
	// result is the result of the attempt that completed.
	result listenerwire.CatchupFramesResult
	// attempts is each attempt's request id, in the order sent.
	attempts []string
}

// catchUp catches the client's context up from cursor as the library does: each attempt is a new
// request id from the durable cursor. It takes a frame only for the pending attempt and only when
// the frame's Nats-Last-Sequence names the frame it took last, or the attempt's start cursor for its
// first; a frame of the pending attempt that does not chain ends the attempt, takes no later answer
// for it, and the client asks again from its durable cursor. A message on the live subject that does
// not decode with the contracts' frame decoder fails the test, as framesOf does, since no library
// can take it. It takes the first answer of the pending attempt's request id: unavailable makes it
// ask again after its retry; a result whose last frame is not the frame it took last, or that ended
// at the read bound, makes it ask again; any other result ends the catch-up. Each answer is waited
// for until the test's deadline, past any R a test sets.
func (c *client) catchUp(cursor uint64) caughtUp {
	c.t.Helper()
	return c.catchUpBy(cursor, false, func(requestID string, from uint64) listenerwire.CatchupCatchupRequest { return own(requestID, from) })
}

// catchUpMerged is catchUp of the client's context's merged view from the cursor readSeq, counted
// in identity: a result that ends the catch-up moves the cursor to the read's tail.
func (c *client) catchUpMerged(identity string, readSeq uint64) caughtUp {
	c.t.Helper()
	return c.catchUpBy(readSeq, true, func(requestID string, from uint64) listenerwire.CatchupCatchupRequest {
		return merged(requestID, identity, from)
	})
}

// catchUpBy is catchUp from cursor with each attempt's request made by request; toTail moves the
// cursor to the tail of the read that ends the catch-up.
func (c *client) catchUpBy(cursor uint64, toTail bool, request func(requestID string, from uint64) listenerwire.CatchupCatchupRequest) caughtUp {
	c.t.Helper()
	out := caughtUp{cursor: cursor}
	from := len(c.log.all())
	for {
		requestID := newRequestID()
		out.attempts = append(out.attempts, requestID)
		start := out.cursor
		c.send(request(requestID, start))
		last := start
		ended := false
		for !ended {
			d := waitFor(c.t, "the next delivery of attempt "+requestID, c.log, func(log []delivery) (delivery, bool) {
				for ; from < len(log); from++ {
					d := log[from]
					if c.lose != nil && c.lose(d) {
						continue
					}
					if d.isFrame() && (d.err != nil || d.frame.Kind == native.FrameKindCatchup && d.frame.CatchupRequestID == requestID) {
						from++
						return d, true
					}
					if d.requestID == requestID {
						from++
						return d, true
					}
				}
				return delivery{}, false
			})
			switch {
			case d.isFrame() && d.err != nil:
				c.t.Fatalf("a frame on %s does not decode with the contracts' decoder: %v (headers %v)", c.live, d.err, d.msg.Header)
			case d.isFrame() && d.frame.LastSequence == last:
				out.handled = append(out.handled, d.frame.Sequence)
				last = d.frame.Sequence
				out.cursor = last
			case d.isFrame():
				// The chain broke: the attempt ends here, and its later frames and its answer are
				// passed over as another attempt's.
				ended = true
			case d.err != nil:
				c.t.Fatalf("the answer to attempt %s does not decode: %v", requestID, d.err)
			case d.answer.Refusal != nil:
				if d.answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || d.answer.Refusal.RetryAfterMs == nil {
					c.t.Fatalf("attempt %s was refused %+v, want unavailable with a retry", requestID, *d.answer.Refusal)
				}
				testwait.Span(c.t, time.Duration(*d.answer.Refusal.RetryAfterMs)*time.Millisecond, "the library waits out an unavailable answer's retry before it asks again")
				ended = true
			case d.answer.Result.LastFrameSeq != last || d.answer.Result.BoundEnded:
				ended = true
			default:
				out.result = *d.answer.Result
				if toTail {
					out.cursor = out.result.TailSeq
				}
				return out
			}
		}
	}
}

// heldRuns holds the runs of every request whose id it holds, at the Started hook, until each is
// released, and counts the runs each replica holds there at once.
type heldRuns struct {
	mu sync.Mutex
	// hold says which requests' runs are held; nil holds every one.
	hold func(listenerwire.CatchupQueuedRequest) bool
	// release is closed to release the run of each request id; releasedAll releases every run.
	release     map[string]chan struct{}
	releasedAll chan struct{}
	// holding is how many runs each replica holds now, and most how many it held at once.
	holding map[string]int
	most    map[string]int
	// started is each request id a replica started, in the order it started them.
	started map[string][]string
	changed *recorder[struct{}]
}

func newHeldRuns(hold func(listenerwire.CatchupQueuedRequest) bool) *heldRuns {
	return &heldRuns{
		hold:        hold,
		release:     map[string]chan struct{}{},
		releasedAll: make(chan struct{}),
		holding:     map[string]int{},
		most:        map[string]int{},
		started:     map[string][]string{},
		changed:     &recorder[struct{}]{},
	}
}

// startedHook is the Started hook of the replica named name.
func (h *heldRuns) startedHook(name string) func(context.Context, listenerwire.CatchupQueuedRequest) {
	return func(ctx context.Context, request listenerwire.CatchupQueuedRequest) {
		id := request.Request.RequestID
		h.mu.Lock()
		h.started[name] = append(h.started[name], id)
		held := h.hold == nil || h.hold(request)
		release := h.releaseOf(id)
		if held {
			h.holding[name]++
			h.most[name] = max(h.most[name], h.holding[name])
		}
		h.mu.Unlock()
		h.changed.add(struct{}{})
		if !held {
			return
		}
		select {
		case <-release:
		case <-h.releasedAll:
		case <-ctx.Done():
		}
		h.mu.Lock()
		h.holding[name]--
		h.mu.Unlock()
		h.changed.add(struct{}{})
	}
}

// releaseOf is the channel that releases the run of request id. h.mu is held.
func (h *heldRuns) releaseOf(id string) chan struct{} {
	release, ok := h.release[id]
	if !ok {
		release = make(chan struct{})
		h.release[id] = release
	}
	return release
}

// releaseRun releases the run of request id, held now or later.
func (h *heldRuns) releaseRun(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	close(h.releaseOf(id))
}

// releaseAll releases every run, held now or later.
func (h *heldRuns) releaseAll() { close(h.releasedAll) }

// state is how many runs each replica holds now, the most it held at once, and what each started.
func (h *heldRuns) state() (holding, most map[string]int, started map[string][]string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	started = map[string][]string{}
	for name, ids := range h.started {
		started[name] = slices.Clone(ids)
	}
	return cloneCounts(h.holding), cloneCounts(h.most), started
}

func cloneCounts(counts map[string]int) map[string]int {
	out := make(map[string]int, len(counts))
	for name, n := range counts {
		out[name] = n
	}
	return out
}

// waitUntil waits until holds, asked of the held runs' state at each change, reports true.
func (h *heldRuns) waitUntil(t *testing.T, what string, holds func(holding, most map[string]int, started map[string][]string) bool) {
	t.Helper()
	testwait.UntilChanged(t, what, func() (string, bool, <-chan struct{}) {
		_, changed := h.changed.read()
		holding, most, started := h.state()
		return fmt.Sprintf("holding %v, most %v", holding, most), holds(holding, most, started), changed
	})
}

// startedBy is the name of each replica that started request id, in order of name.
func (h *heldRuns) startedBy(id string) []string {
	_, _, started := h.state()
	var names []string
	for name, ids := range started {
		if slices.Contains(ids, id) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// refusedUnavailable fails t unless answer is the unavailable refusal of requestID with the
// one-second retry.
func refusedUnavailable(t *testing.T, what string, requestID string, answer listenerwire.CatchupCatchupAnswer) {
	t.Helper()
	if answer.RequestID != requestID || answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable ||
		answer.Refusal.RetryAfterMs == nil || *answer.Refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
		raw, _ := json.Marshal(answer)
		t.Fatalf("%s was answered %s, want unavailable with retry_after_ms %d for request %s", what, raw, listenerwire.CatchupUnavailableRetryAfterMs, requestID)
	}
}

// resultOf fails t unless answer is a result for requestID, and returns it.
func resultOf(t *testing.T, what string, requestID string, answer listenerwire.CatchupCatchupAnswer) listenerwire.CatchupFramesResult {
	t.Helper()
	if answer.RequestID != requestID || answer.Result == nil {
		raw, _ := json.Marshal(answer)
		t.Fatalf("%s was answered %s, want a result for request %s", what, raw, requestID)
	}
	return *answer.Result
}
