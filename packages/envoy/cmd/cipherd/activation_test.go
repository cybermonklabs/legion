package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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

func (s *heldReplicaStore) RegisterPolicyReplica(_ context.Context, r store.PolicyReplica) (policyrev.Head, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.landed = append(s.landed, r)
	return policyrev.Head{}, nil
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
		if _, err := st.RegisterPolicyReplica(t.Context(), r); err != nil {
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
	if code, stdout, stderr := run(retire, "https://b.example"); code != 1 || stdout != "" || !strings.Contains(stderr, "1 registered processes") {
		t.Fatalf("policy-addresses --retire https://b.example with b-2 registered = exit %d, stdout %q, stderr %q; want exit 1 counting the registered process", code, stdout, stderr)
	}
	if err := st.EndPolicyReplica(t.Context(), "b-2"); err != nil {
		t.Fatal(err)
	}
	if code, stdout, stderr := run(retire, "https://b.example"); code != 0 || stdout != "retired https://b.example\n" || stderr != "" {
		t.Fatalf("policy-addresses --retire https://b.example with no process there = exit %d, stdout %q, stderr %q; want exit 0 and its retirement", code, stdout, stderr)
	}
	if code, stdout, _ := run(); code != 0 || stdout != a {
		t.Fatalf("policy-addresses after b's retirement = exit %d, stdout %q; want a alone", code, stdout)
	}
	code, stdout, stderr := run("--" + policyAddressesJSONFlag)
	var document policyInventory
	if err := json.Unmarshal([]byte(stdout), &document); err != nil || code != 0 || stderr != "" {
		t.Fatalf("policy-addresses --json = exit %d, stdout %q, stderr %q, %v; want exit 0 and one document", code, stdout, stderr, err)
	}
	if len(document.Ended) != 1 || document.Ended[0].Process != "b-2" || document.Ended[0].Serves != "https://b.example" || !document.Ended[0].Proved ||
		document.Ended[0].RegisteredAt == "" || document.Ended[0].EndedAt == "" || document.Covered.From == "" || document.Covered.To == "" {
		t.Fatalf("policy-addresses --json covers %+v and names the ends %+v; want both bounds and the proved end of b-2, whose address is gone", document.Covered, document.Ended)
	}
	if len(document.Addresses) != 1 || len(document.Addresses[0].Processes) != 1 || document.Addresses[0].Processes[0].RegisteredAt == "" {
		t.Fatalf("policy-addresses --json names %+v; want a-1 alone, with the time it registered", document.Addresses)
	}
	if code, _, stderr := run(retire, "https://b.example"); code != 1 || !strings.Contains(stderr, "no address https://b.example") {
		t.Fatalf("a second retirement of https://b.example = exit %d, stderr %q; want exit 1 saying there is no such address", code, stderr)
	}
	for _, args := range [][]string{{"extra"}, {retire, " "}, {retire, "https://a.example", "--force"}} {
		if code, _, stderr := run(args...); code != 2 || !strings.Contains(stderr, policyAddressesUsage) {
			t.Errorf("policy-addresses %q = exit %d, stderr %q; want exit 2 with the usage line", args, code, stderr)
		}
	}
}
