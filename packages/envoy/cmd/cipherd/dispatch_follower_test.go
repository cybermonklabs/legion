//go:build unix

package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/closer"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testpool"
)

func readAppliedList(ctx context.Context, pool *pgxpool.Pool, schema string, access *people.Access) (people.State, error) {
	reading := access.Reading()
	if err := pool.QueryRow(ctx, people.SelectReading(schema, "$1"), reading.Known()).Scan(reading.Into()...); err != nil {
		return people.State{}, err
	}
	state := *reading.State()
	return state, state.Unread
}

type followerSource struct {
	server *httptest.Server
	keys   accesswire.Keys
	public string
	mu     sync.Mutex
	body   []byte
	number int64
	wait   time.Duration
	asked  atomic.Int64
}

func newFollowerSource(t *testing.T) *followerSource {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := accesswire.NewSigner(key)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := accesswire.NewKeys(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	s := &followerSource{keys: keys, public: base64.StdEncoding.EncodeToString(der), wait: 20 * time.Millisecond}
	s.set(t, 10, accesswire.Public)
	s.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/access/list" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer follower-fixture" {
			http.Error(w, "wrong list caller", http.StatusForbidden)
			return
		}
		var question accesswire.Question
		if err := json.NewDecoder(r.Body).Decode(&question); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		s.asked.Add(1)
		s.mu.Lock()
		number, body, wait := s.number, slices.Clone(s.body), s.wait
		s.mu.Unlock()
		answer, err := signer.Answer(question, number, body, wait)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(s.server.Close)
	return s
}

func (s *followerSource) set(t *testing.T, number int64, state accesswire.ProjectState) {
	t.Helper()
	s.setList(t, number, accesswire.List{Projects: []accesswire.Project{
		{Key: "PP", State: state, Named: []string{keepsP}}, {Key: "QQ", State: accesswire.Public},
	}})
}

func (s *followerSource) setList(t *testing.T, number int64, list accesswire.List) {
	t.Helper()
	body, err := accesswire.Encode(list)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.number, s.body = number, body
	s.mu.Unlock()
}

func (s *followerSource) env(t *testing.T, keys bool) []string {
	t.Helper()
	env := []string{"BROKER_PROJECT_ACCESS_URL=" + s.server.URL,
		"BROKER_PROJECT_ACCESS_TOKEN_FILE=" + writeTempFile(t, "dispatch-token", []byte("follower-fixture\n")),
		config.NATSAccessKeysVariable + "="}
	if keys {
		env[2] += s.public
	}
	return env
}

func TestTheBinaryFollowsDispatchWithTheCutOffAndOnlyWithKeys(t *testing.T) {
	t.Parallel()
	s := newPathStandWithDeployedTimes(t)
	with, without := newFollowerSource(t), newFollowerSource(t)
	s.start(t, with.env(t, true), without.env(t, false))
	pool, err := testpool.NewPool(t.Context(), s.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	parsed, err := url.Parse(s.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	schema := parsed.Query().Get("search_path")
	read := func(number int64) people.State {
		t.Helper()
		return testwait.Until(t, "cut-off follower to apply the signed list", func() (people.State, bool) {
			state, err := readAppliedList(testwait.Context(t), pool, schema, &people.Access{Keys: with.keys})
			return state, err == nil && state.Usable && state.Source.Record.Number() == number
		})
	}
	read(10)
	with.set(t, 11, accesswire.Private)
	state := read(11)
	var pending int
	if err := pool.QueryRow(t.Context(), `select cardinality(pending_cuts) from dispatch_access_state`).Scan(&pending); err != nil || pending == 0 {
		t.Fatalf("cut-off-queued: %d pending cuts, %v, want the losses queued", pending, err)
	}
	testwait.Until(t, "cut-off follower to confirm the same list again", func() (time.Time, bool) {
		current := read(11)
		return current.ContactAt, current.ContactAt.After(state.ContactAt)
	})
	if asked := without.asked.Load(); asked != 0 {
		t.Fatalf("no-keys: the other process asked Dispatch %d times", asked)
	}
	var found int
	if err := pool.QueryRow(t.Context(), `select count(*) from nats_cuts where found_at is not null`).Scan(&found); err != nil || found != 0 {
		t.Fatalf("cut-off-unclaimed: %d cuts were begun, %v, want none", found, err)
	}
	follows, not := s.brokers[0].MetricsAddr(t), s.brokers[1].MetricsAddr(t)
	if contact := scrapeMetric(t, follows, "broker_nats_access_list_contact_timestamp_seconds")[""]; contact < float64(state.ContactAt.Unix()) {
		t.Fatalf("exported-contact: the contact gauge is %v, want %d or later", contact, state.ContactAt.Unix())
	}
	if lists := scrapeMetric(t, follows, "broker_nats_access_list_answers_total")[`outcome="new_list"`]; lists != 2 {
		t.Fatalf("exported-answers: %v new lists are counted, want 2", lists)
	}
	for _, metric := range []string{"answers_total", "failures_total", "contact_timestamp_seconds"} {
		if series := scrapeMetric(t, not, "broker_nats_access_list_"+metric); len(series) != 0 {
			t.Fatalf("exported-without-keys: a broker without Dispatch's keys exports %s as %v, want no series", metric, series)
		}
	}
	stopBroker(t, s.brokers[0])
	if asked := without.asked.Load(); asked != 0 {
		t.Fatalf("no-keys: the remaining process asked Dispatch %d times", asked)
	}
}

func TestTheFollowersQuestionSaysWhyDispatchDidNotAnswer(t *testing.T) {
	t.Parallel()
	source := newFollowerSource(t)
	answers := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}
	for name, row := range map[string]struct {
		dispatch http.HandlerFunc
		want     people.Cause
	}{
		"an-open-change":    {answers(http.StatusServiceUnavailable, `{"code":"ACCESS_LIST_LOCKED"}`), people.Locked},
		"no-service":        {answers(http.StatusServiceUnavailable, `{"code":"INTERNAL"}`), people.Unavailable},
		"no-such-route":     {answers(http.StatusNotFound, `{}`), people.Unavailable},
		"a-malformed-body":  {answers(http.StatusOK, `{`), people.BadAnswer},
		"a-refused-account": {answers(http.StatusForbidden, `{}`), people.IdentityRefused},
		"no-whole-answer":   {func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(row.dispatch)
			t.Cleanup(server.Close)
			client := projectaccess.New(server.URL, projectaccesstest.StaticAccount("follower-fixture"), server.Client())
			follower := newDispatchFollower(&people.Access{Keys: source.keys}, &loginDatabase{Database: &logindb.Database{}}, client, nil, metrics.New())
			_, err := follower.Ask(testwait.Context(t), accesswire.NewQuestion(accesswire.Record{}))
			if err == nil {
				t.Fatal("cause: the question was answered")
			}
			if got, _ := errors.AsType[people.Cause](err); got != row.want {
				t.Fatalf("cause: %q for %v, want %q", got, err, row.want)
			}
		})
	}
}

type followedLooks struct {
	*looksRig
	source   dispatchSource
	follower *people.Follower
	clock    *clocktest.Fake
	seen     chan []closer.Row
}

func newFollowedLooks(t *testing.T) *followedLooks {
	t.Helper()
	r := newLooksRig(t)
	f := &followedLooks{looksRig: r, source: newDispatchSource(t, r.ends.Pool, r.ends.Schema),
		clock: clocktest.New(time.Unix(1_800_000_000, 0)), seen: make(chan []closer.Row, 8)}
	login := &loginDatabase{Database: &logindb.Database{Pool: r.ends.Pool, Schema: r.ends.Schema}}
	f.follower = newDispatchFollower(&people.Access{Keys: f.source.keys, CutOn: true}, login, nil, &connectionCut{looks: r.cutLooks}, r.registry)
	if f.follower == nil {
		t.Fatal("configured-follower: no loop was made")
	}
	r.cutLooks.clock = f.clock
	r.ask = func(_ context.Context, rows []closer.Row, _ ...closer.Inquiry) (closer.Report, error) {
		f.seen <- rows
		states := make([]closer.State, len(rows))
		for i := range states {
			states[i] = closer.Waiting
		}
		return closer.Report{States: states}, nil
	}
	return f
}

func (f *followedLooks) idle() bool {
	return slices.ContainsFunc(f.clock.Armed(), f.clock.Now().Add(lookEvery).Equal)
}

func TestACutHasBegunOnceALookHasFoundItsRows(t *testing.T) {
	t.Parallel()
	f := newFollowedLooks(t)
	cuts := f.source.apply(t, 10, accesswire.Public)
	f.exec(t, `alter table nats_cuts rename to away`)
	whileTheTestRuns(t, "the cut's looks to end", f.run)
	begun := make(chan error, 1)
	go func() { begun <- f.follower.Store.StartCuts(testwait.Context(t), cuts) }()
	testwait.Quiet(t, "begun-once-found: the start of cuts that no look can read", begun, 300*time.Millisecond,
		"a look that cannot read the rows changes nothing that a test can read")
	f.exec(t, `alter table away rename to nats_cuts`)
	testwait.Until(t, "begun-once-found: the start of the cuts once a look reads them", func() (int, bool) {
		if len(begun) == 0 && f.idle() {
			f.clock.Advance(lookEvery)
		}
		return len(begun), len(begun) > 0
	})
	if err := <-begun; err != nil {
		t.Fatalf("begun-once-found: %v", err)
	}
	var unfound int
	if err := f.ends.Pool.QueryRow(t.Context(), `select count(*) from nats_cuts where found_at is null`).Scan(&unfound); err != nil || unfound != 0 {
		t.Fatalf("begun-once-found: %d rows are not found, %v, want none", unfound, err)
	}
}

func TestApplyingDispatchLossStartsTheCutWithoutWaitingForItsTick(t *testing.T) {
	t.Parallel()
	f := newFollowedLooks(t)
	r, d, follower, fake, seen := f.looksRig, f.source, f.follower, f.clock, f.seen
	if r.losses == nil {
		t.Fatal("configured-losses: the cut has no Dispatch resolver")
	}
	whileTheTestRuns(t, "the cut's looks to end", r.run)
	fake.AwaitArmedAt(t, "the cut's next periodic look", fake.Now().Add(lookEvery))
	apply := func(number int64, state accesswire.ProjectState) {
		t.Helper()
		body, err := accesswire.Encode(accesswire.List{Projects: []accesswire.Project{{Key: "PP", State: state, Named: []string{keepsP}}, {Key: "QQ", State: accesswire.Public}}})
		if err != nil {
			t.Fatal(err)
		}
		pending, err := follower.Store.BeginRead(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		answer, err := d.signer.Answer(pending.Question, number, body, accesswire.MaxWait)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := follower.Store.Apply(testwait.Context(t), pending, answer, d.keys); err != nil {
			t.Fatalf("cut-start: %v", err)
		}
	}
	apply(10, accesswire.Public)
	testwait.Receive(t, "the first snapshot's immediate look", seen)
	fake.AwaitArmedAt(t, "the next periodic look after the first snapshot", fake.Now().Add(lookEvery))
	lost := r.let(t, "follower-loss", losesP, "PP", "QQ")
	apply(11, accesswire.Private)
	rows := testwait.Receive(t, "the project's immediate loss look", seen)
	if len(rows) != 2 || !slices.ContainsFunc(rows, func(row closer.Row) bool { return row.Holds != nil && row.Holds(lost) }) {
		t.Fatalf("cut-start-resolves: the rows %+v do not match the connection that lost PP", rows)
	}
	var waiting int
	if err := r.ends.Pool.QueryRow(t.Context(), `select cardinality(pending_cuts) from dispatch_access_state`).Scan(&waiting); err != nil || waiting != 0 {
		t.Fatalf("cut-start-confirmed: %d pending rows, %v, want none after the look began", waiting, err)
	}
}
