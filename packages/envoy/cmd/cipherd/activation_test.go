package main

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldReplicaStore is a replicaStore that keeps each row it is given, in the order the writes
// land. While hold is set, the next beat marks entered and lands only once hold is closed.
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

func (s *heldReplicaStore) EndPolicyReplica(context.Context, string) error { return nil }

func (s *heldReplicaStore) PolicyIdentity(context.Context) (policyrev.Head, error) {
	return policyrev.Head{}, nil
}

// TestAReplicaBeatNeverLandsAfterALaterOffer: a beat that took the row offering snapshot one is
// held in its write while the process announces snapshot two. The beat holds the writes lock for
// the whole write, so the announcement lands only after it, and the row the database keeps last
// offers snapshot two: no beat brings back an offer the process has replaced. (The named revert:
// release the writes lock before the store's write, and the lock is free while the beat is held.)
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

// TestServingAddressKeepsTheOriginAlone: the address policy_addresses records for a process is
// its BROKER_PUBLIC_URL's scheme and host, lowercased, the scheme's own port left out, with no user
// name, password, path, query or fragment, and a setting with no scheme and host records nothing
// and says so without quoting it.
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

// TestPolicyAddressesListsAndRetiresAnAddress: the built broker's policy-addresses prints each
// address of policy_addresses with its live processes; --retire refuses an address with a live
// process (exit 1) unless --force is given, retires it then, and exits 1 for an address the
// database does not hold; a usage error exits 2 before any connection.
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
