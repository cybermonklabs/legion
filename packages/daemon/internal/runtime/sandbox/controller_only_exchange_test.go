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
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const sharedDispatchBearer = "dispatch-bearer"

type exchangeConfiguration struct {
	name string
	edit func(*Options)
}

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
		{"1", deployment("", bearer, false)},
		{"2", deployment(testExchangeAudience, bearer, false)},
		{"3", deployment(testExchangeAudience, bearer, true)},
		{"4", deployment(testExchangeAudience, broker, false)},
		{"5", deployment(testExchangeAudience, broker, false)},
	}
}

type exchangeView struct {
	Account                     string
	Enrolled, Exchange, Mounted bool
	Trades                      bool
	Dispatch                    string
}

const (
	viaBearer = "the shared bearer"
	viaBroker = "its own trade at the broker"
)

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
	return fmt.Sprintf("shared bearer carried: %t, token pointer: %t, broker mode: %q", carried && token == sharedDispatchBearer, pointed, broker)
}

func exchangeViewOf(t *testing.T, r *Runtime, spec runtime.SpawnSpec) (exchangeView, corev1.PodSpec) {
	t.Helper()
	l := launchOf(t, r, spec)
	if err := r.dispatchCredential(&l, nil); err != nil {
		t.Fatalf("settle %s's Dispatch credential: %v", spec.Role, err)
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
	wants := [][2]exchangeView{
		{issue, controller},
		{carrying(issue), carrying(controller)},
		{issue, brokered(carrying(controller))},
		{brokered(carrying(issue)), brokered(carrying(controller))},
		{brokered(carrying(issue)), brokered(carrying(controller))},
	}
	pods := make([][2]corev1.PodSpec, len(wants))
	for i, c := range exchangeConfigurations() {
		opts := goldenOptions()
		c.edit(&opts)
		r, err := configure(opts)
		if err != nil {
			t.Fatalf("configure %s: %v", c.name, err)
		}
		for j, spec := range []runtime.SpawnSpec{workerSpec(t), controllerSpec(t)} {
			view, pod := exchangeViewOf(t, r, spec)
			pods[i][j] = pod
			if view != wants[i][j] {
				t.Errorf("configuration %s, %s: %+v, want %+v", c.name, spec.Role, view, wants[i][j])
			}
		}
	}
	for _, same := range []struct {
		what string
		a, b corev1.PodSpec
	}{
		{"3's issue pod and 1's", pods[2][0], pods[0][0]},
		{"3's controller pod and 2's", pods[2][1], pods[1][1]},
		{"5's issue pod and 4's", pods[4][0], pods[3][0]},
		{"5's controller pod and 4's", pods[4][1], pods[3][1]},
	} {
		if !reflect.DeepEqual(same.a, same.b) {
			t.Errorf("%s differ", same.what)
		}
	}
}

func TestTheControllerTradesForItsOwnSessionAcrossAResumeAndAFreshSession(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(exchangeConfigurations()[2].edit))
	spec := controllerSpec(t)
	loc := g.spawn(spec)
	issue := g.spawn(workerSpec(t))
	if found := exchangeTokenVolumes(g.pod(loc.Sandbox.Name).Spec, testExchangeAudience); len(found) != 1 {
		t.Fatalf("controller has %d exchange projections, want 1", len(found))
	}
	if found := exchangeTokenVolumes(g.pod(issue.Sandbox.Name).Spec, testExchangeAudience); len(found) != 0 {
		t.Errorf("issue pod has %d exchange projections, want 0", len(found))
	}
	if got := dispatchCredentialOf(lastStart(t, g, workerToken)); got != viaBearer {
		t.Errorf("issue credential = %s, want %s", got, viaBearer)
	}
	trades := func(at runtime.Locator, flag string) string {
		t.Helper()
		session, named := g.r.LaunchSession(at)
		if !named {
			t.Fatal("controller launch names no session")
		}
		start := lastStart(t, g, controllerToken)
		if got := dispatchCredentialOf(start); got != viaBroker {
			t.Errorf("controller credential = %s, want %s", got, viaBroker)
		}
		if got, want := sessionWords(start.Argv), []string{flag, session}; !slices.Equal(got, want) {
			t.Errorf("session arguments = %q, want %q", got, want)
		}
		return session
	}
	first := trades(loc, "--session-id")
	resumed, err := g.r.Resume(g.ctx, &loc, resumeAt(spec, controllerSession, recordedSessionID))
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if got := trades(resumed, "--resume"); got != recordedSessionID {
		t.Errorf("resumed session = %s, want %s", got, recordedSessionID)
	}
	fresh, err := g.r.Spawn(g.ctx, nextGeneration(spec, 3))
	if err != nil {
		t.Fatalf("fresh session: %v", err)
	}
	if got := trades(fresh, "--session-id"); got == first || got == recordedSessionID {
		t.Errorf("fresh launch reused an earlier session %s", got)
	}
}

func TestTheControllerOnlyExchangeNeedsTheAudienceAndTheBearer(t *testing.T) {
	t.Parallel()
	on := exchangeConfigurations()[2].edit
	for name, tc := range map[string]struct {
		move func(*Options)
		want string
	}{
		"no audience":     {func(o *Options) { on(o); o.AgentSecrets.ExchangeAudience = "" }, "ControllerOnlyExchange is set but AgentSecrets names no exchange audience"},
		"global broker":   {func(o *Options) { on(o); o.Dispatch = DispatchCredential{Broker: true} }, "ControllerOnlyExchange is set beside Dispatch.Broker"},
		"no bearer":       {func(o *Options) { on(o); o.DispatchURL, o.Dispatch = "", DispatchCredential{} }, "ControllerOnlyExchange is set with no Dispatch.Bearer"},
		"listener broker": {func(o *Options) { on(o); o.ListenerBroker = true }, "ControllerOnlyExchange is set beside ListenerBroker"},
		"valid":           {on, ""},
	} {
		t.Run(name, func(t *testing.T) {
			opts := goldenOptions()
			tc.move(&opts)
			_, err := configure(opts)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("configure = %v, want %q", err, tc.want)
			}
		})
	}
}
