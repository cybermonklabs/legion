package accountgate_test

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/infra/accountgate"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/accountgatetest"
	"github.com/cybermonklabs/legion/packages/envoy/natsproof"
)

const moreAccounts = "  EXAMPLE_NEW {}\n" + accountgatetest.Accounts

type stack struct {
	*accountgatetest.Hub
	t      *testing.T
	last   accountgate.Passed
	stores *accountgate.StoresJob
	clock  clock.Clock
	lines  []string
}

func newStack(t *testing.T) *stack {
	t.Helper()
	return &stack{Hub: accountgatetest.Start(t), t: t, clock: clock.Real()}
}

func (s *stack) request(text string, partition int) accountgate.Request {
	s.t.Helper()
	accounts, err := accountgate.AccountsOf([]byte(text))
	require.NoError(s.t, err)
	return accountgate.Request{
		Hub:      accountgate.Hub{Namespace: accountgatetest.Namespace, StatefulSet: accountgatetest.StatefulSet, Service: accountgatetest.Service},
		Accounts: accounts, FileConfigMap: s.FileConfigMap(text), ChartValues: s.ChartValues(text), RollPartition: partition, Stores: s.stores,
		Job: accountgate.Job{Namespace: accountgatetest.JobNamespace, ServiceAccount: accountgatetest.JobAccount, Image: accountgatetest.Image, PodLabels: accountgatetest.JobPodLabels},
	}
}

func (s *stack) gate(text string, partition int) error {
	s.t.Helper()
	return s.ask(s.request(text, partition))
}

func (s *stack) ask(request accountgate.Request) error {
	s.t.Helper()
	s.lines = nil
	passed, err := accountgate.Gate(testwait.Context(s.t), s.Kubeconfig, request, s.last, s.clock, func(line string) { s.lines = append(s.lines, line) })
	for _, line := range s.lines {
		accountgatetest.RequireNoPrivate(s.t, line)
	}
	if err != nil {
		require.Zero(s.t, passed, "a state beside an error")
		accountgatetest.RequireNoPrivate(s.t, err.Error())
		return err
	}
	s.last = passed
	return nil
}

func (s *stack) requireCompared(text string) {
	s.t.Helper()
	require.NoError(s.t, s.gate(text, 0))
	require.Equal(s.t, 1, s.Jobs(), "the Jobs that ran")
	require.Equal(s.t, s.Digest(text), s.Proofs(accountgatetest.Namespace)[natsproof.LayoutKey])
	require.Equal(s.t, "kept", s.Proofs(accountgatetest.Namespace)["other"])
	require.Len(s.t, s.lines, 1)
}

func (s *stack) requireNothing(text string) {
	s.t.Helper()
	require.NoError(s.t, s.gate(text, 0))
	require.Zero(s.t, s.Jobs(), "the Jobs that ran")
	require.Equal(s.t, s.Digest(text), s.Proofs(accountgatetest.Namespace)[natsproof.LayoutKey])
	require.Empty(s.t, s.lines)
}

func (s *stack) requireRefused(text string, words ...string) {
	s.t.Helper()
	err := s.gate(text, 0)
	require.Error(s.t, err)
	for _, word := range words {
		require.ErrorContains(s.t, err, word)
	}
	require.NotContains(s.t, s.Proofs(accountgatetest.Namespace), natsproof.LayoutKey)
}

// A deploy compares where no proof stands, where the proof is of another file, and where the StatefulSet
// is not the one of the last pass. With none of these it starts no Job and writes nothing.
func TestAccountGateCompareRunsWhereTheProofOrTheServersHaveChanged(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	first := s.File(accountgatetest.Accounts)
	s.requireCompared(first)
	s.requireNothing(first)
	s.Requests()
	s.requireNothing(first)
	for _, request := range s.Requests() {
		require.True(t, strings.HasPrefix(request, "GET "), request)
	}

	s.SetProof(natsproof.LayoutKey, "")
	s.requireCompared(first)
	s.SetProof(natsproof.LayoutKey, s.Digest(s.File(moreAccounts)))
	s.requireCompared(first)
	s.requireNothing(first)

	second := s.File(moreAccounts)
	require.NoError(t, accountgate.Withdraw(testwait.Context(t), s.Kubeconfig, accountgatetest.Namespace, clock.Real()))
	s.Roll(second, 0)
	s.requireCompared(second)
	s.requireNothing(second)
}

// The first deploy of a hub that starts with accounts goes through by itself. The cluster holds nothing of the
// hub before it, and it makes the empty ConfigMap of the proof and the StatefulSet. It waits for the servers
// and compares them, though no client is connected, so no login service either. The Job that makes the
// stores can start only after that. The next deploy compares nothing. Where the first deploy has no such Job,
// it compares all the same, and the one that brings the Job compares once more before the Job can start. Where
// nobody makes the ConfigMap, the deploy fails and names it.
func TestAccountGateCompareLetsTheFirstDeployOfANewHubThrough(t *testing.T) {
	t.Parallel()
	stores := accountgatetest.StoresJob("first")
	for name, row := range map[string]struct {
		made bool
		with *accountgate.StoresJob
	}{
		"with the ConfigMap of the proof":               {true, stores},
		"without it":                                    {false, stores},
		"with the Job of the stores in the next deploy": {true, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := &stack{Hub: accountgatetest.New(t), t: t, stores: row.with}
			text := s.File(accountgatetest.Accounts)
			require.NoError(t, accountgate.Withdraw(testwait.Context(t), s.Kubeconfig, accountgatetest.Namespace, clock.Real()))
			if row.made {
				s.SetProofs(accountgatetest.Namespace, nil)
			}
			s.Write(text)
			now, ended := s.gateUntilItWaits(text, 0)
			require.Empty(t, ended, "the deploy ends before a server runs")
			require.Zero(t, s.Jobs())
			require.Empty(t, s.Proofs(accountgatetest.Namespace))

			s.Begin(text)
			for i := range accountgatetest.Members {
				s.Take(i, text)
			}
			now.Advance(time.Minute)
			err := <-ended
			require.Equal(t, make([]uint64, len(accountgatetest.Members)), s.Connections())
			if !row.made {
				require.ErrorContains(t, err, natsproof.ProofsConfigMap)
				require.Zero(t, s.last)
				require.Nil(t, s.Proofs(accountgatetest.Namespace))
				return
			}
			requireCompared := func() {
				t.Helper()
				require.NoError(t, err)
				require.Equal(t, 1, s.Jobs())
				require.Equal(t, map[string]string{natsproof.LayoutKey: s.Digest(text)}, s.Proofs(accountgatetest.Namespace))
			}
			requireCompared()
			if row.with == nil {
				s.requireNothing(text)
				s.stores, s.clock = stores, clock.Real()
				err = s.gate(text, 0)
				requireCompared()
			}
			s.MakeStores(s.stores, batchv1.JobComplete)
			s.requireNothing(text)
		})
	}
}

// The StatefulSet's change alone makes a deploy compare, though the proof fits: a proof that a transform
// without the hook left, that stood while a person restarted the servers, or that another program wrote.
// The first two look the same, and a line names both. A StatefulSet that somebody deleted and made again
// counts as changed too: it can have the generation of the first one.
func TestAccountGateCompareRunsWhereAProofOutlivedAChangeOfTheServers(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	text := s.File(accountgatetest.Accounts)
	s.requireCompared(text)
	s.requireNothing(text)

	s.Roll(text, 0)
	require.NoError(t, s.gate(text, 0))
	require.Equal(t, 1, s.Jobs())
	require.Len(t, s.lines, 2)
	require.Contains(t, s.lines[0], "transform")
	require.Contains(t, s.lines[0], "outside")

	s.last = accountgate.Passed{}
	s.requireCompared(text)

	s.ChangeSet(func(set *appsv1.StatefulSet) { set.UID = "example-uid-made-again" })
	require.NoError(t, s.gate(text, 0))
	require.Equal(t, 1, s.Jobs(), "a StatefulSet that was made again, at the generation of the first one")
	s.requireNothing(text)
}

// A deploy compares where the Job that makes stores is not there, has not succeeded, or changes. A deploy that
// was killed before it replaced that Job leaves the one of before, which has succeeded: the same deploy again
// is a change then, and so is the way back.
func TestAccountGateCompareRunsWhereTheJobThatMakesStoresHasNotSucceeded(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	text := s.File(accountgatetest.Accounts)
	s.stores = accountgatetest.StoresJob("first")
	s.requireCompared(text)
	s.requireCompared(text)
	s.MakeStores(s.stores, "")
	s.requireCompared(text)
	s.MakeStores(s.stores, batchv1.JobFailed)
	s.requireCompared(text)
	s.MakeStores(s.stores, batchv1.JobComplete)
	s.requireNothing(text)
	s.stores.Hash = "second"
	s.requireCompared(text)
	s.requireCompared(text)
	s.MakeStores(s.stores, batchv1.JobComplete)
	s.requireNothing(text)
	s.stores.Hash = "third"
	s.requireCompared(text)
	s.stores.Hash = "second"
	s.requireCompared(text)
	s.requireNothing(text)
	s.stores.Name = "example-other-stores"
	s.MakeStores(s.stores, batchv1.JobComplete)
	s.requireCompared(text)
	s.requireNothing(text)

	s.Refuse("GET", "jobs", s.stores.Namespace, s.stores.Name, 403)
	require.ErrorContains(t, s.gate(text, 0), s.stores.Name)
}

// A deploy that was killed after its comparison had passed and before Pulumi saved the gate's state leaves a
// proof that the state does not know, though the StatefulSet and the Job that makes stores are the state's.
// The way back compares, since that proof is of the comparison before another Job. A state without the mark of
// a run knows no proof, also not one that stands without a mark.
func TestAccountGateCompareRunsAfterAPassThatNoStateHolds(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	text := s.File(accountgatetest.Accounts)
	s.stores = accountgatetest.StoresJob("first")
	s.MakeStores(s.stores, batchv1.JobComplete)
	s.requireCompared(text)
	s.requireNothing(text)
	saved := s.last

	s.stores.Hash = "second"
	s.requireCompared(text)
	s.last, s.stores.Hash = saved, "first"
	s.requireCompared(text)
	s.requireNothing(text)

	s.last.Run = ""
	s.SetProofs(accountgatetest.Namespace, map[string]string{"other": "kept", natsproof.LayoutKey: s.Digest(text)})
	s.requireCompared(text)
}

// What the stack gives is checked before anything is read, and each input that is wrong is named.
func TestAccountGateCompareRefusesAnInputOfAnotherForm(t *testing.T) {
	t.Parallel()
	right := accountgate.Request{FileConfigMap: "example", Accounts: accountgate.NoAccounts, Job: accountgate.Job{Image: accountgatetest.Image}}
	require.Empty(t, right.Refusals())
	for _, row := range []struct {
		input  string
		change func(*accountgate.Request)
	}{
		{"accounts", func(r *accountgate.Request) { r.Accounts = strings.Repeat("A", 64) }},
		{"fileConfigMapName", func(r *accountgate.Request) { r.FileConfigMap = "" }},
		{"chartValuesHash", func(r *accountgate.Request) { r.Accounts = strings.Repeat("a", 64) }},
		{"chartValuesHash", func(r *accountgate.Request) { r.ChartValues = "example-secret" }},
		{"rollPartition", func(r *accountgate.Request) { r.RollPartition = -1 }},
		{"compareJob", func(r *accountgate.Request) { r.Job.Image = "example.invalid/envoy:example" }},
		{"storesJob", func(r *accountgate.Request) {
			r.Stores = &accountgate.StoresJob{Namespace: "example", Name: "example", Image: accountgatetest.StoresImage}
		}},
	} {
		r := right
		row.change(&r)
		refusals := r.Refusals()
		require.Len(t, refusals, 1)
		require.Equal(t, row.input, refusals[0].Input)
		_, err := accountgate.Gate(t.Context(), "no kubeconfig", r, accountgate.Passed{}, clock.Real(), nil)
		require.ErrorContains(t, err, row.input+": "+refusals[0].Problem)
		require.NotContains(t, err.Error(), "example-secret")
	}
	require.Len(t, accountgate.Request{Accounts: "None", RollPartition: -1}.Refusals(), 4)
}
