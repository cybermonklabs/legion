package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type heldReplicaStore struct {
	replicaStore
	mu      sync.Mutex
	landed  []store.PolicyReplica
	hold    chan struct{}
	entered chan struct{}
}

func (s *heldReplicaStore) BeatPolicyReplica(_ context.Context, r store.PolicyReplica) error {
	s.mu.Lock()
	hold := s.hold
	s.hold = nil
	s.mu.Unlock()
	if hold != nil {
		s.entered <- struct{}{}
		<-hold
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.landed = append(s.landed, r)
	return nil
}

func (s *heldReplicaStore) WithdrawPolicyCandidacy(context.Context, string) error { return nil }

func (s *heldReplicaStore) offered() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.landed) == 0 {
		return ""
	}
	return s.landed[len(s.landed)-1].SnapshotDigest
}

func (s *heldReplicaStore) EndPolicyReplica(context.Context, string) error { return nil }

func (s *heldReplicaStore) PolicyIdentity(context.Context) (policyrev.Head, error) {
	return policyrev.Head{}, nil
}

func TestAReplicaBeatNeverLandsAfterALaterOffer(t *testing.T) {
	t.Parallel()
	st := &heldReplicaStore{entered: make(chan struct{}, 1)}
	serving, end := context.WithCancel(t.Context())
	r := newPolicyReplica(st, "https://a.example")
	r.serving = serving
	hold := make(chan struct{})
	var released sync.Once
	release := func() { released.Do(func() { close(hold) }) }
	t.Cleanup(func() { release(); end(); r.Ended() })
	offer := func(snapshot string) policy.Candidacy {
		return policy.Candidacy{Generation: 2, ProfileFile: "two", Configuration: "sha256:c", Snapshot: snapshot}
	}
	if err := r.Announce(t.Context(), offer("one")); err != nil {
		t.Fatal(err)
	}
	st.mu.Lock()
	st.hold = hold
	st.mu.Unlock()
	beat := make(chan error, 1)
	go func() {
		_, err := r.write(t.Context(), false, func(*store.PolicyReplica) {})
		beat <- err
	}()
	testwait.Receive(t, "the held beat's write", st.entered)
	if r.writes.TryLock() {
		r.writes.Unlock()
		t.Fatal("the writes lock was free while a beat was writing the row; want the beat to hold it for the whole write")
	}
	announced := make(chan error, 1)
	go func() { announced <- r.Announce(t.Context(), offer("two")) }()
	release()
	testwait.Receive(t, "the held beat", beat)
	if err := testwait.Receive(t, "the announcement of snapshot two", announced); err != nil {
		t.Fatal(err)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if last := st.landed[len(st.landed)-1]; last.SnapshotDigest != "two" {
		t.Fatalf("the rows landed in the order %+v; want the last to offer snapshot two", st.landed)
	}
}

// TestAReplicaThatIsHeldOffersNoSnapshot holds a replica whose offer stands, as the hub's refusal does. An
// Announce that waited beside that offer would keep it alive with each beat.
func TestAReplicaThatIsHeldOffersNoSnapshot(t *testing.T) {
	t.Parallel()
	st := &heldReplicaStore{}
	serving, end := context.WithCancel(t.Context())
	r := newPolicyReplica(st, "https://a.example")
	r.serving = serving
	t.Cleanup(func() { end(); r.Ended() })
	var held atomic.Bool
	r.held = held.Load
	offer := func(snapshot string) policy.Candidacy {
		return policy.Candidacy{Generation: 2, ProfileFile: "two", Configuration: "sha256:c", Snapshot: snapshot}
	}
	requireBeatOffers := func(want, when string) {
		t.Helper()
		if _, err := r.write(t.Context(), false, func(*store.PolicyReplica) {}); err != nil {
			t.Fatal(err)
		}
		if got := st.offered(); got != want {
			t.Fatalf("a beat %s offers snapshot %q; want %q", when, got, want)
		}
	}
	if err := r.Announce(t.Context(), offer("one")); err != nil {
		t.Fatal(err)
	}
	requireBeatOffers("one", "of a replica that is not held")

	held.Store(true)
	if err := r.Announce(testwait.Context(t), offer("one")); !errors.Is(err, policy.ErrPrepareAgain) {
		t.Fatalf("Announce of a held replica whose offer stands = %v; want %v at once", err, policy.ErrPrepareAgain)
	}
	if err := r.Withdraw(t.Context()); err != nil {
		t.Fatal(err)
	}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if err := r.Announce(ended, offer("two")); !errors.Is(err, context.Canceled) {
		t.Fatalf("Announce of a held replica whose load turned too old = %v; want its context's end", err)
	}
	announced := make(chan error, 1)
	go func() { announced <- r.Announce(t.Context(), offer("three")) }()
	requireBeatOffers("", "of a held replica whose Announce waits")
	held.Store(false)
	if err := testwait.Receive(t, "the announcement once the replica is held no more", announced); err != nil {
		t.Fatal(err)
	}
	requireBeatOffers("three", "of a replica that is held no more")
}

func TestServingAddressKeepsTheOriginAlone(t *testing.T) {
	t.Parallel()
	for publicURL, want := range map[string]string{
		"https://Secrets.Example.COM":                                 "https://secrets.example.com",
		"https://secrets.example.com:443/":                            "https://secrets.example.com",
		"http://secrets.example.com:80":                               "http://secrets.example.com",
		"HTTPS://ada:hunter2@secrets.example.com:8443/broker?key=1#x": "https://secrets.example.com:8443",
		"http://127.0.0.1:0":                                          "http://127.0.0.1:0",
		"http://[::1]:9":                                              "http://[::1]:9",
	} {
		if got, err := servingAddress(publicURL); err != nil || got != want {
			t.Errorf("servingAddress(%q) = %q, %v; want %q", publicURL, got, err, want)
		}
	}
	for _, publicURL := range []string{"", "secrets.example.com", "://hunter2"} {
		if got, err := servingAddress(publicURL); err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("servingAddress(%q) = %q, %v; want an error that quotes nothing of the setting", publicURL, got, err)
		}
	}
}

func TestPolicyAddressesListsAndRetiresAnAddress(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	database := storetest.URL(t)
	st, err := store.Open(testwait.Context(t), database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	for _, r := range []store.PolicyReplica{
		{Process: "a-1", Serves: "https://a.example", ProfileGeneration: 1, ProfileFileDigest: "one", ConfigurationDigest: "sha256:c", SnapshotDigest: "s1", Serving: true, LiveFor: time.Minute},
		{Process: "b-2", Serves: "https://b.example", ProfileGeneration: 2, ProfileFileDigest: "two", ConfigurationDigest: "sha256:c", SnapshotDigest: "s2", LiveFor: time.Minute},
	} {
		if err := st.BeatPolicyReplica(t.Context(), r); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) (int, string, string) {
		t.Helper()
		return runBinary(t, binary, []string{"BROKER_DATABASE_URL=" + database}, append([]string{policyAddressesCommand}, args...)...)
	}
	a := "https://a.example live=1\n  a-1 generation=1 profile_file=one configuration=sha256:c snapshot=s1 serving=true\n"
	if code, stdout, stderr := run(); code != 0 || stdout != a+"https://b.example live=1\n  b-2 generation=2 profile_file=two configuration=sha256:c snapshot=s2 serving=false\n" || stderr != "" {
		t.Fatalf("policy-addresses = exit %d, stdout %q, stderr %q; want exit 0 and both addresses", code, stdout, stderr)
	}
	retire := "--" + policyAddressesRetireFlag
	if code, stdout, stderr := run(retire, "https://b.example"); code != 1 || stdout != "" || !strings.Contains(stderr, "1 live processes") || !strings.Contains(stderr, "--"+policyAddressesForceFlag) {
		t.Fatalf("policy-addresses --retire https://b.example with b-2 live = exit %d, stdout %q, stderr %q; want exit 1 naming the live process and --force", code, stdout, stderr)
	}
	if code, stdout, stderr := run(retire, "https://b.example", "--"+policyAddressesForceFlag); code != 0 || stdout != "retired https://b.example\n" || stderr != "" {
		t.Fatalf("policy-addresses --retire https://b.example --force = exit %d, stdout %q, stderr %q; want exit 0 and its retirement", code, stdout, stderr)
	}
	if code, stdout, _ := run(); code != 0 || stdout != a {
		t.Fatalf("policy-addresses after b's retirement = exit %d, stdout %q; want a alone", code, stdout)
	}
	if code, _, stderr := run(retire, "https://b.example"); code != 1 || !strings.Contains(stderr, "no address https://b.example") {
		t.Fatalf("a second retirement of https://b.example = exit %d, stderr %q; want exit 1 saying there is no such address", code, stderr)
	}
	for _, args := range [][]string{{"extra"}, {retire, " "}, {"--" + policyAddressesForceFlag}} {
		if code, _, stderr := run(args...); code != 2 || !strings.Contains(stderr, policyAddressesUsage) {
			t.Errorf("policy-addresses %q = exit %d, stderr %q; want exit 2 with the usage line", args, code, stderr)
		}
	}
}

// TestACopyWaitsLongerThanTheWordOfAnotherOneLasts holds the deployed times, since the live tests run with a shorter wait.
func TestACopyWaitsLongerThanTheWordOfAnotherOneLasts(t *testing.T) {
	t.Parallel()
	if replicaBeat != 5*time.Second || replicaLiveFor != 15*time.Second || logindb.TurnUnseen != time.Minute {
		t.Errorf("a copy says that it serves every %s, its word lasts %s and another one waits %s after it, want 5 and 15 seconds and one minute: a copy can need about 25 seconds to say it again after a silence of the database",
			replicaBeat, replicaLiveFor, logindb.TurnUnseen)
	}
}

type headStore struct {
	replicaStore
	head  policyrev.Head
	asked []policyrev.Head
}

func (s *headStore) PolicyIdentity(context.Context) (policyrev.Head, error) { return s.head, nil }

func (s *headStore) ServingSuccessor(_ context.Context, _ string, head policyrev.Head) (bool, error) {
	s.asked = append(s.asked, head)
	return true, nil
}

func TestNobodyServesBeforeTheFirstPolicyHead(t *testing.T) {
	t.Parallel()
	st := &headStore{}
	r := newPolicyReplica(st, "https://a.example")
	if serves, err := r.anotherServes(t.Context()); err != nil || serves {
		t.Errorf("another copy serves = %t, %v without a policy head, want false", serves, err)
	}
	st.head = policyrev.Head{Revision: 3, ProfileGeneration: 2, ProfileFileDigest: "two", ConfigurationDigest: "configuration"}
	if serves, err := r.anotherServes(t.Context()); err != nil || !serves || len(st.asked) != 1 || st.asked[0].ProfileFileDigest != "two" {
		t.Errorf("another copy serves = %t, %v after the questions %+v, want true for the head %+v", serves, err, st.asked, st.head)
	}
}
