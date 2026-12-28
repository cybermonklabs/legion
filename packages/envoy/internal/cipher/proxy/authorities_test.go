// packages/envoy/internal/cipher/proxy/authorities_test.go
// The certificate authority of each policy generation (authorities.go): which hosts each signs for,
// in both forms a deployment mounts, and the one root all of them chain to. The controls are
// proxy-leaf-any-host, proxy-one-authority-for-all, proxy-candidate-sets-the-root,
// proxy-stored-hosts-alone-sign-nothing and proxy-stored-hosts-of-every-generation
// (testdata/mutants).
package proxy

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/testwait"
)

// keptHost is a host both policy generations of a row bind, and newHost one the second alone does.
const (
	keptHost = "kept.example.net"
	newHost  = "new.example.net"
)

// twoGenerations is the hosts of two policy generations: the second drops boundHost and a pattern,
// keeps keptHost and adds newHost.
func twoGenerations() map[int64][]string {
	return map[int64][]string{
		1: {boundHost, keptHost, "*.wild.example.net"},
		2: {keptHost, newHost},
	}
}

// rulesOn is testRules with the rig's one name bound to hosts.
func rulesOn(hosts ...string) proxyrules.Rules {
	rules := testRules()
	rules.Kinds[0].Hosts = hosts
	return rules
}

// inBothModes runs row once for each form of the proxy's authority, a mounted root and a pool, with
// the authorities of hosts ready to sign for every generation. Generation 1 is the one served first.
func inBothModes(t *testing.T, hosts map[int64][]string, row func(t *testing.T, ca *Authorities)) {
	t.Helper()
	t.Run("a mounted root", func(t *testing.T) {
		certFile, keyFile := writeCAFiles(t)
		pairs := map[int64]MountedPair{}
		for generation := range hosts {
			pairs[generation] = MountedPair{certFile, keyFile}
		}
		ca, err := NewAuthorities(pairs, AuthorityOptions{}, hosts)
		if err != nil {
			t.Fatalf("the authorities of one mounted root: %v", err)
		}
		row(t, ca)
	})
	t.Run("a pool", func(t *testing.T) {
		r := newPoolRig(t, nil, nil)
		pools := map[int64]Pool{}
		for generation := range hosts {
			pools[generation] = r.pool
		}
		ca := r.authorities(t, hosts, pools)
		for generation := range hosts {
			r.awaitReady(t, ca, generation)
		}
		row(t, ca)
	})
}

// authorities is the pool form of hosts' authorities on the rig's clock and log, each generation
// asking its own of pools from now until the row ends, generation 1 the one served.
func (r *poolRig) authorities(t *testing.T, hosts map[int64][]string, pools map[int64]Pool) *Authorities {
	t.Helper()
	ca := NewPoolAuthorities(AuthorityOptions{Clock: r.clock, Log: slog.New(slog.NewJSONHandler(r.log, nil))}, hosts)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ca.Intermediates(ctx, 1, pools, IntermediateRenewBefore)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return ca
}

func (r *poolRig) awaitReady(t *testing.T, ca *Authorities, generation int64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the authority of generation %d to be ready", generation), func() (string, bool) {
		return r.log.String(), ca.Ready(generation) == nil
	})
}

// refusedAnswer waits for the pod to have refused generation an answer in words that hold why.
func (r *poolRig) refusedAnswer(t *testing.T, generation int64, why string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("an answer to generation %d to be refused naming %q", generation, why), func() (string, bool) {
		for _, line := range r.log.lines("proxy intermediate request failed") {
			if line["generation"] == float64(generation) && strings.Contains(fmt.Sprint(line["error"]), why) {
				return "", true
			}
		}
		return r.log.String(), false
	})
}

// rootIn is the one certificate released holds.
func rootIn(t *testing.T, released string) *x509.Certificate {
	t.Helper()
	block, rest := pem.Decode([]byte(released))
	if block == nil || len(bytes.TrimSpace(rest)) != 0 {
		t.Fatalf("the release carries %q; want one certificate", released)
	}
	root, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// cachedLeaf is the certificate a holds for host now, nil for none.
func cachedLeaf(a *Authority, host string) []byte {
	a.mu.Lock()
	defer a.mu.Unlock()
	held, kept := a.leaves[host]
	if !kept {
		return nil
	}
	return held.certificate.Certificate[0]
}

// signsItsOwnAlone fails t unless each generation of ca signs exactly the hosts twoGenerations binds
// it to, each leaf verifying against root, generation 2 refusing generation 1's while their leaves
// are cached.
func signsItsOwnAlone(t *testing.T, ca *Authorities, root *x509.Certificate) {
	t.Helper()
	for _, row := range []struct {
		generation int64
		host       string
		signs      bool
	}{
		{1, boundHost, true},
		{1, "a.wild.example.net", true},
		{1, keptHost, true},
		{2, keptHost, true},
		{2, newHost, true},
		{2, boundHost, false},
		{2, "a.wild.example.net", false},
		{1, newHost, false},
		{1, "wild.example.net", false},
	} {
		_, err := ca.leaf(row.generation, row.host)
		if (err == nil) != row.signs {
			t.Errorf("generation %d's authority asked for %s answers %v; want it signed: %t", row.generation, row.host, err, row.signs)
			continue
		}
		if row.signs {
			verifyLeaf(t, ca.of[row.generation], row.host, root, time.Now())
		}
	}
	if one, two := cachedLeaf(ca.of[1], keptHost), cachedLeaf(ca.of[2], keptHost); one == nil || two == nil || bytes.Equal(one, two) {
		t.Errorf("the two generations hold one leaf for %s; want each to hold its own", keptHost)
	}
}

// TestEachGenerationSignsForItsOwnHostsAlone: a generation's authority signs for the hosts that
// generation binds, exact names and patterns, and for no other, though the other generation's leaf
// for it is cached; a generation the process does not hold signs nothing. The root a release carries
// is one, before and after either generation has signed, and every leaf verifies against it.
func TestEachGenerationSignsForItsOwnHostsAlone(t *testing.T) {
	inBothModes(t, twoGenerations(), func(t *testing.T, ca *Authorities) {
		released := ca.ReleaseRoots()
		signsItsOwnAlone(t, ca, rootIn(t, released))
		if _, err := ca.leaf(3, keptHost); err == nil {
			t.Error("a generation the process does not hold signed a leaf")
		}
		if err := ca.Ready(3); err == nil {
			t.Error("Ready of a generation the process does not hold = nil; want not ready")
		}
		if got := ca.ReleaseRoots(); got != released {
			t.Errorf("the release carries\n%s\nonce both generations have signed; want what it carried before\n%s", got, released)
		}
	})
}

// TestAGenerationThatBindsNoHostIsReadyAndSignsNothing: a policy that proxies nothing keeps no
// serving process out of service, and no handshake is answered under it.
func TestAGenerationThatBindsNoHostIsReadyAndSignsNothing(t *testing.T) {
	inBothModes(t, map[int64][]string{1: {boundHost}, 2: nil}, func(t *testing.T, ca *Authorities) {
		if err := ca.Ready(2); err != nil {
			t.Errorf("Ready of a generation that binds no host = %v; want nil", err)
		}
		if _, err := ca.leaf(2, boundHost); err == nil {
			t.Error("a generation that binds no host signed a leaf")
		}
	})
}

// TestAGenerationSignsForTheHostsItsPolicyStoreBinds: a generation whose profiles file binds no host
// and whose policy store binds one signs for that host, and a generation without it refuses it,
// though the root they share constrains no name. A generation that neither binds a host for signs
// nothing. Its controls are proxy-stored-hosts-alone-sign-nothing and
// proxy-stored-hosts-of-every-generation.
func TestAGenerationSignsForTheHostsItsPolicyStoreBinds(t *testing.T) {
	certFile, keyFile := writeCAFiles(t)
	pair := MountedPair{certFile, keyFile}
	ca, err := NewAuthorities(map[int64]MountedPair{1: pair, 2: pair, 3: pair},
		AuthorityOptions{StoredBy: map[int64][]string{2: {newHost}}}, map[int64][]string{1: {boundHost}, 2: nil, 3: nil})
	if err != nil {
		t.Fatalf("the authorities of one mounted root: %v", err)
	}
	if _, err := ca.leaf(2, newHost); err != nil {
		t.Fatalf("the generation that stores %s signs no leaf for it: %v", newHost, err)
	}
	verifyLeaf(t, ca.of[2], newHost, rootIn(t, ca.ReleaseRoots()), time.Now())
	for _, generation := range []int64{1, 3} {
		if _, err := ca.leaf(generation, newHost); err == nil {
			t.Errorf("generation %d signed a leaf for %s, which generation 2 alone stores", generation, newHost)
		}
	}
	if err := ca.Ready(3); err != nil {
		t.Errorf("Ready of a generation that binds no host = %v; want nil", err)
	}
}

// TestEachGenerationSaysWhichOfItsStoredHostsItCannotSign: a mounted intermediate that leaves out a
// host one generation's policy store binds starts all the same, and that generation says so of that
// host alone. A generation it signs every host of names none, and where there is no authority to ask
// nothing is unsigned.
func TestEachGenerationSaysWhichOfItsStoredHostsItCannotSign(t *testing.T) {
	root := testRoot(t, "mounted root")
	intermediate := testIntermediate(t, root, requestedNames([]string{boundHost, newHost}), time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour))
	certFile, keyFile := writeChain(t, intermediate, root.cert)
	pair := MountedPair{certFile, keyFile}
	ca, err := NewAuthorities(map[int64]MountedPair{1: pair, 2: pair, 3: pair},
		AuthorityOptions{StoredBy: map[int64][]string{1: {newHost, keptHost}, 2: {newHost}}},
		map[int64][]string{1: {boundHost}, 2: {boundHost}, 3: nil})
	if err != nil {
		t.Fatalf("an intermediate that leaves out a stored host: %v; want the start", err)
	}
	var none *Authorities
	for _, row := range []struct {
		name       string
		ca         *Authorities
		generation int64
		stored     []string
		unsigned   []string
	}{
		{"a generation that stores a host the intermediate leaves out", ca, 1, []string{newHost, keptHost}, []string{keptHost}},
		{"a generation the intermediate names every host of", ca, 2, []string{newHost}, nil},
		{"a generation that binds no host", ca, 3, []string{keptHost}, nil},
		{"a generation the process does not hold", ca, 4, []string{keptHost}, nil},
		{"a deployment with no proxy", none, 1, []string{keptHost}, nil},
	} {
		if got := row.ca.Unsigned(row.generation); !slices.Equal(got, row.unsigned) {
			t.Errorf("%s: Unsigned = %q; want %q", row.name, got, row.unsigned)
		}
		for _, host := range row.stored {
			if got, want := row.ca.Signs(row.generation, host), !slices.Contains(row.unsigned, host); got != want {
				t.Errorf("%s: Signs(%s) = %t; want %t", row.name, host, got, want)
			}
		}
	}
}

// TestEachGenerationTakesTheIntermediateOfItsOwnPool: a real pool's policy names the hosts, so two
// generations that bind different ones each ask a pool of their own under the one root. Both become
// ready, and each signs for its own hosts alone.
func TestEachGenerationTakesTheIntermediateOfItsOwnPool(t *testing.T) {
	const nextPool = "projects/example-project/locations/us-west1/caPools/next"
	r := newPoolRig(t, nil, nil)
	hosts := twoGenerations()
	r.stand.SetPoolNames(testPoolName, requestedNames(hosts[1]))
	r.stand.SetPoolNames(nextPool, requestedNames(hosts[2]))
	next := r.pool
	next.Name = nextPool
	ca := r.authorities(t, hosts, map[int64]Pool{1: r.pool, 2: next})
	r.awaitReady(t, ca, 1)
	r.awaitReady(t, ca, 2)
	signsItsOwnAlone(t, ca, r.stand.Root().Certificate())
	if refused := r.log.lines("proxy intermediate request failed"); len(refused) != 0 {
		t.Errorf("the pod refused %v; want each pool's first answer taken", refused)
	}
}

// TestACandidateWhosePoolNamesTheLiveHostsStaysNotReady: one pool whose policy names the live
// generation's hosts answers the candidate with those, which is another certificate than the
// candidate's. The candidate stays not ready, and the live generation signs as before.
func TestACandidateWhosePoolNamesTheLiveHostsStaysNotReady(t *testing.T) {
	hosts := twoGenerations()
	r := newPoolRig(t, nil, requestedNames(hosts[1]))
	ca := r.authorities(t, hosts, map[int64]Pool{1: r.pool, 2: r.pool})
	r.awaitReady(t, ca, 1)
	before := verifyLeaf(t, ca.of[1], boundHost, r.stand.Root().Certificate(), time.Now())
	r.refusedAnswer(t, 2, "its name constraints permit")
	if err := ca.Ready(2); err == nil {
		t.Error("Ready of the candidate = nil with an intermediate for the live hosts; want not ready")
	}
	if _, err := ca.leaf(2, keptHost); err == nil {
		t.Error("the candidate signed a leaf with no intermediate of its own")
	}
	if err := ca.Ready(1); err != nil {
		t.Errorf("Ready of the live generation beside a refused candidate = %v; want nil", err)
	}
	if after := verifyLeaf(t, ca.of[1], boundHost, r.stand.Root().Certificate(), time.Now()); !after.Equal(before) {
		t.Error("the live generation signed again beside a refused candidate; want the leaf it holds")
	}
}

// TestACandidatesPoolOfAnotherRootIsRefusedAndTheLiveOneIsNot: the live generation's pool fails its
// first request while the candidate's, under another root, would answer at once. The candidate's is
// not asked before the live one has answered, so the root every release names is the live one's, and
// the candidate is the one refused.
func TestACandidatesPoolOfAnotherRootIsRefusedAndTheLiveOneIsNot(t *testing.T) {
	r, other := newPoolRig(t, nil, nil), newPoolRig(t, nil, nil)
	r.stand.Fail(true)
	ca := r.authorities(t, twoGenerations(), map[int64]Pool{1: r.pool, 2: other.pool})
	r.refusedAnswer(t, 1, "UNAVAILABLE")
	if asked := other.certificateRequests(); len(asked) != 0 {
		t.Errorf("the candidate's pool was asked %d times before the live generation held a certificate; want none", len(asked))
	}
	r.stand.Fail(false)
	r.clock.set(r.awaitSleeps(t, 1))
	r.awaitReady(t, ca, 1)
	r.refusedAnswer(t, 2, "another root")
	if err := ca.Ready(2); err == nil {
		t.Error("Ready of a candidate under another root = nil; want not ready")
	}
	if err := ca.Ready(1); err != nil {
		t.Errorf("Ready of the live generation = %v; want nil", err)
	}
	if got, want := ca.ReleaseRoots(), string(r.stand.Root().CertificatePEM()); got != want {
		t.Errorf("the release carries\n%s\nwant the live generation's root\n%s", got, want)
	}
}

// TestEachGenerationMountsAnIntermediateOfItsOwn: a mounted intermediate is constrained to one list
// of hosts, so generations that bind different ones each mount a pair of their own under one root,
// and each signs for its own hosts alone. One such pair for both, and a pair under another root, are
// refused naming the generation.
func TestEachGenerationMountsAnIntermediateOfItsOwn(t *testing.T) {
	hosts := twoGenerations()
	root, other := testRoot(t, "mounted root"), testRoot(t, "another root")
	pair := func(issuer testCertificate, generation int64) MountedPair {
		t.Helper()
		intermediate := testIntermediate(t, issuer, requestedNames(hosts[generation]), time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour))
		certFile, keyFile := writeChain(t, intermediate, issuer.cert)
		return MountedPair{certFile, keyFile}
	}
	one := pair(root, 1)
	ca, err := NewAuthorities(map[int64]MountedPair{1: one, 2: pair(root, 2)}, AuthorityOptions{}, hosts)
	if err != nil {
		t.Fatalf("two intermediates of one root, each for its own generation: %v", err)
	}
	if err := ca.Ready(2); err != nil {
		t.Errorf("Ready of the candidate's mounted intermediate: %v", err)
	}
	signsItsOwnAlone(t, ca, root.cert)
	if !rootIn(t, ca.ReleaseRoots()).Equal(root.cert) {
		t.Error("the release does not carry the one root of both intermediates")
	}
	for _, row := range []struct {
		name, want string
		next       MountedPair
	}{
		{"the live generation's intermediate for both", "its name constraints permit", one},
		{"an intermediate of another root", "another root", pair(other, 2)},
	} {
		refused, err := NewAuthorities(map[int64]MountedPair{1: one, 2: row.next}, AuthorityOptions{}, hosts)
		if err == nil || refused != nil || !strings.Contains(err.Error(), "policy generation 2") || !strings.Contains(err.Error(), row.want) {
			t.Errorf("%s = %v, %v; want it refused, naming generation 2 and %q", row.name, refused, err, row.want)
		}
	}
}
