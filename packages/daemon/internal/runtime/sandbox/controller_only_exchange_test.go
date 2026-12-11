package sandbox

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// controller_only_exchange's before-merge check compares five configurations of the exchange
// audience, dispatch_token_broker and the setting. The tests here read the runtime's half of each:
// the pod a launch builds and the start each role is sent, under the Options the daemon builds for
// that configuration. The daemon hands the setting on only where it applies
// (config.Config.ExchangeControllerOnly, which is false beside the broker), and internal/daemon's
// TestTheFiveExchangeConfigurationsReachTheRuntimeAsTheyShould holds that hand-over.

// sharedDispatchBearer is the shared Dispatch bearer dispatch_token_file holds in these tests.
const sharedDispatchBearer = "dispatch-bearer"

// exchangeConfiguration is one of the check's five configurations, as the runtime is handed it.
type exchangeConfiguration struct {
	name string
	edit func(*Options)
}

// exchangeConfigurations are the check's five configurations, in its order. Each enrolls every pod
// with the broker under the audience agent-secrets, and runs the issue pods as otherAccount and the
// controller's pod as controllerAccount, as the check's deployment does.
func exchangeConfigurations() []exchangeConfiguration {
	deployment := func(exchange string, dispatch DispatchCredential, controllerOnly bool) func(*Options) {
		return func(o *Options) {
			withControllerAccount(o)
			o.AgentSecrets = &AgentSecrets{URL: keptBrokerURL, Audience: "agent-secrets", TokenExpiry: time.Hour, ExchangeAudience: exchange}
			o.DispatchURL, o.Dispatch, o.ControllerOnlyExchange = testDispatchURL, dispatch, controllerOnly
		}
	}
	bearer, broker := DispatchCredential{Bearer: sharedDispatchBearer}, DispatchCredential{Broker: true}
	return []exchangeConfiguration{
		{"(1) no exchange audience, the broker off, the setting off", deployment("", bearer, false)},
		{"(2) the exchange audience, the broker off, the setting off", deployment(testExchangeAudience, bearer, false)},
		{"(3) the exchange audience, the broker off, the setting on", deployment(testExchangeAudience, bearer, true)},
		{"(4) the exchange audience, the broker on, the setting off", deployment(testExchangeAudience, broker, false)},
		// The daemon hands the setting on as off beside the broker, where it changes nothing.
		{"(5) the exchange audience, the broker on, the setting on", deployment(testExchangeAudience, broker, false)},
	}
}

// exchangeView is what the check reads of one role's launch into the pod that launch builds: the
// ServiceAccount the pod runs as, whether it projects the broker's enrollment token and a token
// for the exchange audience, whether the role's container mounts that token, whether the role is
// told the exchange identity, and the Dispatch credential its start hands it
// (dispatchCredentialOf). It holds no credential's value.
type exchangeView struct {
	Account                     string
	Enrolled, Exchange, Mounted bool
	Trades                      bool
	Dispatch                    string
}

// The two Dispatch credentials a start can hand its role (dispatchCredentialOf).
const (
	viaBearer = "the shared bearer"
	viaBroker = "its own trade at the broker"
)

// dispatchCredentialOf names the Dispatch credential start hands its role: viaBearer where its
// Files carry the shared bearer as DISPATCH_TOKEN, to which DISPATCH_TOKEN_FILE points, and its
// role is told no DISPATCH_TOKEN_BROKER; viaBroker where its Files carry no Dispatch token, no
// pointer names one and its role is told DISPATCH_TOKEN_BROKER=1; and what it carries otherwise,
// which no configuration gives, by whether each is there and never by a value.
func dispatchCredentialOf(start shimwire.LauncherStart) string {
	env := startEnv(start)
	token, carried := start.Files[dispatchTokenKey]
	pointer, pointed := env["DISPATCH_TOKEN_FILE"]
	broker, told := env[shimwire.DispatchTokenBrokerVariable]
	switch {
	case carried && token == sharedDispatchBearer && pointer == generationDir(start.Generation)+"/"+dispatchTokenKey && !told:
		return viaBearer
	case !carried && !pointed && broker == "1":
		return viaBroker
	}
	return fmt.Sprintf("DISPATCH_TOKEN carried: %t (the shared bearer: %t), DISPATCH_TOKEN_FILE told: %t, DISPATCH_TOKEN_BROKER=%q",
		carried, token == sharedDispatchBearer, pointed, broker)
}

// exchangeViewOf launches spec as a launch that builds its pod does — prepared, with its Dispatch
// credential settled as relaunch settles it (dispatchCredential) — and reads its view, beside the
// pod it builds.
func exchangeViewOf(t *testing.T, r *Runtime, spec runtime.SpawnSpec) (exchangeView, corev1.PodSpec) {
	t.Helper()
	l := launchOf(t, r, spec)
	if err := r.dispatchCredential(&l, nil); err != nil {
		t.Fatalf("settle the Dispatch credential of %s's launch: %v", spec.Role, err)
	}
	pod := r.podTemplate(l).Spec
	start := launcherCommand(l, r)
	_, told := startEnv(start)[identityVariable]
	container := containerNamed(t, pod, l.kind.container())
	return exchangeView{
		Account:  pod.ServiceAccountName,
		Enrolled: len(exchangeTokenVolumes(pod, "agent-secrets")) == 1,
		Exchange: len(exchangeTokenVolumes(pod, testExchangeAudience)) > 0,
		Mounted:  slices.ContainsFunc(container.VolumeMounts, func(m corev1.VolumeMount) bool { return m.Name == agentSecretsExchangeVolume }),
		Trades:   told,
		Dispatch: dispatchCredentialOf(start),
	}, pod
}

// The runtime's half of the check's five configurations. Every pod keeps the broker's enrollment
// projection, and the controller's pod runs as its own account, in each. Where no audience is
// named (1) no pod projects an exchange token and every role holds the shared bearer; where one is
// named (2) every pod projects it and every role is told it, holding the shared bearer still; with
// the setting on (3) the controller's pod alone projects it, the controller alone is told it, and
// the controller alone holds its own trade at the broker, its issue pod and its role being byte
// for byte (1)'s; under the broker (4) every pod projects it and every role trades it; and with
// the setting on beside the broker (5) every pod and role is (4)'s. Each mutation the check names
// that the runtime could make reads otherwise than (3) wants, so the check catches it: handing the
// exchange projection to every pod (a) is (2)'s issue pod, keeping the shared bearer for the
// controller (b) is (2)'s controller's launch, and moving the issue roles onto the broker, the
// runtime's half of moving the daemon there (d), is (4)'s issue launch.
func TestTheFiveExchangeConfigurations(t *testing.T) {
	t.Parallel()
	plain := func(account string) exchangeView {
		return exchangeView{Account: account, Enrolled: true, Dispatch: viaBearer}
	}
	carrying := func(v exchangeView) exchangeView {
		v.Exchange, v.Mounted, v.Trades = true, true, true
		return v
	}
	brokered := func(v exchangeView) exchangeView {
		v.Dispatch = viaBroker
		return v
	}
	issue, controller := plain(otherAccount), plain(controllerAccount)
	// wants holds, for each configuration in order, the issue role's view, then the controller's.
	wants := [][2]exchangeView{
		{issue, controller},
		{carrying(issue), carrying(controller)},
		{issue, brokered(carrying(controller))},
		{brokered(carrying(issue)), brokered(carrying(controller))},
		{brokered(carrying(issue)), brokered(carrying(controller))},
	}
	configurations := exchangeConfigurations()
	views := make([][2]exchangeView, len(configurations))
	pods := make([][2]corev1.PodSpec, len(configurations))
	for i, c := range configurations {
		opts := goldenOptions()
		c.edit(&opts)
		r, err := configure(opts)
		if err != nil {
			t.Fatalf("configure %s: %v", c.name, err)
		}
		for j, spec := range []runtime.SpawnSpec{workerSpec(t), controllerSpec(t)} {
			views[i][j], pods[i][j] = exchangeViewOf(t, r, spec)
			if views[i][j] != wants[i][j] {
				t.Errorf("%s: the %s's launch reads %+v, want %+v", c.name, spec.Role, views[i][j], wants[i][j])
			}
		}
	}
	for _, same := range []struct {
		what string
		a, b corev1.PodSpec
	}{
		{"(3)'s issue pod and (1)'s", pods[2][0], pods[0][0]},
		{"(3)'s controller's pod and (2)'s", pods[2][1], pods[1][1]},
		{"(5)'s issue pod and (4)'s", pods[4][0], pods[3][0]},
		{"(5)'s controller's pod and (4)'s", pods[4][1], pods[3][1]},
	} {
		if !reflect.DeepEqual(same.a, same.b) {
			t.Errorf("%s differ, want them the same pod", same.what)
		}
	}
	for _, control := range []struct {
		name      string
		got, want exchangeView
	}{
		{"(a) the exchange projection in every pod", views[1][0], wants[2][0]},
		{"(b) the shared bearer kept for the controller", views[1][1], wants[2][1]},
		{"(d) the issue roles moved onto the broker", views[3][0], wants[2][0]},
	} {
		if control.got == control.want {
			t.Errorf("control %s reads %+v, which is what configuration (3) wants: the check would not catch it", control.name, control.got)
		}
	}
}

// Under the setting the controller's pod alone carries the exchange identity, and each launch of
// the controller trades it for the session that launch runs under, with no Dispatch token and
// DISPATCH_TOKEN_BROKER=1: a fresh launch under the id the runtime chose (`--session-id`), a
// resume under the id its claim recorded (`--resume`), and a fresh session that replaces it under
// a new id of its own, the runtime naming each session for the daemon to register for the pod
// (LaunchSession). An issue pod launched beside it carries no exchange token, and its role the
// shared bearer.
func TestTheControllerTradesForItsOwnSessionAcrossAResumeAndAFreshSession(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(exchangeConfigurations()[2].edit))
	spec := controllerSpec(t)
	loc := g.spawn(spec)
	issue := g.spawn(workerSpec(t))
	if found := exchangeTokenVolumes(g.pod(loc.Sandbox.Name).Spec, testExchangeAudience); len(found) != 1 {
		t.Fatalf("the controller's pod projects %+v for the exchange, want its one token", found)
	}
	if found := exchangeTokenVolumes(g.pod(issue.Sandbox.Name).Spec, testExchangeAudience); len(found) > 0 {
		t.Errorf("the issue pod projects %+v for the exchange, want none under the setting", found)
	}
	if got := dispatchCredentialOf(lastStart(t, g, workerToken)); got != viaBearer {
		t.Errorf("the issue role's launch hands it %s, want %s", got, viaBearer)
	}
	trades := func(what string, at runtime.Locator, flag string) string {
		t.Helper()
		session, named := g.r.LaunchSession(at)
		if !named {
			t.Fatalf("LaunchSession names no session for %s, which trades under the one it runs", what)
		}
		start := lastStart(t, g, controllerToken)
		if got := dispatchCredentialOf(start); got != viaBroker {
			t.Errorf("%s hands the controller %s, want %s", what, got, viaBroker)
		}
		if got, want := sessionWords(start.Argv), []string{flag, session}; !slices.Equal(got, want) {
			t.Errorf("%s names its session as %q, want %q", what, got, want)
		}
		return session
	}
	first := trades("the controller's first launch", loc, "--session-id")

	resumed, err := g.r.Resume(g.ctx, &loc, resumeAt(spec, controllerSession, recordedSessionID))
	if err != nil {
		t.Fatalf("Resume the controller: %v", err)
	}
	if session := trades("the controller's resume", resumed, "--resume"); session != recordedSessionID {
		t.Errorf("the controller's resume trades under %s, want the session its claim recorded, %s", session, recordedSessionID)
	}

	fresh, err := g.r.Spawn(g.ctx, nextGeneration(spec, 3))
	if err != nil {
		t.Fatalf("the controller's fresh session: %v", err)
	}
	if session := trades("the controller's fresh session", fresh, "--session-id"); session == first || session == recordedSessionID {
		t.Errorf("the controller's fresh session trades under %s, an earlier launch's session, want one of its own", session)
	}
}

// The runtime refuses the setting where it cannot hold: with no exchange audience to narrow, beside
// the broker, under which every pod carries the identity already, with no shared bearer for every
// other launch to carry, and beside a daemon that holds no Envoy bearer, whose issue roles would
// then reach the listener with nothing. The control is the setting beside the bearer and the
// audience, which configures.
func TestTheControllerOnlyExchangeNeedsTheAudienceAndTheBearer(t *testing.T) {
	t.Parallel()
	on := exchangeConfigurations()[2].edit
	for name, tc := range map[string]struct {
		move func(*Options)
		want string
	}{
		"no exchange audience": {func(o *Options) {
			on(o)
			o.AgentSecrets.ExchangeAudience = ""
		}, "ControllerOnlyExchange is set but AgentSecrets names no exchange audience"},
		"beside the broker": {func(o *Options) {
			on(o)
			o.Dispatch = DispatchCredential{Broker: true}
		}, "ControllerOnlyExchange is set beside Dispatch.Broker"},
		"no Dispatch at all": {func(o *Options) {
			on(o)
			o.DispatchURL, o.Dispatch = "", DispatchCredential{}
		}, "ControllerOnlyExchange is set with no Dispatch.Bearer"},
		"beside a daemon that holds no Envoy bearer": {func(o *Options) {
			on(o)
			o.ListenerBroker = true
		}, "ControllerOnlyExchange is set beside ListenerBroker"},
		"control: the audience and the bearer": {on, ""},
	} {
		t.Run(name, func(t *testing.T) {
			opts := goldenOptions()
			tc.move(&opts)
			_, err := configure(opts)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("configure = %v, want it configured", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("configure = %v, want a refusal containing %q", err, tc.want)
			}
		})
	}
}

// The operator's pod reaches the controller's pod as it reaches every other, so under the setting
// the exchange identity's variables and DISPATCH_TOKEN_BROKER, which the runtime tells the
// controller, are Legion's there, and an operator's pod env that sets one is refused, naming the
// controller's pod and the setting.
func TestTheOperatorsPodMayNotSetWhatTheControllerAloneIsTold(t *testing.T) {
	t.Parallel()
	for _, name := range []string{identityVariable, tokenFileVariable, shimwire.DispatchTokenBrokerVariable} {
		err := CheckPod(Pod{Env: map[string]string{name: "operator"}}, claim.Roles, nil, testOptions().Tools, nil, nil, ompsessions.Store{}, ControllerExchange)
		want := "runtime.kubernetes.pod.env sets " + name + ", which Legion's runtime sets in the daemon-launched controller's pod under controller_only_exchange"
		if err == nil || err.Error() != want {
			t.Errorf("CheckPod with %s in the pod env = %v, want %q", name, err, want)
		}
	}
}
