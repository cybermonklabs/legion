package accountgate_test

import (
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/infra/accountgate"
	"github.com/sjawhar/envoy/infra/internal/accountgatetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natsproof"
)

type kindsStack struct {
	*accountgatetest.KindsHub
	t      *testing.T
	wait   time.Duration
	last   accountgate.Passed
	stores *accountgate.StoresJob
	start  *accountgate.Start
	lines  []string
}

// newKindsStack is a hub with accounts that a deploy has compared. A test that is not of the time for which
// logins last gives them none.
func newKindsStack(t *testing.T) *kindsStack {
	t.Helper()
	s := &kindsStack{KindsHub: accountgatetest.StartKinds(t), t: t}
	s.requireHub(s.File())
	return s
}

func (s *kindsStack) kindsRequest(kinds string) accountgate.KindsRequest {
	return accountgate.KindsRequest{
		Hub:     accountgate.Hub{Namespace: accountgatetest.Namespace, StatefulSet: accountgatetest.StatefulSet, Service: accountgatetest.Service},
		Job:     accountgate.Job{Namespace: accountgatetest.JobNamespace, ServiceAccount: accountgatetest.JobAccount, Image: accountgatetest.Image, PodLabels: accountgatetest.JobPodLabels},
		Program: accountgatetest.Program, Kinds: kinds, Rollout: time.Minute,
	}
}

func (s *kindsStack) say(line string) {
	accountgatetest.RequireNoPrivate(s.t, line)
	s.lines = append(s.lines, line)
}

func (s *kindsStack) ask(r accountgate.KindsRequest) error {
	s.t.Helper()
	s.lines = nil
	err := accountgate.KindsGateWaiting(testwait.Context(s.t), s.Kubeconfig, r, s.start, clock.Real(), s.say, s.wait)
	if err != nil {
		accountgatetest.RequireNoPrivate(s.t, err.Error())
	}
	return err
}

func (s *kindsStack) requireKinds(kinds string) {
	s.t.Helper()
	require.NoError(s.t, s.ask(s.kindsRequest(kinds)))
}

func (s *kindsStack) requireRefused(r accountgate.KindsRequest, reasons ...string) {
	s.t.Helper()
	err := s.ask(r)
	require.Error(s.t, err)
	for _, reason := range reasons {
		require.ErrorContains(s.t, err, reason)
	}
}

func (s *kindsStack) gate(text string, programs ...string) error {
	s.t.Helper()
	return s.gateHolding(text, 0, programs...)
}

func (s *kindsStack) gateHolding(text string, partition int, programs ...string) error {
	s.t.Helper()
	accounts, err := accountgate.AccountsOf([]byte(text))
	require.NoError(s.t, err)
	r := s.kindsRequest("")
	s.lines = nil
	passed, err := accountgate.GateWaiting(testwait.Context(s.t), s.Kubeconfig, accountgate.Request{
		Hub: r.Hub, Job: r.Job, Accounts: accounts, FileConfigMap: s.FileConfigMap(text), RollPartition: partition, Stores: s.stores, LoginPrograms: programs,
	}, s.last, clock.Real(), s.say, s.wait)
	if err != nil {
		accountgatetest.RequireNoPrivate(s.t, err.Error())
		return err
	}
	s.last = passed
	return nil
}

func (s *kindsStack) holdFrom(partition int32) {
	s.ChangeSet(func(set *appsv1.StatefulSet) {
		set.Spec.UpdateStrategy.RollingUpdate = &appsv1.RollingUpdateStatefulSetStrategy{Partition: new(partition)}
	})
}

func (s *kindsStack) requireHub(text string, programs ...string) {
	s.t.Helper()
	require.NoError(s.t, s.gate(text, programs...))
}

// shown is what follows each update of the login program's Deployment.
func (s *kindsStack) shown() {
	s.t.Helper()
	require.NoError(s.t, accountgate.KindsShownNow(testwait.Context(s.t), s.Kubeconfig, s.kindsRequest(""), clock.Real(), s.say))
}

// timesLook is what precedes each update of the hub.
func (s *kindsStack) timesLook() {
	s.t.Helper()
	r := s.kindsRequest("")
	require.NoError(s.t, accountgate.TimesLookNow(testwait.Context(s.t), s.Kubeconfig, r.Hub, r.Job, s.start, clock.Real(), s.say))
}

// withdraw is what the hub component asks before it writes the StatefulSet with a file of these accounts.
func (s *kindsStack) withdraw(accounts string, now clock.Clock) error {
	s.t.Helper()
	return accountgate.Withdraw(testwait.Context(s.t), s.Kubeconfig, accountgatetest.Namespace, accountgatetest.StatefulSet, accounts, now)
}

func (s *kindsStack) proof(key string) string { return s.Proofs(accountgatetest.Namespace)[key] }

func TestAccountGateKindsGoForwardAndBackOverRealCopies(t *testing.T) {
	t.Parallel()
	s := newKindsStack(t)
	require.Equal(t, s.Digest(s.File()), s.proof(natsproof.LayoutKey))
	older := s.Login(0, accountgatetest.Program, "", false)
	client := s.Client(1, "jsread", accountgatetest.Global)
	s.requireKinds("jsread")

	newer := s.Login(2, accountgatetest.Program, "jsread", false)
	s.requireRefused(s.kindsRequest("jsread topology"),
		"jsread has not changed over in the setting of a copy of example-login that it replaces", "1 of jsread in $G on example-nats-1")
	older()
	s.requireRefused(s.kindsRequest("jsread topology"), "topology may not move yet: jsread is still in $G: 1 of jsread in $G on example-nats-1")
	client()
	s.wait = time.Hour
	s.requireRefused(s.kindsRequest("jsread topology"), "a login of jsread from before can last until")
	s.wait = 0
	s.requireKinds("jsread topology")

	last := s.Login(1, accountgatetest.Program, "jsread topology", false)
	newer()
	s.requireRefused(s.kindsRequest(""), "jsread may not move yet: topology has not gone back in the setting of")
	client = s.Client(0, "topology", accountgatetest.Own)
	s.requireKinds("jsread")
	s.Login(0, accountgatetest.Program, "jsread", false)
	last()
	s.requireRefused(s.kindsRequest(""), "jsread may not move yet: topology is still in an account of its own: 1 of topology in EXAMPLE_OWN on example-nats-0")
	client()
	s.requireKinds("")
}

// The hub's servers say who a client is: the user that they checked, never the name that a connection gives
// itself. A client of which they say neither holds up a step once it has had time to sign in.
func TestAccountGateKindsCountAClientByTheUserThatTheServersChecked(t *testing.T) {
	t.Parallel()
	s := newKindsStack(t)
	text := s.File("legion-daemon", "example-shared")
	s.RollRestarting(text)
	s.requireHub(text)
	end := s.Login(0, accountgatetest.Program, "session", false)
	s.User(1, "legion-daemon")
	stranger := s.Client(2, "", accountgatetest.Global)
	s.requireRefused(s.kindsRequest("session listener"), "session is still in $G: 1 of unknown in $G on example-nats-2", "the hub's file holds 1")
	require.NotContains(t, s.ask(s.kindsRequest("session listener")).Error(), "1 of shared login in $G")
	stranger()
	s.User(2, "example-shared")
	s.requireRefused(s.kindsRequest("session listener"), "listener may not change over while a shared login is left: 1 of shared login in $G on example-nats-2")

	s.RollRestarting(s.File("legion-daemon"))
	s.requireHub(s.File("legion-daemon"))
	end()
	s.LoginNamed(1, "example-login")
	s.requireRefused(s.kindsRequest("session listener"), "session has not changed over in the setting of a running copy of example-login")
	s.requireKinds("session")
}

// The sessions and the kinds that they need change over beside a daemon in $G. On the way back, one session on
// native, a count that fails and an offer of native hold the kind up.
func TestAccountGateKindsAskForTheSessionsOnNative(t *testing.T) {
	t.Parallel()
	s := newKindsStack(t)
	offers := s.Login(0, accountgatetest.Program, "session dispatch", true)
	daemon := s.Client(1, "daemon", accountgatetest.Global)
	back := s.kindsRequest("session")
	s.requireRefused(back, "dispatch may not go back while a running copy of example-login offers native")
	s.Login(1, accountgatetest.Program, "session dispatch", false)
	offers()
	s.requireRefused(back, "the input nativeSessionsJob is not given")

	printed, code := "example\n1\n", 0
	s.Sessions = func(output io.Writer) int {
		_, _ = io.WriteString(output, printed)
		return code
	}
	back.NativeSessions = &accountgate.SessionsJob{Namespace: accountgatetest.JobNamespace, Pod: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "count", Command: []string{"example"}}}}}}
	s.requireRefused(back, "1 sessions are on native")
	printed = "0 sessions\n"
	s.requireRefused(back, "whether a session is on native cannot be told")
	printed, code = "0\n", 1
	s.requireRefused(back, "whether a session is on native cannot be told")
	require.Empty(t, s.proof("login-"+accountgatetest.Program))
	code = 0
	require.NoError(t, s.ask(back))
	daemon()
}

// The key apart is written by an update of the hub, and never by the one that lets the last kind go. It says
// what is missing as long as something is. It goes with the next update of a login program that lets a kind
// into $G.
func TestAccountGateKindsWriteTheLastKeyInALaterUpdateOfTheHub(t *testing.T) {
	t.Parallel()
	s := newKindsStack(t)
	text, all := s.File(), strings.Join(natslayout.ChangingKinds(), " ")
	missing := func(reasons ...string) {
		t.Helper()
		s.requireHub(text, accountgatetest.Program)
		require.Empty(t, s.proof(natsproof.ApartKey))
		require.Len(t, s.lines, 1)
		for _, reason := range reasons {
			require.Contains(t, s.lines[0], reason)
		}
	}
	missing("no update of example-login has asked yet")
	s.requireKinds(all)
	require.Empty(t, s.proof(natsproof.ApartKey))
	s.Login(0, accountgatetest.Program, all, false)
	for _, kind := range []string{accountgate.ClientBackup, "operator"} {
		s.Client(1, kind, accountgatetest.Global)
	}
	left := s.Client(2, "probe", accountgatetest.Global)
	missing("1 of probe in $G on example-nats-2")
	left()
	other := s.Login(1, "example-second", all, false)
	missing("a copy of example-second runs, which loginPrograms does not name")
	other()
	s.wait = time.Hour
	missing("cannot tell which connections ended in the last 1h0m0s")
	s.wait = 0
	s.requireHub(text, accountgatetest.Program)
	require.Equal(t, s.Digest(text), s.proof(natsproof.ApartKey))
	require.Empty(t, s.lines)

	s.requireHub(text, accountgatetest.Program)
	require.Equal(t, s.Digest(text), s.proof(natsproof.ApartKey))
	fewer := strings.TrimSpace(strings.Replace(" "+all+" ", " probe ", " ", 1))
	undone := s.Login(1, accountgatetest.Program, fewer, false)
	s.timesLook()
	require.Empty(t, s.proof(natsproof.ApartKey))
	require.Equal(t, s.Digest(text), s.proof(natsproof.LayoutKey))
	undone()
	s.requireHub(text, accountgatetest.Program)
	require.Equal(t, s.Digest(text), s.proof(natsproof.ApartKey))
	until := " probe@until:" + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + " "
	s.requireKinds(strings.TrimSpace(strings.Replace(" "+all+" ", " probe ", until, 1)))
	require.Empty(t, s.proof(natsproof.ApartKey))
	s.requireKinds(all)
	s.shown()
	s.requireHub(text, accountgatetest.Program)
	require.Equal(t, s.Digest(text), s.proof(natsproof.ApartKey))
	s.requireKinds(fewer)
	require.Empty(t, s.proof(natsproof.ApartKey))
	require.Equal(t, s.Digest(text), s.proof(natsproof.LayoutKey))
	missing("example-login was let go with a setting that lets probe into $G")
	s.requireKinds(all)
	s.shown()
	further := s.File("example-shared")
	s.RollRestarting(further)
	s.requireHub(further, accountgatetest.Program)
	require.Empty(t, s.proof(natsproof.ApartKey))
	require.Contains(t, s.lines[len(s.lines)-1], "the hub's file holds 1 users beside the login service's own")

	s.Write(text)
	s.Stop(2)
	s.Restart(2, text)
	s.Took(2, text)
	s.holdFrom(2)
	require.NoError(t, s.gateHolding(text, 2, accountgatetest.Program))
	require.Empty(t, s.proof(natsproof.ApartKey), "two servers still have the user of the file from before")
}

// A setting of a hub without accounts names no kind.
func TestAccountGateKindsNeedAHubWithAccounts(t *testing.T) {
	t.Parallel()
	s := newKindsStack(t)
	s.Roll(s.Flat(), 0)
	s.requireRefused(s.kindsRequest("jsread"), "the hub's file declares no accounts")
	s.requireKinds("")
	require.Empty(t, s.proof("login-"+accountgatetest.Program))
	s.SetProof(natsproof.ApartKey, "example")
	s.requireHub(s.Flat(), accountgatetest.Program)
	require.Empty(t, s.proof(natsproof.ApartKey))
}

// No kind goes forward in the deploy that brings the hub's file, though the hub has been compared by the time
// that its login program asks. The next deploy lets it go.
func TestAccountGateKindsGoByTheProofFromTheStartOfTheDeploy(t *testing.T) {
	t.Parallel()
	s := newKindsStack(t)
	s.SetProof(natsproof.LayoutKey, "")
	s.start = new(accountgate.Start)
	s.timesLook()
	s.requireHub(s.File())
	s.requireRefused(s.kindsRequest("jsread"), "was not the hash of the hub's file when this deploy began")
	s.requireKinds("")
	s.start = new(accountgate.Start)
	s.timesLook()
	s.requireHub(s.File())
	s.requireKinds("jsread")
}

// While a time for the way there lies ahead, each update of the hub that would take the key layout away fails
// and leaves it, and each other one passes. The time that has come holds nothing any more.
func TestAccountGateKindsRefuseEachUpdateThatTakesTheHubsProof(t *testing.T) {
	t.Parallel()
	s := newKindsStack(t)
	text, digest := s.File(), s.Digest(s.File())
	ahead := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	s.requireKinds("jsread@" + ahead.Format(time.RFC3339))
	requireKept := func(err error, reason string) {
		t.Helper()
		require.ErrorContains(t, err, "changes over at a time that lies ahead (jsread at "+ahead.Format(time.RFC3339)+")")
		require.ErrorContains(t, err, reason)
		require.Equal(t, digest, s.proof(natsproof.LayoutKey))
	}
	away := func(server int) { s.Delete("pods", accountgatetest.Namespace, accountgatetest.Members[server]) }

	s.requireHub(text)
	away(1)
	s.requireHub(text)
	require.Equal(t, digest, s.proof(natsproof.LayoutKey))
	s.Took(1, text)

	s.stores = &accountgate.StoresJob{Namespace: accountgatetest.Namespace, Name: "example-stores", Hash: "example"}
	requireKept(s.gate(text), "this update of the hub would take the proof away")
	s.stores = nil

	s.holdFrom(1)
	s.ChangeSet(func(set *appsv1.StatefulSet) { set.Status.CurrentRevision = "older" })
	away(0)
	requireKept(s.gate(text), "a server has another pod template than the StatefulSet's")
	requireKept(s.gateHolding(text, 1), "a server has another pod template than the StatefulSet's")
	s.ChangeSet(func(set *appsv1.StatefulSet) { set.Status.CurrentRevision = set.Status.UpdateRevision })
	s.Took(0, text)
	s.requireHub(text)

	s.SetProof(natsproof.LayoutKey, "")
	require.ErrorContains(t, s.withdraw(accountgate.NoAccounts, clock.Real()), "jsread at "+ahead.Format(time.RFC3339))
	require.NoError(t, s.withdraw(digest, clock.Real()))
	s.requireHub(text)
	requireKept(s.withdraw(digest, clocktest.New(ahead.Add(30*time.Second))), "Wait until the time has come")
	require.NoError(t, s.withdraw(digest, clocktest.New(ahead.Add(2*time.Minute))))
	require.Empty(t, s.proof(natsproof.LayoutKey))
}

// While a time for the way there lies ahead, in a running copy or in what a login program was let go with, the
// hub keeps the key layout and its servers. The update passes once no time is left.
func TestAccountGateKindsKeepTheHubsProofUntilATimeHasCome(t *testing.T) {
	t.Parallel()
	s := newKindsStack(t)
	text, digest := s.File(), s.Digest(s.File())
	withdraw := func(accounts string) error { return s.withdraw(accounts, clock.Real()) }
	ahead := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	end := s.Login(0, accountgatetest.Program, "jsread@"+ahead.Format(time.RFC3339), false)
	s.timesLook()
	for _, accounts := range []string{digest, accountgate.NoAccounts} {
		require.ErrorContains(t, withdraw(accounts), "jsread at "+ahead.Format(time.RFC3339))
	}
	require.Equal(t, digest, s.proof(natsproof.LayoutKey))
	s.ChangeSet(func(set *appsv1.StatefulSet) { set.Generation++; set.Status.ObservedGeneration++ })
	require.ErrorContains(t, s.gate(text), "changes over at a time that lies ahead")
	require.Equal(t, digest, s.proof(natsproof.LayoutKey))

	end()
	s.timesLook()
	s.requireKinds("jsread@" + ahead.Format(time.RFC3339))
	require.ErrorContains(t, withdraw(digest), "jsread at "+ahead.Format(time.RFC3339))
	s.requireKinds("jsread")
	s.Login(0, accountgatetest.Program, "jsread", false)
	s.shown()
	s.requireKinds("jsread@until:" + ahead.Format(time.RFC3339))
	require.ErrorContains(t, withdraw(accountgate.NoAccounts), "jsread at "+ahead.Format(time.RFC3339))
	require.Equal(t, digest, s.proof(natsproof.LayoutKey))
	require.NoError(t, withdraw(digest))
	require.Empty(t, s.proof(natsproof.LayoutKey))
}

// Copies that are undone by hand to a much older setting get the stack's again in one go, with a client still
// in the account that it leaves. Copies of a deploy that was cut off do not: they have never shown the new one.
func TestAccountGateKindsGiveCopiesThatCameBackTheirSettingAgain(t *testing.T) {
	t.Parallel()
	s := newKindsStack(t)
	older := s.Login(0, accountgatetest.Program, "", false)
	s.requireKinds("jsread session")
	client := s.Client(1, "jsread", accountgatetest.Global)
	s.requireRefused(s.kindsRequest("jsread session topology"), "One update takes one step of an order")
	older()
	newer := s.Login(0, accountgatetest.Program, "jsread session", false)
	client()
	s.requireKinds("jsread session topology")
	last := s.Login(1, accountgatetest.Program, "jsread session topology", false)
	slow := s.Login(2, accountgatetest.Program, "jsread session", false)
	newer()

	now, ended := clocktest.New(time.Now()), make(chan error, 1)
	go func() {
		ended <- accountgate.KindsShownNow(testwait.Context(t), s.Kubeconfig, s.kindsRequest(""), now, s.say)
	}()
	now.AwaitArmedAt(t, "the pause before the next look", now.Now().Add(15*time.Second))
	require.NotContains(t, s.proof("login-"+accountgatetest.Program), `"shown":{"kinds":"jsread session topology"`)
	slow()
	now.Advance(15 * time.Second)
	require.NoError(t, testwait.Receive(t, "the end of the wait for each copy", ended))
	require.Contains(t, s.proof("login-"+accountgatetest.Program), `"shown":{"kinds":"jsread session topology"`)

	s.Login(0, accountgatetest.Program, "", false)
	last()
	s.Client(1, "jsread", accountgatetest.Global)
	s.requireRefused(s.kindsRequest("jsread session topology listener"), "session has not changed over in the setting of a copy of example-login that it replaces")
	s.requireKinds("jsread session topology")
	go func() {
		ended <- accountgate.KindsShownNow(testwait.Context(t), s.Kubeconfig, s.kindsRequest(""), now, s.say)
	}()
	now.AwaitArmedAt(t, "the pause before the next look", now.Now().Add(15*time.Second))
	now.Advance(5 * time.Minute)
	require.NoError(t, testwait.Receive(t, "the end of the wait for each copy", ended))
	require.Len(t, s.lines, 1)
	require.Contains(t, s.lines[0], "not each running copy of example-login shows the setting")
}

// A server that does not answer stops each change that moves a kind and the last step, and no other update of
// a login program or of the hub.
func TestAccountGateKindsRefuseAStepBesideASilentServer(t *testing.T) {
	t.Parallel()
	s := newKindsStack(t)
	all := strings.Join(natslayout.ChangingKinds(), " ")
	s.requireKinds(all)
	s.Login(0, accountgatetest.Program, all, false)
	s.shown()
	s.Stop(1)
	s.requireRefused(s.kindsRequest(strings.Replace(all, "audit-drill ", "", 1)), "example-nats-1 did not answer")
	s.requireKinds(all)

	s.lines = nil
	s.timesLook()
	require.Len(t, s.lines, 1)
	require.Contains(t, s.lines[0], "example-nats-1 did not answer")
	s.requireHub(s.File(), accountgatetest.Program)
	require.Empty(t, s.proof(natsproof.ApartKey))
	require.Contains(t, s.lines[0], "example-nats-1 did not answer")
	s.Restart(1, s.File())
	s.requireHub(s.File(), accountgatetest.Program)
	require.NotEmpty(t, s.proof(natsproof.ApartKey))
	require.NoError(t, s.withdraw(s.Digest(s.File()), clock.Real()))

	s.SetProof(natsproof.LayoutKey, s.Digest(s.File()))
	timed := s.Login(0, "example-second", "jsread@"+time.Now().Add(time.Hour).UTC().Format(time.RFC3339), false)
	s.Stop(1)
	s.timesLook()
	require.ErrorContains(t, s.withdraw(s.Digest(s.File()), clock.Real()), "changes over at a time that lies ahead (jsread at ")
	timed()
	s.Stop(0)
	s.Stop(2)
	s.lines = nil
	s.timesLook()
	require.Len(t, s.lines, 1)
	require.Contains(t, s.lines[0], strings.Join(accountgatetest.Members, " and ")+" did not answer")
	require.NoError(t, s.withdraw(s.Digest(s.File()), clock.Real()))
}

// An update of the hub that takes the key layout away and one of a login program that lets a time go run at one
// time. Whatever the order of their reads and writes, one of them passes.
func TestAccountGateKindsLetOneOfTwoDeploysAtOneTimePass(t *testing.T) {
	t.Parallel()
	s := newKindsStack(t)
	digest := s.Digest(s.File())
	timed := "jsread@" + time.Now().Add(time.Hour).UTC().Truncate(time.Second).Format(time.RFC3339)
	withdraw := func() error { return s.withdraw(digest, clock.Real()) }
	inTheLook := func(do func()) {
		s.BeforeJob = func(*batchv1.Job, io.Writer) {
			s.BeforeJob = nil
			do()
		}
	}
	for name, hubGoesFirst := range map[string]func(do func()){"in the look": inTheLook, "before the write": s.BeforeProofs} {
		s.SetProof(natsproof.LayoutKey, digest)
		hubGoesFirst(func() { require.NoError(t, withdraw(), name) })
		s.requireRefused(s.kindsRequest(timed), "was not the hash of the hub's file when this deploy began")
		require.Empty(t, s.proof("login-"+accountgatetest.Program), name)
	}
	s.SetProof(natsproof.LayoutKey, digest)
	inTheLook(func() {
		require.NoError(t, withdraw())
		s.requireHub(s.File())
	})
	s.requireRefused(s.kindsRequest(timed), "was not the hash of the hub's file when this deploy began")
	require.Equal(t, digest, s.proof(natsproof.LayoutKey))
	s.SetProof(natsproof.LayoutKey, "")
	inTheLook(func() { s.SetProof(natsproof.LayoutKey, digest) })
	s.requireRefused(s.kindsRequest(timed), "was not the hash of the hub's file when this deploy began")
	s.BeforeProofs(func() { s.requireKinds(timed) })
	require.ErrorContains(t, withdraw(), "changes over at a time that lies ahead")
	require.Equal(t, digest, s.proof(natsproof.LayoutKey))
}

// A count for the last step writes nothing where a login program lets a kind into $G meanwhile, or where
// another count begins.
func TestAccountGateKindsWriteNoLastKeyAfterACountThatWasOvertaken(t *testing.T) {
	t.Parallel()
	s := newKindsStack(t)
	text, all := s.File(), strings.Join(natslayout.ChangingKinds(), " ")
	s.requireKinds(all)
	s.Login(0, accountgatetest.Program, all, false)
	s.shown()
	for name, meanwhile := range map[string]func(){
		"a free kind goes back":        func() { s.requireKinds(strings.Replace(all, "audit-drill ", "", 1)) },
		"a kind of an order goes back": func() { s.requireKinds(strings.Replace(all, " topology", "", 1)) },
		"a count that finds a client left": func() {
			end := s.Client(1, "daemon", accountgatetest.Global)
			s.requireHub(text, accountgatetest.Program)
			end()
		},
	} {
		s.BeforeJob = func(*batchv1.Job, io.Writer) {
			s.BeforeJob = nil
			meanwhile()
		}
		s.requireHub(text, accountgatetest.Program)
		require.Empty(t, s.proof(natsproof.ApartKey), name)
		require.NotEmpty(t, s.lines, name)
		s.requireKinds(all)
		s.shown()
	}
	s.requireHub(text, accountgatetest.Program)
	require.Equal(t, s.Digest(text), s.proof(natsproof.ApartKey))
}

// The setting privateProjects of the hub changes no rule.
func TestAccountGateKindsGoTheSameWayOnAHubWithPrivateProjects(t *testing.T) {
	t.Parallel()
	s := &kindsStack{KindsHub: accountgatetest.StartKinds(t), t: t}
	s.Tag = natsgrant.PrivateProjectsServerTag
	s.RollRestarting(s.File())
	s.requireHub(s.File())
	require.Contains(t, s.File(), "server_tags")
	running := s.Login(0, accountgatetest.Program, "", false)
	for _, step := range []struct {
		kinds, client, account, refusal string
	}{
		{"session", "", "", ""},
		{"session daemon dispatch", "session", accountgatetest.Global, "dispatch may not move yet: session is still in $G"},
		{"session dispatch", "", "", ""},
		{"", "dispatch", accountgatetest.Own, "session may not move yet: dispatch has not gone back in the setting of a copy"},
	} {
		if step.client != "" {
			end := s.Client(1, step.client, step.account)
			s.requireRefused(s.kindsRequest(step.kinds), step.refusal)
			end()
		}
		if step.kinds == "" {
			continue
		}
		s.requireKinds(step.kinds)
		next := s.Login(1, accountgatetest.Program, step.kinds, false)
		running()
		s.shown()
		running = next
	}
}
