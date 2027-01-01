package accountgate_test

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/infra/accountgate"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/accountgatetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natslevel"
	"github.com/cybermonklabs/legion/packages/envoy/natsproof"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

const shortLimit = 2 * time.Second

func (s *stack) withdraw() {
	s.t.Helper()
	require.NoError(s.t, accountgate.Withdraw(testwait.Context(s.t), s.Kubeconfig, accountgatetest.Namespace, clock.Real()))
}

// A hub of which the last server runs an account, a crossing or a mapping too many or too few, another
// file, or nothing, fails the deploy. The error names the server and what is wrong there. A failed run
// leaves no proof, and the next deploy compares again and passes once the server runs the file.
func TestAccountGateCompareRefusesAServerThatRunsOtherAccounts(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	text := s.File(moreAccounts)
	s.Roll(text, 0)
	s.requireCompared(text)
	named := func(from, to string) string {
		require.Equal(t, 1, strings.Count(text, from), from)
		return strings.Replace(text, from, to, 1)
	}
	const (
		service = "      {\"accounts\": [\"EXAMPLE_B\"], \"service\": \"example.project-7.one\"}\n"
		stream  = "      {\"stream\": {\"account\": \"EXAMPLE_A\", \"subject\": \"_INBOX.example-reply.machine-9.>\"}}\n"
		mapping = "    mappings: {\"example.project-7.old\": \"example.project-7.new\"}\n"
	)
	server := accountgatetest.Members[2]
	for _, row := range []struct {
		name, runs string
		words      []string
	}{
		{"an account too many", named("accounts {\n", "accounts {\n  EXAMPLE_C {}\n"), []string{`has the account "EXAMPLE_C"`}},
		{"an account too few", named("  EXAMPLE_NEW {}\n", ""), []string{`lacks the account "EXAMPLE_NEW"`}},
		{"an export too many", named(service, service+"      {\"accounts\": [\"EXAMPLE_B\"], \"service\": \"example.project-7.two\"}\n"), []string{"EXAMPLE_A", "export"}},
		{"an import too few", named(stream, ""), []string{"EXAMPLE_B", "import"}},
		{"a mapping too many", named(mapping, "    mappings: {\"example.project-7.old\": \"example.project-7.new\", \"example.project-7.older\": \"example.project-7.new\"}\n"), []string{"EXAMPLE_A", "mapping"}},
		{"a mapping too few", named(mapping, ""), []string{"EXAMPLE_A", "mapping"}},
	} {
		s.Give(2, row.runs)
		s.SetProof(natsproof.LayoutKey, "")
		s.requireRefused(text, append(row.words, server)...)
		require.Equal(t, 1, s.Jobs(), row.name)
	}
	s.requireRefused(text, server)
	require.Equal(t, 1, s.Jobs())

	s.Limit = shortLimit
	s.Give(2, strings.Replace(text, accountgatetest.StatefulSet+"-config", "another-config", 1))
	s.requireRefused(text, server, "another file")
	require.Equal(t, 1, s.Jobs())

	s.Limit = time.Minute
	s.Give(2, text)
	s.requireCompared(text)

	s.Limit = shortLimit
	s.Stop(2)
	s.SetProof(natsproof.LayoutKey, "")
	s.requireRefused(text, server, "did not answer")
}

// A server that the StatefulSet does not declare fails the deploy by its name for as long as it runs,
// also on the hub's file: where the Service leaves its pod out and the declared servers have a route to it,
// and where the Service names its pod and no server has a route to it.
func TestAccountGateCompareRefusesAServerThatTheStatefulSetDoesNotDeclare(t *testing.T) {
	t.Parallel()
	for name, joined := range map[string]bool{"known to its peers alone": true, "known to the Service alone": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newStack(t)
			first := s.File(accountgatetest.Accounts)
			second := s.File(moreAccounts)
			for _, text := range []string{first, second} {
				beside, end := s.Beside(text, joined)
				s.Roll(second, 0)
				s.SetProof(natsproof.LayoutKey, "")
				s.Limit = shortLimit
				s.requireRefused(second, beside)
				require.Equal(t, 1, s.Jobs())
				end()
				s.Limit = time.Minute
				s.requireCompared(second)
			}
		})
	}
}

// The proof is gone from before the StatefulSet is written until a comparison has passed: also where a
// deploy is cut off after one server took another file, and the first file comes back.
func TestAccountGateCompareLeavesNoProofWhereADeployIsCutOff(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	first := s.File(accountgatetest.Accounts)
	second := s.File(moreAccounts)
	s.requireCompared(first)

	s.withdraw()
	s.Write(second)
	s.Take(2, second)
	require.NotContains(t, s.Proofs(accountgatetest.Namespace), natsproof.LayoutKey)

	s.withdraw()
	s.Write(first)
	require.NotContains(t, s.Proofs(accountgatetest.Namespace), natsproof.LayoutKey)
	now, ended := s.requireWaiting(first, 0, accountgatetest.Members[2])
	s.Take(2, first)
	now.Advance(time.Minute)
	require.NoError(t, <-ended)
	require.Equal(t, 1, s.Jobs())
	require.Equal(t, s.Digest(first), s.Proofs(accountgatetest.Namespace)[natsproof.LayoutKey])
	s.clock = clock.Real()
	s.requireNothing(first)
}

// While a setting or an entry of a person holds each server that lacks the pod template, the deploy passes,
// names them, starts no Job and leaves no proof. One lagging server that nothing holds fails it. Once each
// server has the template, the next deploy compares, also while the setting still stands.
func TestAccountGateCompareWaitsForARollThatASettingHolds(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	first := s.File(accountgatetest.Accounts)
	second := s.File(moreAccounts)
	s.requireCompared(first)
	s.SetProof(natsproof.ApartKey, "example")
	s.Roll(second, 2)
	s.holdFrom(2)

	requireHeld := func(partition int, words ...string) {
		t.Helper()
		require.NoError(t, s.gate(second, partition))
		require.Zero(t, s.Jobs())
		held := s.lines[len(s.lines)-1]
		for _, word := range append(words, accountgatetest.Members[0], accountgatetest.Members[1]) {
			require.Contains(t, held, word)
		}
		require.NotContains(t, held, accountgatetest.Members[2])
		require.Equal(t, map[string]string{"other": "kept"}, s.Proofs(accountgatetest.Namespace))
	}
	requireHeld(2, "setting")
	require.Len(t, s.lines, 2)
	require.Contains(t, s.lines[0], "transform")
	requireHeld(3, "setting")
	require.Len(t, s.lines, 1)

	err := s.gate(second, 1)
	require.ErrorContains(t, err, accountgatetest.Members[1])
	require.NotContains(t, err.Error(), accountgatetest.Members[0])
	require.ErrorContains(t, s.gate(second, 0), accountgatetest.Members[0]+", "+accountgatetest.Members[1])

	entry := func(text string) {
		s.Put(&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: topology.LackingServers, Namespace: accountgatetest.Namespace}, Data: map[string]string{"example": text}})
	}
	entry(`{"by": "person", "since": "2026-12-01T00:00:00Z"}`)
	requireHeld(0, topology.LackingServers)
	entry(`an entry that nobody can read`)
	requireHeld(1, topology.LackingServers)
	entry(`{"by": "hold", "since": "2026-12-01T00:00:00Z", "stores": ["EXAMPLE"], "explained": {"` + accountgatetest.Members[0] + `": 1}}`)
	require.ErrorContains(t, s.gate(second, 1), accountgatetest.Members[1])
	s.Refuse("GET", "configmaps", accountgatetest.Namespace, topology.LackingServers, 403)
	require.ErrorContains(t, s.gate(second, 1), topology.LackingServers)
	s.Refuse("GET", "configmaps", accountgatetest.Namespace, topology.LackingServers, 0)
	require.Zero(t, s.Jobs())

	s.holdFrom(1)
	s.Take(1, second)
	require.NoError(t, s.gate(second, 1))
	require.Contains(t, s.lines[0], accountgatetest.Members[0])
	require.NotContains(t, s.lines[0], accountgatetest.Members[1])
	s.Take(0, second)
	require.NoError(t, s.gate(second, 3))
	require.Equal(t, 1, s.Jobs())
	require.Equal(t, s.Digest(second), s.Proofs(accountgatetest.Namespace)[natsproof.LayoutKey])
}

func (s *stack) holdFrom(partition int32) {
	s.ChangeSet(func(set *appsv1.StatefulSet) {
		set.Spec.UpdateStrategy.RollingUpdate = &appsv1.RollingUpdateStatefulSetStrategy{Partition: new(partition)}
	})
}

func (s *stack) gateUntilItWaits(text string, partition int) (now *clocktest.Fake, ended <-chan error) {
	s.t.Helper()
	now = clocktest.Held()
	s.clock = now
	end := make(chan error, 1)
	go func() { end <- s.gate(text, partition) }()
	testwait.Eventually(s.t, "the gate waits, or ends", func() bool { return len(now.Armed()) >= 2 || len(end) > 0 })
	return now, end
}

func (s *stack) requireWaiting(text string, partition int, servers ...string) (now *clocktest.Fake, ended <-chan error) {
	s.t.Helper()
	now, ended = s.gateUntilItWaits(text, partition)
	s.requireStillWaiting(now, ended, servers...)
	return now, ended
}

func (s *stack) requireStillWaiting(now *clocktest.Fake, ended <-chan error, servers ...string) {
	s.t.Helper()
	testwait.Eventually(s.t, "the gate waits for the servers, or ends", func() bool { return len(now.Armed()) >= 2 || len(ended) > 0 })
	if len(ended) > 0 {
		require.FailNow(s.t, "the gate ended and did not wait", "%v", <-ended)
	}
	require.Equal(s.t, map[string]string{"other": "kept"}, s.Proofs(accountgatetest.Namespace))
	require.Zero(s.t, s.Jobs())
	for _, name := range accountgatetest.Members {
		require.Equal(s.t, slices.Contains(servers, name), strings.Contains(s.lines[len(s.lines)-1], name), "%s in: %s", name, s.lines)
	}
}

// A deploy waits for each server that nothing holds and that the StatefulSet still gives its pod template,
// also for one without a pod. The proofs are gone before it waits. It does not wait for a server that the
// setting holds. An answer of the API server that says to ask again does not end the wait, and it goes on
// while the controller has not seen the last write. After ten minutes it fails, and the next deploy compares.
func TestAccountGateCompareWaitsForTheServersThatNothingHolds(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	zero, one, two := accountgatetest.Members[0], accountgatetest.Members[1], accountgatetest.Members[2]
	first := s.File(accountgatetest.Accounts)
	second := s.File(moreAccounts)
	s.requireCompared(first)
	s.SetProof(natsproof.ApartKey, "example")
	s.Write(second)
	s.holdFrom(2)
	err := s.gate(second, 0)
	require.ErrorContains(t, err, ": "+zero+", "+one+" lack its pod template")
	require.NotContains(t, err.Error(), two, "the StatefulSet gives this one its template")
	s.holdFrom(1)

	now, ended := s.requireWaiting(second, 1, one, two)
	s.Take(2, second)
	now.Advance(time.Minute)
	s.requireStillWaiting(now, ended, one, two)
	s.Refuse("GET", "statefulsets", accountgatetest.Namespace, accountgatetest.StatefulSet, http.StatusServiceUnavailable)
	now.Advance(time.Minute)
	s.requireStillWaiting(now, ended, one, two)
	s.Refuse("GET", "statefulsets", accountgatetest.Namespace, accountgatetest.StatefulSet, 0)
	s.Take(1, second)
	s.ChangeSet(func(set *appsv1.StatefulSet) { set.Generation++ })
	now.Advance(time.Minute)
	s.requireStillWaiting(now, ended, one, two)
	s.ChangeSet(func(set *appsv1.StatefulSet) { set.Status.ObservedGeneration = set.Generation })
	now.Advance(time.Minute)
	require.NoError(t, <-ended)
	held := s.lines[len(s.lines)-1]
	require.Contains(t, held, "setting")
	require.Contains(t, held, zero)
	require.NotContains(t, held, one)
	require.Zero(t, s.Jobs())
	require.Equal(t, map[string]string{"other": "kept"}, s.Proofs(accountgatetest.Namespace))

	s.holdFrom(0)
	s.Delete("pods", accountgatetest.Namespace, zero)
	now, ended = s.requireWaiting(second, 0, zero)
	s.Take(0, second)
	now.Advance(time.Minute)
	require.NoError(t, <-ended)
	require.Equal(t, 1, s.Jobs())
	require.Equal(t, s.Digest(second), s.Proofs(accountgatetest.Namespace)[natsproof.LayoutKey])

	s.withdraw()
	s.Write(first)
	s.Take(2, first)
	passed := s.last
	now, ended = s.requireWaiting(first, 0, zero, one)
	now.Advance(9 * time.Minute)
	s.requireStillWaiting(now, ended, zero, one)
	now.Advance(time.Minute)
	err = <-ended
	require.ErrorContains(t, err, zero+", "+one)
	require.ErrorContains(t, err, "ten minutes")
	require.ErrorContains(t, err, "next deploy compares")
	require.Zero(t, s.Jobs())
	require.Equal(t, passed, s.last)
	require.NotContains(t, s.Proofs(accountgatetest.Namespace), natsproof.LayoutKey)
	s.clock = clock.Real()
	s.Take(1, first)
	s.Take(0, first)
	s.requireCompared(first)
}

// Where the API server refuses each look at the servers and says to ask again, the deploy fails after the
// same ten minutes, and names what it refused. It does so too where it refused only the last looks: then
// the error says what the last one before them found.
func TestAccountGateCompareFailsWhereItCannotLookAtTheServers(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	text := s.File(moreAccounts)
	s.requireCompared(s.File(accountgatetest.Accounts))
	s.withdraw()
	s.Write(text)
	s.holdFrom(0)
	refuse := func(code int) {
		s.Refuse("GET", "configmaps", accountgatetest.Namespace, topology.LackingServers, code)
	}
	requireFailed := func(now *clocktest.Fake, ended <-chan error, found string) {
		t.Helper()
		now.Advance(10 * time.Minute)
		err := <-ended
		require.ErrorContains(t, err, "ten minutes")
		require.ErrorContains(t, err, found+". The last look failed: the ConfigMap "+accountgatetest.Namespace+"/"+topology.LackingServers)
		require.Zero(t, s.Jobs())
		require.NotContains(t, s.Proofs(accountgatetest.Namespace), natsproof.LayoutKey)
	}
	refuse(http.StatusServiceUnavailable)
	now, ended := s.gateUntilItWaits(text, 0)
	require.Empty(t, s.lines)
	requireFailed(now, ended, ": no look at its servers has succeeded")

	refuse(0)
	now, ended = s.requireWaiting(text, 0, accountgatetest.Members...)
	refuse(http.StatusServiceUnavailable)
	now.Advance(time.Minute)
	s.requireStillWaiting(now, ended, accountgatetest.Members...)
	now.Advance(time.Minute)
	s.requireStillWaiting(now, ended, accountgatetest.Members...)
	requireFailed(now, ended, accountgatetest.Members[2]+" lack its pod template")
}

// A pod has the template of now before its server answers. The comparison asks that server again until it
// does, so a deploy passes that finds the last server while it starts.
func TestAccountGateCompareWaitsForAServerThatStillStarts(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	text := s.File(accountgatetest.Accounts)
	s.Stop(0)
	started := make(chan struct{})
	s.BeforeJob = func(*batchv1.Job, io.Writer) {
		go func() {
			defer close(started)
			testwait.Pause(1500 * time.Millisecond)
			s.Restart(0, text)
		}()
	}
	s.requireCompared(text)
	<-started
}

func (s *stack) looksOfTheJob() (looks int) {
	for _, request := range s.JobRequests() {
		if strings.HasSuffix(request, "/endpoints/"+accountgatetest.Service) {
			looks++
		}
	}
	return looks
}

// A server answers on its monitoring port before it has restored its stores, and an account whose stores
// wait lacks JetStream and its imports then. The comparison asks that server again until its start has
// ended, so a right deploy passes that finds it there.
func TestAccountGateCompareWaitsForAServerThatStillLoadsItsStores(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	text := s.File(accountgatetest.Accounts + "  EXAMPLE_LATE {jetstream: enabled}\n")
	s.Roll(text, 0)
	s.Stop(0)
	finish := s.RestartLoading(0, text, "EXAMPLE_USERS", "EXAMPLE_LATE")
	ended := make(chan error, 1)
	go func() { ended <- s.gate(text, 0) }()
	testwait.Eventually(t, "the Job looks at the servers for the third time, or the gate ends", func() bool { return s.looksOfTheJob() >= 3 || len(ended) > 0 })
	finish()
	require.NoError(t, <-ended)
	require.Equal(t, 1, s.Jobs())
	require.Equal(t, s.Digest(text), s.Proofs(accountgatetest.Namespace)[natsproof.LayoutKey])
}

// A pod beyond the declared range that the StatefulSet still counts can run a server of the hub, also where
// the Service leaves it out and no server has a route to it. A deploy that took it away waits for its end,
// with the proofs gone, and then compares. After ten minutes it fails. The Job's command alone fails too,
// also while the count is of before the last change.
func TestAccountGateCompareWaitsForAServerThatADeployTookAway(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	text := s.File(accountgatetest.Accounts)
	s.requireCompared(text)
	_, end := s.Beside(s.File(moreAccounts), false)
	defer end()
	s.Unserve(len(accountgatetest.Members))
	count := func(pods int32) {
		s.ChangeSet(func(set *appsv1.StatefulSet) { set.Status.Replicas = pods })
	}
	const counts = "counts 4 pods and it declares 3 servers"
	s.Limit = shortLimit

	count(4)
	s.requireNothing(text)
	requireIncomplete := func(why string) {
		t.Helper()
		code, _, stderr := s.compareAsJob("--timeout", shortLimit.String())
		require.Equal(t, 1, code)
		require.Contains(t, stderr, why)
		require.NotContains(t, stderr, "did not answer")
	}
	requireIncomplete(counts)
	count(3)
	s.ChangeSet(func(set *appsv1.StatefulSet) { set.Status.ObservedGeneration-- })
	requireIncomplete("has not observed its last change")
	s.ChangeSet(func(set *appsv1.StatefulSet) { set.Status.ObservedGeneration++ })

	count(4)
	s.withdraw()
	now, ended := s.requireWaiting(text, 0)
	require.Contains(t, s.lines[len(s.lines)-1], counts)
	now.Advance(9 * time.Minute)
	s.requireStillWaiting(now, ended)
	now.Advance(time.Minute)
	err := <-ended
	require.ErrorContains(t, err, "ten minutes")
	require.ErrorContains(t, err, counts)
	require.Zero(t, s.Jobs())

	now, ended = s.requireWaiting(text, 0)
	s.Limit = time.Minute
	count(3)
	now.Advance(time.Minute)
	require.NoError(t, <-ended)
	require.Equal(t, 1, s.Jobs())
	require.Equal(t, s.Digest(text), s.Proofs(accountgatetest.Namespace)[natsproof.LayoutKey])

	s.holdFrom(1)
	s.Write(s.File(moreAccounts))
	s.Take(2, s.File(moreAccounts))
	s.Take(1, s.File(moreAccounts))
	count(4)
	s.clock = clock.Real()
	require.NoError(t, s.gate(s.File(moreAccounts), 1))
	require.Zero(t, s.Jobs(), "a setting holds the roll, so nothing is compared")
}

// The Job's command asks for the count of the pods anew in each reading. So it passes where a pod that the
// StatefulSet does not declare ends after the first of them.
func TestAccountGateCompareCommandCountsThePodsInEachReading(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	count := func(pods int32) {
		s.ChangeSet(func(set *appsv1.StatefulSet) { set.Status.Replicas = pods })
	}
	count(4)
	ended := make(chan int, 1)
	go func() {
		code, _, _ := s.compareAsJob("--timeout", "30s")
		ended <- code
	}()
	testwait.Eventually(t, "the command looks at the servers for the second time, or ends", func() bool { return s.looksOfTheJob() >= 2 || len(ended) > 0 })
	require.Empty(t, ended, "the command ended while the StatefulSet counted 4 pods")
	count(3)
	require.Zero(t, <-ended)
}

// A deploy that did not end after it had written the StatefulSet can leave a Pulumi record that does not
// know the file of now. The way back then writes nothing. So the deploy fails where the StatefulSet names
// another file than its own, also where both files declare the same accounts, where this one declares none
// and where nothing is due. No proof stands after it.
func TestAccountGateCompareRefusesAHubThatHasAnotherFile(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	accounts := s.File(accountgatetest.Accounts)
	right := s.FileWithRight(accountgatetest.Accounts, "example.project-7.>")
	require.Equal(t, s.Digest(accounts), s.Digest(right))
	none := s.WithoutAccounts(natslevel.MetadataKey, "1")
	requireAnotherFile := func(name, back, other string) {
		t.Helper()
		s.SetProof(natsproof.LayoutKey, s.Digest(back))
		s.SetProof(natsproof.ApartKey, "example")
		for _, partition := range []int{0, 3} {
			err := s.gate(back, partition)
			require.ErrorContains(t, err, accountgatetest.Namespace+"/"+accountgatetest.StatefulSet+" has another file", name)
			require.ErrorContains(t, err, "pulumi refresh --target", name)
			require.ErrorContains(t, err, s.FileConfigMap(other), name)
			require.Zero(t, s.Jobs(), name)
			require.Empty(t, s.lines, name)
			require.Equal(t, map[string]string{"other": "kept"}, s.Proofs(accountgatetest.Namespace), name)
		}
		s.Delete("configmaps", accountgatetest.Namespace, natsproof.ProofsConfigMap)
		require.ErrorContains(t, s.gate(back, 0), "has another file", name)
		s.SetProofs(accountgatetest.Namespace, map[string]string{"other": "kept"})
	}
	for _, row := range []struct{ name, back, other string }{
		{"other accounts", accounts, s.File(moreAccounts)},
		{"the same accounts and another right", accounts, right},
		{"no accounts", none, accounts},
	} {
		s.Roll(row.other, 0)
		require.NoError(t, s.gate(row.other, 0), row.name)
		s.Jobs()
		requireAnotherFile(row.name, row.back, row.other)
		s.Roll(row.back, 0)
		require.NoError(t, s.gate(row.back, 0), row.name)
		s.Jobs()
	}
	requireAnotherFile("accounts after none", accounts, none)
}

// A server without a pod lacks the template. A StatefulSet whose controller has not seen its last change
// is waited for.
func TestAccountGateCompareCountsAServerWithoutAPod(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	text := s.File(accountgatetest.Accounts)
	s.Delete("pods", accountgatetest.Namespace, accountgatetest.Members[1])
	now, ended := s.requireWaiting(text, 0, accountgatetest.Members[1])
	now.Advance(10 * time.Minute)
	require.ErrorContains(t, <-ended, accountgatetest.Members[1])
	s.clock = clock.Real()
	s.Take(1, text)
	s.Refuse("GET", "pods", accountgatetest.Namespace, accountgatetest.Members[1], 403)
	s.requireRefused(text, accountgatetest.Members[1])
	s.Refuse("GET", "pods", accountgatetest.Namespace, accountgatetest.Members[1], 0)
	require.Zero(t, s.Jobs())

	s.ChangeSet(func(set *appsv1.StatefulSet) { set.Generation++ })
	seen := make(chan struct{})
	go func() {
		defer close(seen)
		testwait.Pause(300 * time.Millisecond)
		s.ChangeSet(func(set *appsv1.StatefulSet) { set.Status.ObservedGeneration = set.Generation })
	}()
	s.requireCompared(text)
	<-seen
}

// Until the controller has seen the last write of the StatefulSet, its status names the revision of before,
// which each pod still has. So a deploy waits for it, and then finds that no server has the template. After
// a minute it fails, and does not go on to the longer wait for the servers.
func TestAccountGateCompareWaitsUntilTheControllerHasSeenTheWrite(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	text := s.File(accountgatetest.Accounts)
	s.ChangeSet(func(set *appsv1.StatefulSet) { set.Generation++ })
	seen := make(chan struct{})
	go func() {
		defer close(seen)
		testwait.Pause(300 * time.Millisecond)
		s.ChangeSet(func(set *appsv1.StatefulSet) {
			set.Status.ObservedGeneration, set.Status.UpdateRevision = set.Generation, "another"
		})
	}()
	s.requireRefused(text, accountgatetest.Members...)
	<-seen
	require.Empty(t, s.lines)

	s.ChangeSet(func(set *appsv1.StatefulSet) { set.Generation++ })
	now, ended := s.gateUntilItWaits(text, 0)
	now.Advance(time.Minute)
	require.ErrorContains(t, <-ended, "has not observed its last change within a minute")
	require.Zero(t, s.Jobs())
}

// On a hub whose file declares no accounts, with a login level or without one, a deploy takes both proofs
// away where one still stands, and asks for no more than the StatefulSet and that one ConfigMap. It passes
// where the hub never had one.
func TestAccountGateCompareAsksNothingOfAHubWithoutAccounts(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	s.requireCompared(s.File(accountgatetest.Accounts))
	none := s.WithoutAccounts(natslevel.MetadataKey, "1")
	for text, declared := range map[string]string{none: accountgate.NoAccounts, s.WithoutAccounts("example", "example"): accountgate.NoAccounts, s.File(accountgatetest.Accounts): s.Digest(s.File(accountgatetest.Accounts))} {
		accounts, err := accountgate.AccountsOf([]byte(text))
		require.NoError(t, err)
		require.Equal(t, declared, accounts)
	}
	s.Roll(none, 0)
	s.SetProof(natsproof.ApartKey, "example")
	s.Requests()
	for range 2 {
		require.NoError(t, s.gate(none, 0))
		require.Equal(t, map[string]string{"other": "kept"}, s.Proofs(accountgatetest.Namespace))
		require.Zero(t, s.last)
	}
	proofs := "/api/v1/namespaces/" + accountgatetest.Namespace + "/configmaps/" + natsproof.ProofsConfigMap
	set := "/apis/apps/v1/namespaces/" + accountgatetest.Namespace + "/statefulsets/" + accountgatetest.StatefulSet
	require.Equal(t, []string{"GET " + proofs, "GET " + set, "PUT " + proofs}, slices.Compact(slices.Sorted(slices.Values(s.Requests()))))
	s.Delete("configmaps", accountgatetest.Namespace, natsproof.ProofsConfigMap)
	require.NoError(t, s.gate(none, 0))
	require.Zero(t, s.Jobs())
	require.Empty(t, s.lines)
}

// Where nothing is due, a server whose pod is away and comes back with the same template changes nothing:
// its place is not below the partition, or no roll stands. One that came back with the older template, or
// would, lacks the template of now also then: the proofs go, and the deploy fails unless the setting holds
// that server.
func TestAccountGateCompareLeavesTheProofsWhileAPodIsAway(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	text := s.File(accountgatetest.Accounts)
	s.requireCompared(text)
	s.SetProof(natsproof.ApartKey, "example")
	requireLeft := func(away int) {
		t.Helper()
		s.Delete("pods", accountgatetest.Namespace, accountgatetest.Members[away])
		last := s.last
		s.requireNothing(text)
		require.Equal(t, last, s.last)
		require.Contains(t, s.Proofs(accountgatetest.Namespace), natsproof.ApartKey)
	}
	requireLeft(1)
	s.Take(1, text)

	s.giveOlderBelow(1)
	requireLeft(1)
	s.Delete("pods", accountgatetest.Namespace, accountgatetest.Members[0])
	s.requireRefused(text, accountgatetest.Members[0])
	require.NotContains(t, s.Proofs(accountgatetest.Namespace), natsproof.ApartKey)
	require.Zero(t, s.Jobs())

	s.Take(0, text)
	s.Take(1, text)
	s.requireCompared(text)
	s.giveOlderBelow(1)
	s.Put(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: accountgatetest.Members[0], Namespace: accountgatetest.Namespace, Labels: map[string]string{appsv1.ControllerRevisionHashLabelKey: "older"}}})
	s.requireRefused(text, accountgatetest.Members[0])
	require.Zero(t, s.Jobs())

	s.SetProof(natsproof.LayoutKey, s.Digest(text))
	s.SetProof(natsproof.ApartKey, "example")
	require.NoError(t, s.gate(text, 1))
	require.Zero(t, s.Jobs())
	require.Len(t, s.lines, 1)
	require.Contains(t, s.lines[0], accountgatetest.Members[0])
	require.NotContains(t, s.lines[0], accountgatetest.Members[1])
	require.Equal(t, map[string]string{"other": "kept"}, s.Proofs(accountgatetest.Namespace))
}

func (s *stack) giveOlderBelow(partition int32) {
	s.holdFrom(partition)
	s.ChangeSet(func(set *appsv1.StatefulSet) { set.Status.CurrentRevision = "older" })
}

// While the StatefulSet would give a server the older template after a restart, no proof is written of the
// newer one, which that server still runs. The setting holds such a server as it holds one that has the older
// template already. Once the roll has ended, the next deploy compares.
func TestAccountGateCompareWritesNoProofThatARestartUndoes(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	text := s.File(accountgatetest.Accounts)
	s.giveOlderBelow(1)
	s.requireRefused(text, accountgatetest.Members[0]+" lack its pod template, or would lose it in a restart")
	require.NoError(t, s.gate(text, 1))
	require.Len(t, s.lines, 1)
	require.Contains(t, s.lines[0], accountgatetest.Members[0])
	require.NotContains(t, s.lines[0], accountgatetest.Members[1])
	require.Zero(t, s.Jobs())
	require.Equal(t, map[string]string{"other": "kept"}, s.Proofs(accountgatetest.Namespace))

	s.ChangeSet(func(set *appsv1.StatefulSet) { set.Status.CurrentRevision = set.Status.UpdateRevision })
	s.requireCompared(text)
}

// Each write of the StatefulSet makes an update compare, also one that leaves the template as it is: another
// number of servers, or the partition of the roll alone.
func TestAccountGateCompareRunsAfterAWriteThatLeavesTheTemplate(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	text := s.File(accountgatetest.Accounts)
	s.requireCompared(text)
	write := func(change func(*appsv1.StatefulSet)) {
		s.withdraw()
		s.ChangeSet(func(set *appsv1.StatefulSet) {
			change(set)
			set.Generation++
			set.Status.ObservedGeneration = set.Generation
		})
	}
	write(func(set *appsv1.StatefulSet) {
		set.Spec.UpdateStrategy.RollingUpdate = &appsv1.RollingUpdateStatefulSetStrategy{Partition: new(int32(1))}
	})
	s.requireCompared(text)
	write(func(set *appsv1.StatefulSet) { set.Spec.Replicas, set.Status.Replicas = new(int32(2)), 2 })
	s.Limit = shortLimit
	s.requireRefused(text, accountgatetest.Members[2])
	require.Equal(t, 1, s.Jobs())
	s.Stop(2)
	s.Unserve(2)
	s.Limit = time.Minute
	s.requireCompared(text)
}

func podOf(labelled, owner *batchv1.Job) *corev1.Pod {
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "example-second", Namespace: labelled.Namespace, Labels: map[string]string{batchv1.ControllerUidLabel: string(labelled.UID)},
		OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(owner, batchv1.SchemeGroupVersion.WithKind("Job"))}}}
}

// The Job of a deploy that was killed is removed before another one starts. A Job that runs on is waited
// for, and none is left. Another deploy's change of the hub during the comparison fails this one, and so do a
// second pod of the Job and an output that is too long to be read whole. A pod that has the Job's label and
// another owner is none of the Job's.
func TestAccountGateCompareRunsOneJobOfItsOwn(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	text := s.File(accountgatetest.Accounts)
	s.Put(&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: accountgate.JobName, Namespace: accountgatetest.JobNamespace}})
	s.EndJobsLate(2)
	s.requireCompared(text)
	require.False(t, s.Has("jobs", accountgatetest.JobNamespace, accountgate.JobName))

	s.SetProof(natsproof.LayoutKey, "")
	s.BeforeJob = func(*batchv1.Job, io.Writer) {
		s.ChangeSet(func(set *appsv1.StatefulSet) { set.Generation++; set.Status.ObservedGeneration++ })
	}
	s.requireRefused(text, "changed while")
	for words, act := range map[string]func(*batchv1.Job, io.Writer){
		"more than one pod": func(job *batchv1.Job, _ io.Writer) {
			s.Put(podOf(job, job))
		},
		"longer than": func(_ *batchv1.Job, output io.Writer) {
			_, err := io.WriteString(output, strings.Repeat("example\n", 1<<18))
			require.NoError(t, err)
		},
	} {
		s.BeforeJob = act
		s.requireRefused(text, words, accountgate.JobName)
	}
	s.BeforeJob = nil
	another := s.request(text, 0)
	another.Accounts = s.Digest(s.File(moreAccounts))
	require.ErrorContains(t, s.ask(another), "input accounts")
	require.Equal(t, 4, s.Jobs())
	s.requireCompared(text)

	s.SetProof(natsproof.LayoutKey, "")
	s.BeforeJob = func(job *batchv1.Job, _ io.Writer) {
		other := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "example-other", UID: "example-other"}}
		s.Put(podOf(job, other))
	}
	s.requireCompared(text)
	s.BeforeJob = nil

	s.SetProof(natsproof.LayoutKey, "")
	s.Refuse("POST", "jobs", accountgatetest.JobNamespace, "", 403)
	s.requireRefused(text, accountgatetest.JobNamespace+"/"+accountgate.JobName)
	s.Delete("configmaps", accountgatetest.Namespace, natsproof.ProofsConfigMap)
	require.ErrorContains(t, s.gate(text, 0), natsproof.ProofsConfigMap)
}

// What the stack gives is checked before anything is read.
func TestAccountGateCompareRefusesAnInputOfAnotherForm(t *testing.T) {
	t.Parallel()
	for _, r := range []accountgate.Request{{}, {FileConfigMap: "example", Accounts: "None"}, {FileConfigMap: "example", Accounts: strings.Repeat("A", 64)}, {Accounts: accountgate.NoAccounts}, {FileConfigMap: "example", Accounts: accountgate.NoAccounts, RollPartition: -1}, {FileConfigMap: "example", Accounts: accountgate.NoAccounts, Stores: &accountgate.StoresJob{Namespace: "example", Name: "example"}}} {
		input, _ := r.Refusal()
		require.NotEmpty(t, input)
		_, err := accountgate.Gate(t.Context(), "no kubeconfig", r, accountgate.Passed{}, clock.Real(), nil)
		require.ErrorContains(t, err, input)
	}
}
