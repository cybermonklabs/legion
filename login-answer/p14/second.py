import re,difflib
N='n/packages/envoy/internal/cipher/natscallout/'
def edit(p,*pairs):
    s=open(p).read()
    for a,b in pairs: assert s.count(a)==1,(p,s.count(a),a[:100]); s=s.replace(a,b)
    open(p,'w').write(s)
q=open(N+'queue.go').read()
i=q.index('	received := receipt{at:'); q=q[:i]+'''	received := receipt{at: s.clock.Now(), now: s.answer.deps.now()}
	if s.opening.waiting.Add(1) > int64(s.settings.maxOpening) {
		s.opening.waiting.Add(-1)
		s.dropPastBounds(fmt.Sprintf("past the %d requests that may wait to be opened on this replica", s.settings.maxOpening))
		return
	}
	s.wait.Add(1)
	go func() {
		defer s.wait.Done()
		s.serve(msg, received)
	}()
}

func (s *Service) serve(msg *nats.Msg, received receipt) {
	turn := &turn{committing: s.commits, ends: received.at.Add(s.settings.budget)}
	ctx, cancel := s.clock.WithDeadline(context.Background(), turn.ends)
	defer cancel()
	defer turn.leave()
	_ = turn.take(ctx, s.opening.slots)
	s.opening.waiting.Add(-1)
	kind, opened := s.answer.open(msg)
	turn.leave()
	if opened {
		s.queue(ctx, turn, s.roomOf(kind), msg, received)
	}
}

func (s *Service) queue(ctx context.Context, turn *turn, room *room, msg *nats.Msg, received receipt) {
	if room.waiting.Add(1) <= int64(s.settings.maxWaiting) {
		turn.deciding = room.slots
		_ = turn.take(ctx, turn.deciding)
		room.waiting.Add(-1)
		s.answer.answer(msg, received, s.answer.decideWithin(ctx, turn))
		return
	}
	room.waiting.Add(-1)
	if room.refusing.Add(1) <= int64(s.settings.maxRefusing) {
		defer room.refusing.Add(-1)
		s.answer.answer(msg, received, refuseWith(waitingRefusal(room.name, s.settings.maxWaiting)))
		return
	}
	room.refusing.Add(-1)
	s.dropPastBounds("past both bounds of the " + room.name + "' room on this replica")
}

func (s *Service) dropPastBounds(detail string) {
	if s.answer.drops.add(dropPastBounds) {
		s.answer.drops.note(dropPastBounds, detail)
	}
}

func (a *answerer) open(msg *nats.Msg) (kind string, opened bool) {
	if serverXKey := msg.Header.Get(serverXKeyHeader); serverXKey != "" {
		data, err := a.xkey.Open(msg.Data, serverXKey)
		if err != nil {
			if a.drops.add(dropUnopened) {
				a.drops.note(dropUnopened, "did not open with the service's curve key: "+err.Error())
			}
			return "", false
		}
		msg.Data = data
	}
	return uncheckedKind(msg.Data), true
}

func uncheckedKind(request []byte) string {
	parts := bytes.Split(request, []byte("."))
	if len(parts) != 3 {
		return credentialNone
	}
	var claims struct {
		NATS struct {
			ConnectOptions jwt.ConnectOptions `json:"connect_opts"`
		} `json:"nats"`
	}
	payload, err := base64.RawURLEncoding.DecodeString(string(parts[1]))
	if err != nil || json.Unmarshal(payload, &claims) != nil {
		return credentialNone
	}
	asks := claims.NATS.ConnectOptions
	return credentialKind(Request{Token: asks.Token, Sig: asks.SignedNonce, User: asks.Username, Password: asks.Password})
}
'''
q=q.replace('import (\n	"context"\n	"fmt"\n	"sync/atomic"\n\n	"github.com/nats-io/nats.go"\n','import (\n	"bytes"\n	"context"\n	"encoding/base64"\n	"encoding/json"\n	"fmt"\n	"sync/atomic"\n\n	"github.com/nats-io/jwt/v2"\n	"github.com/nats-io/nats.go"\n')
open(N+'queue.go','w').write(q)
c=open(N+'callout.go').read()
i=c.index('type question struct {'); j=c.index('	claims, err := jwt.DecodeAuthorizationRequestClaims(string(data))')
c=c[:i]+'func (a *answerer) answer(msg *nats.Msg, received receipt, settle settle) {\n'+c[j:]
def sub(a,b):
    global c; assert c.count(a)==1,(c.count(a),a[:100]); c=c.replace(a,b)
sub('DecodeAuthorizationRequestClaims(string(data))','DecodeAuthorizationRequestClaims(string(msg.Data))')
sub('''"no authorization request JWT: "+err.Error())
		}
		return question{}, false
	}
''','''"no authorization request JWT: "+err.Error())
		}
		return
	}
''')
sub('''	msg.Data = nil
	return question{msg: msg, received: received, serverXKey: serverXKey, claims: claims, req: req, kind: credentialKind(req)}, true
}

func (a *answerer) answer(asked question, settle settle) {
	claims, req, received := asked.claims, asked.req, asked.received
''','''	kind, serverXKey := credentialKind(req), msg.Header.Get(serverXKeyHeader)
''')
c=c.replace('asked.serverXKey','serverXKey').replace('asked.kind','kind').replace('asked.msg','msg'); assert 'asked' not in c
sub('	opening, commits     chan struct{}\n','	opening              *room\n	commits              chan struct{}\n')
sub('newNATSHub(2*(rs.maxWaiting+rs.maxRefusing)+1, clk)','newNATSHub(rs.maxWaiting+rs.maxRefusing+1, clk)')
sub('		opening:      make(chan struct{}, runtime.GOMAXPROCS(0)),\n','		opening:      newRoom("opening", rs.openings),\n')
sub('const maxRefusing = 1024\n','const maxRefusing = 1024\n\nconst maxOpening = 2048\n')
sub('	maxWaiting, maxRefusing, slots, commits int\n','	maxWaiting, maxRefusing, slots, commits int\n	maxOpening, openings                    int\n')
sub('slots: concurrentDecisions, commits: maxCommitting,\n','slots: concurrentDecisions, commits: maxCommitting,\n		maxOpening: maxOpening, openings: runtime.GOMAXPROCS(0),\n')
open(N+'callout.go','w').write(c)
edit(N+'metrics.go',('"past_bounds (the replica already held all it bounds), hub_gave_up','"past_bounds (the request\'s room held all that may wait or be refused in it, or as many as may wait for it waited to be opened), hub_gave_up'))
edit(N+'callout_test.go',('func replicaLines(','func replicaOpenings(n int) replicaOption {\n	return func(rs *replicaSettings) { rs.openings = n }\n}\n\nfunc replicaOpeningBound(n int) replicaOption {\n	return func(rs *replicaSettings) { rs.maxOpening = n }\n}\n\nfunc replicaLines('))
edit(N+'decision_log_test.go',('	asked, opened := a.open(s.message(t, userKey, row), received)\n	require.True(t, opened)\n	a.answer(asked, settled)\n','	msg := s.message(t, userKey, row)\n	_, opened := a.open(msg)\n	require.True(t, opened)\n	a.answer(msg, received, settled)\n'))
t=open(N+'queue_test.go').read()
def st(a,b):
    global t; assert t.count(a)==1,(t.count(a),a[:100]); t=t.replace(a,b)
st('	service  *Service\n	url      string\n	live     *session\n','	service  *Service\n	clock    *clocktest.Fake\n	url      string\n	live     *session\n	flooding *session\n')
st('	s := &floodedStand{url: testnats.StartWithCallout(t, keys), live: newSession(t, "ses_live", 15*time.Minute), requests: newSignInStand(t), registry: metrics.New()}\n	s.requests.xkeyPublic = keys.XKeyPublic\n	now := time.Now()\n','''	now := time.Now()
	s := &floodedStand{
		clock: clocktest.New(now), url: testnats.StartWithCallout(t, keys), requests: newSignInStand(t), registry: metrics.New(),
		live: newSession(t, "ses_live", 15*time.Minute), flooding: newSession(t, "ses_flood", 15*time.Minute),
	}
	s.requests.xkeyPublic = keys.XKeyPublic
''')
st('		Clock: clocktest.New(now), Introspect: introspector(s.live), Metrics: NewMetrics(s.registry),\n','		Clock: s.clock, Introspect: introspector(s.live), Metrics: NewMetrics(s.registry),\n')
st('		if req.Host == floodHost {\n','		if req.Host == floodHost || req.Token == s.flooding.token {\n')
i=t.index('func (s *floodedStand) requireWaitsForNone('); j=t.index('func TestAFullRoomRefusesItsOwnAlone('); t=t[:i]+t[j:]
st('func TestADeployedReplicaQueuesAHubRestartAndRefusesTheFloodPastIt(','''func TestAServiceComesInBehindAFloodOfTheSubscription(t *testing.T) {
	t.Parallel()
	const flood = 50
	s := startFlooded(t, replicaOpenings(1), replicaSlots(1), replicaWaitingBound(1))
	var results []<-chan error
	for range flood {
		results = append(results, connectSessionInBackground(t, s.url, s.flooding))
	}
	testwait.Until(t, "the sessions' room full and the rest of the flood refused", func() (int, bool) {
		n := refusedFor(t, s.registry, labelWaitingBound)
		return n, n == flood-2
	})
	require.NoError(t, s.signIn(t, credentialService), "a flood of %d sessions kept out a service", flood)
	for _, result := range results {
		require.ErrorIs(t, testwait.Receive(t, "a session of the flood", result), nats.ErrAuthorization)
	}
}

type heldKey struct {
	nkeys.KeyPair
	opening  atomic.Int64
	released chan struct{}
}

func (k *heldKey) Open(sealed []byte, sender string) ([]byte, error) {
	k.opening.Add(1)
	<-k.released
	return k.KeyPair.Open(sealed, sender)
}

func TestTheOpeningIsBoundedAndHoldsUpNoDelivery(t *testing.T) {
	t.Parallel()
	const places, waiting, past = 2, 3, 4
	s := startFlooded(t, replicaOpenings(places), replicaOpeningBound(waiting))
	key := &heldKey{KeyPair: s.service.answer.xkey, released: make(chan struct{})}
	s.service.answer.xkey = key
	release := sync.OnceFunc(func() { close(key.released) })
	t.Cleanup(release)
	s.deliver(t, credentialSession, floodHost, places)
	testwait.Until(t, "every place for an opening taken", func() (int64, bool) {
		n := key.opening.Load()
		return n, n == places
	})
	s.deliver(t, credentialSession, floodHost, waiting+past)
	testwait.Until(t, "the requests past the bound dropped", func() (int, bool) {
		n := droppedFor(t, s.registry, dropPastBounds)
		return n, n == past
	})
	require.EqualValues(t, waiting, s.service.opening.waiting.Load(), "the requests that wait to be opened")
	require.EqualValues(t, places, key.opening.Load(), "the requests that are opened at once")
	release()
	testwait.Until(t, "each request that waited opened", func() (int64, bool) {
		n := s.hanging.Load()
		return n, n == places+waiting
	})
}

func TestTheWaitForTheOpeningCountsAgainstTheBudget(t *testing.T) {
	t.Parallel()
	s := startFlooded(t, replicaOpenings(1))
	s.service.opening.slots <- struct{}{}
	s.deliver(t, credentialSession, "198.51.100.7", 1)
	s.clock.Advance(decideBudget)
	require.Equal(t, budgetRefusal("the wait for a decision slot").Reason, s.requests.reply(t).Error)
}

func TestTheCheckedRequestDecidesWhateverItsRoom(t *testing.T) {
	t.Parallel()
	s := startFlooded(t)
	_, userKey := testnats.User(t)
	service := Request{User: natscred.ServiceUser, Password: "daemon-token", Host: "198.51.100.7"}
	queue := func(req Request, room *room, spoil func(opened []byte)) {
		msg := s.requests.message(t, userKey, signInRow{req: req})
		_, opened := s.service.answer.open(msg)
		require.True(t, opened)
		spoil(msg.Data)
		received := receipt{at: s.clock.Now(), now: time.Now()}
		turn := &turn{committing: s.service.commits, ends: received.at.Add(decideBudget)}
		defer turn.leave()
		s.service.queue(t.Context(), turn, room, msg, received)
	}
	asItIs := func([]byte) {}

	queue(service, s.service.sessions, asItIs)
	require.Empty(t, s.requests.reply(t).Error, "a service in the sessions' room was refused")
	queue(Request{Host: service.Host}, s.service.services, asItIs)
	require.Equal(t, noCredentialReason, s.requests.reply(t).Error, "a request without a credential in the services' room")

	queue(service, s.service.services, func(opened []byte) {
		signature := opened[bytes.LastIndexByte(opened, '.')+1:]
		signature[0], signature[1] = signature[1], signature[0]
		if signature[0] == signature[1] {
			signature[0] ^= 1
		}
	})
	testwait.Until(t, "the request with a wrong signature dropped", func() (int, bool) {
		n := droppedFor(t, s.registry, dropUnreadable)
		return n, n == 1
	})
}

func TestADeployedReplicaQueuesAHubRestartAndRefusesTheFloodPastIt(''')
st('	began := time.Now()\n','')
i=t.index('	t.Logf("%d requests opened in'); t=t[:i]+t[t.index('\n',i)+1:]
for imp in ('bytes','sync'):
    if '\t"%s"\n'%imp not in t: t=t.replace('\t"testing"\n','\t"%s"\n\t"testing"\n'%imp,1)
if 'nats-io/nkeys"' not in t: st('	"github.com/nats-io/nats.go"\n','	"github.com/nats-io/nats.go"\n	"github.com/nats-io/nkeys"\n')
open(N+'queue_test.go','w').write(t)
