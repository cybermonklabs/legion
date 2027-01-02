package runtime

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

const (
	tmuxLocatorJSON = `{"runtime":"tmux","claim":"legion-omp-legion-208-tester",` +
		`"incarnation":"31847:918273","tmux":{"window":"@3","pane":"%41"}}`
	sandboxLocatorJSON = `{"runtime":"sandbox","claim":"legion-omp-legion-208-tester",` +
		`"incarnation":"3f2b1c7e-9a4d-4f1b-8c2e-7d6a5b4c3e2f/7",` +
		`"sandbox":{"namespace":"legion","name":"legion-omp-legion-208","podUid":"3f2b1c7e-9a4d-4f1b-8c2e-7d6a5b4c3e2f","container":"roles","generation":7}}`
	controllerLocatorJSON = `{"runtime":"sandbox","claim":"legion-omp-controller",` +
		`"incarnation":"9d2a6f13-7c48-4e0b-b5a9-1f8e3d6c2a57/3",` +
		`"sandbox":{"namespace":"legion","name":"legion-omp-controller","podUid":"9d2a6f13-7c48-4e0b-b5a9-1f8e3d6c2a57","container":"controller","generation":3}}`
)

func tmuxLocator() Locator {
	return Locator{
		Runtime:     RuntimeTmux,
		Claim:       claim.Token("legion-omp-legion-208-tester"),
		Incarnation: "31847:918273",
		Tmux:        &TmuxLocator{Window: "@3", Pane: "%41"},
	}
}

func sandboxLocator() Locator {
	return Locator{
		Runtime:     RuntimeSandbox,
		Claim:       claim.Token("legion-omp-legion-208-tester"),
		Incarnation: "3f2b1c7e-9a4d-4f1b-8c2e-7d6a5b4c3e2f/7",
		Sandbox: &SandboxLocator{
			Namespace: "legion", Name: "legion-omp-legion-208", PodUID: "3f2b1c7e-9a4d-4f1b-8c2e-7d6a5b4c3e2f",
			Container: "roles", Generation: 7,
		},
	}
}

func controllerLocator() Locator {
	return Locator{
		Runtime:     RuntimeSandbox,
		Claim:       claim.ControllerToken("omp"),
		Incarnation: "9d2a6f13-7c48-4e0b-b5a9-1f8e3d6c2a57/3",
		Sandbox: &SandboxLocator{
			Namespace: "legion", Name: "legion-omp-controller", PodUID: "9d2a6f13-7c48-4e0b-b5a9-1f8e3d6c2a57",
			Container: "controller", Generation: 3,
		},
	}
}

func TestLocatorRoundTripsByteForByte(t *testing.T) {
	for _, testCase := range []struct {
		name    string
		locator Locator
		want    string
	}{
		{name: "tmux", locator: tmuxLocator(), want: tmuxLocatorJSON},
		{name: "sandbox", locator: sandboxLocator(), want: sandboxLocatorJSON},
		{name: "sandbox, the controller's", locator: controllerLocator(), want: controllerLocatorJSON},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			encoded, err := json.Marshal(testCase.locator)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if string(encoded) != testCase.want {
				t.Fatalf("locator json\n got: %s\nwant: %s", encoded, testCase.want)
			}

			var read Locator
			if err := json.Unmarshal([]byte(testCase.want), &read); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if err := read.Validate(); err != nil {
				t.Fatalf("validate a locator this package wrote: %v", err)
			}
			again, err := json.Marshal(read)
			if err != nil {
				t.Fatalf("marshal the locator read back: %v", err)
			}
			if string(again) != testCase.want {
				t.Fatalf("round trip\n got: %s\nwant: %s", again, testCase.want)
			}
		})
	}
}

func TestValidateRefusesALocatorNothingCouldBeActedOnThrough(t *testing.T) {
	for _, testCase := range []struct {
		name         string
		locator      Locator
		wantFragment string
	}{
		{
			name:         "no runtime",
			locator:      Locator{Claim: "legion-omp-legion-208-tester", Incarnation: "1:2", Tmux: &TmuxLocator{Window: "@3", Pane: "%41"}},
			wantFragment: "runtime",
		},
		{
			name:         "no claim",
			locator:      Locator{Runtime: RuntimeTmux, Incarnation: "1:2", Tmux: &TmuxLocator{Window: "@3", Pane: "%41"}},
			wantFragment: "claim",
		},
		{
			name:         "no incarnation",
			locator:      Locator{Runtime: RuntimeTmux, Claim: "legion-omp-legion-208-tester", Tmux: &TmuxLocator{Window: "@3", Pane: "%41"}},
			wantFragment: "incarnation",
		},
		{
			name: "a sandbox member under runtime tmux",
			locator: Locator{
				Runtime:     RuntimeTmux,
				Claim:       "legion-omp-legion-208-tester",
				Incarnation: "1:2",
				Sandbox:     &SandboxLocator{Namespace: "legion", Name: "pod"},
			},
			wantFragment: `runtime "tmux"`,
		},
		{
			name: "a tmux member under runtime sandbox",
			locator: Locator{
				Runtime:     RuntimeSandbox,
				Claim:       "legion-omp-legion-208-tester",
				Incarnation: "1:2",
				Tmux:        &TmuxLocator{Window: "@3", Pane: "%41"},
			},
			wantFragment: `runtime "sandbox"`,
		},
		{
			name: "both backend members",
			locator: Locator{
				Runtime:     RuntimeTmux,
				Claim:       "legion-omp-legion-208-tester",
				Incarnation: "1:2",
				Tmux:        &TmuxLocator{Window: "@3", Pane: "%41"},
				Sandbox:     &SandboxLocator{Namespace: "legion", Name: "pod"},
			},
			wantFragment: "exactly one",
		},
		{
			name:         "no backend member at all",
			locator:      Locator{Runtime: RuntimeTmux, Claim: "legion-omp-legion-208-tester", Incarnation: "1:2"},
			wantFragment: `runtime "tmux"`,
		},
		{
			name: "a runtime no backend answers to",
			locator: Locator{
				Runtime:     "kubernetes",
				Claim:       "legion-omp-legion-208-tester",
				Incarnation: "1:2",
				Sandbox:     &SandboxLocator{Namespace: "legion", Name: "pod"},
			},
			wantFragment: `"kubernetes"`,
		},
		{
			name: "a tmux member with no pane",
			locator: Locator{
				Runtime:     RuntimeTmux,
				Claim:       "legion-omp-legion-208-tester",
				Incarnation: "1:2",
				Tmux:        &TmuxLocator{Window: "@3"},
			},
			wantFragment: "pane",
		},
		{
			name: "a sandbox member with no name",
			locator: Locator{
				Runtime:     RuntimeSandbox,
				Claim:       "legion-omp-legion-208-tester",
				Incarnation: "3f2b1c7e",
				Sandbox:     &SandboxLocator{Namespace: "legion"},
			},
			wantFragment: "name",
		},
		{
			name: "the controller's process in the issue pod's container",
			locator: func() Locator {
				l := controllerLocator()
				l.Sandbox.Container = "roles"
				return l
			}(),
			wantFragment: `the controller's process runs in container "controller"`,
		},
		{
			name: "a workflow role's process in the controller's container",
			locator: func() Locator {
				l := sandboxLocator()
				l.Sandbox.Container = "controller"
				return l
			}(),
			wantFragment: `an issue pod's role runs in its one container "roles"`,
		},
		{
			name: "a workflow role's process in a container named for its role",
			locator: func() Locator {
				l := sandboxLocator()
				l.Sandbox.Container = "tester"
				return l
			}(),
			wantFragment: `an issue pod's role runs in its one container "roles"`,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			err := testCase.locator.Validate()
			if err == nil {
				t.Fatalf("validate: got nil, want a refusal naming %q", testCase.wantFragment)
			}
			if !strings.Contains(err.Error(), testCase.wantFragment) {
				t.Fatalf("refusal %q does not name %q", err, testCase.wantFragment)
			}
		})
	}
}

func TestLabelNamesThePodPaneOrClaim(t *testing.T) {
	for _, testCase := range []struct {
		name    string
		locator Locator
		want    string
	}{
		{
			name: "pod",
			locator: Locator{Runtime: RuntimeSandbox, Claim: "legion-legion-legion-209-implementer", Incarnation: "pod-uid/3",
				Sandbox: &SandboxLocator{Namespace: "legion", Name: "legion-legion-legion-209", PodUID: "pod-uid", Container: "roles", Generation: 3}},
			want: "pod legion-legion-legion-209/roles",
		},
		{
			name:    "pane",
			locator: Locator{Runtime: RuntimeTmux, Claim: "legion-legion-legion-209-implementer", Incarnation: "4242:1", Tmux: &TmuxLocator{Window: "@1", Pane: "%1"}},
			want:    "pane @1:%1",
		},
		{
			name:    "no process",
			locator: Locator{Claim: "legion-legion-legion-209-implementer"},
			want:    "claim legion-legion-legion-209-implementer",
		},
	} {
		if got := testCase.locator.Label(); got != testCase.want {
			t.Errorf("%s: Label() = %q, want %q", testCase.name, got, testCase.want)
		}
	}
}

func TestKnownRefusesALocatorThatIsNotItsClaims(t *testing.T) {
	loc := tmuxLocator()
	unaddressable := tmuxLocator()
	unaddressable.Tmux = nil
	for _, testCase := range []struct {
		name         string
		known        Known
		wantFragment string
	}{
		{name: "another claim's locator", known: Known{Claim: "legion-omp-legion-208-reviewer", Locator: &loc}, wantFragment: "legion-omp-legion-208-tester"},
		{name: "a locator nothing could be acted on through", known: Known{Claim: loc.Claim, Locator: &unaddressable}, wantFragment: "no tmux member"},
		{name: "no claim", known: Known{Locator: &loc}, wantFragment: "no claim token"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			err := testCase.known.Validate()
			if err == nil || !strings.Contains(err.Error(), testCase.wantFragment) {
				t.Fatalf("validate: got %v, want a refusal naming %q", err, testCase.wantFragment)
			}
		})
	}
	for _, known := range []Known{{Claim: loc.Claim, Locator: &loc}, {Claim: loc.Claim}} {
		if err := known.Validate(); err != nil {
			t.Errorf("validate %+v: %v", known, err)
		}
	}
}

const actorLocatorJSON = `{"runtime":"actors","claim":"legion-infra-infra-208-tester",` +
	`"incarnation":"0b7c2f3a-1d4e-4c5b-9a8f-6e7d5c4b3a21/4",` +
	`"actor":{"atespace":"legion-infra","name":"infra-208-qwertyab","uid":"0b7c2f3a-1d4e-4c5b-9a8f-6e7d5c4b3a21","role":"tester","roleGeneration":4}}`

func actorLocator() Locator {
	return Locator{
		Runtime: RuntimeActors, Claim: "legion-infra-infra-208-tester",
		Incarnation: ActorIncarnation("0b7c2f3a-1d4e-4c5b-9a8f-6e7d5c4b3a21", 4),
		Actor: &ActorLocator{Atespace: "legion-infra", Name: "infra-208-qwertyab", UID: "0b7c2f3a-1d4e-4c5b-9a8f-6e7d5c4b3a21",
			Role: claim.RoleTester, RoleGeneration: 4},
	}
}

func actorControllerLocator() Locator {
	return Locator{
		Runtime: RuntimeActors, Claim: claim.ControllerToken("infra"), Incarnation: ActorIncarnation("c0ffee00-uid", 2),
		Actor: &ActorLocator{Atespace: "legion-infra", Name: "controller-zzzzzzzz", UID: "c0ffee00-uid", Role: claim.RoleController, RoleGeneration: 2},
	}
}

// An actor locator round-trips byte for byte, validates for an issue's role and for the
// controller, and names the actor in its label.
func TestActorLocatorRoundTripsAndValidates(t *testing.T) {
	var decoded Locator
	if err := json.Unmarshal([]byte(actorLocatorJSON), &decoded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, actorLocator()) {
		t.Fatalf("decoded %+v, want %+v", decoded, actorLocator())
	}
	encoded, err := json.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != actorLocatorJSON {
		t.Fatalf("encoded %s, want %s", encoded, actorLocatorJSON)
	}
	for _, loc := range []Locator{actorLocator(), actorControllerLocator()} {
		if err := loc.Validate(); err != nil {
			t.Errorf("validate %s: %v", loc.Claim, err)
		}
	}
	if got, want := actorLocator().Label(), "actor legion-infra/infra-208-qwertyab"; got != want {
		t.Errorf("Label() = %q, want %q", got, want)
	}
	if got, want := ActorIncarnation("uid-1", 12), "uid-1/12"; got != want {
		t.Errorf("ActorIncarnation = %q, want %q", got, want)
	}
}

// An actor locator that names no whole actor, a stale incarnation, a role its claim does not
// run, or a second backend member is refused.
func TestActorLocatorRefusesWhatNoActorCouldRun(t *testing.T) {
	edit := func(base func() Locator, change func(*Locator)) Locator {
		l := base()
		change(&l)
		return l
	}
	for _, testCase := range []struct {
		name         string
		locator      Locator
		wantFragment string
	}{
		{"no actor member", edit(actorLocator, func(l *Locator) { l.Actor = nil }), `runtime "actors" with no actor member`},
		{"no atespace", edit(actorLocator, func(l *Locator) { l.Actor.Atespace = "" }), "no atespace"},
		{"no actor name", edit(actorLocator, func(l *Locator) { l.Actor.Name = "" }), "no actor name"},
		{"no actor UID", edit(actorLocator, func(l *Locator) { l.Actor.UID = "" }), "no actor UID"},
		{"no role generation", edit(actorLocator, func(l *Locator) { l.Actor.RoleGeneration = 0 }), "no role generation"},
		{"an incarnation of another generation", edit(actorLocator, func(l *Locator) { l.Actor.RoleGeneration = 5 }), "actor incarnation"},
		{"an incarnation of another actor", edit(actorLocator, func(l *Locator) { l.Actor.UID = "another-uid" }), "actor incarnation"},
		{"the controller's role under an issue's claim", edit(actorLocator, func(l *Locator) { l.Actor.Role = claim.RoleController }), "is not a role of an issue"},
		{"an issue's role under the controller's claim", edit(actorControllerLocator, func(l *Locator) { l.Actor.Role = claim.RoleTester }), "the controller's claim runs the role"},
		{"a claim of neither", edit(actorLocator, func(l *Locator) { l.Claim = "nobody" }), "neither the controller's nor an issue's"},
		{"an actor and a sandbox member", edit(actorLocator, func(l *Locator) { l.Sandbox = &SandboxLocator{Namespace: "legion", Name: "pod"} }), "exactly one"},
		{"an actor member under runtime sandbox", edit(actorLocator, func(l *Locator) { l.Runtime = RuntimeSandbox }), `runtime "sandbox"`},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			err := testCase.locator.Validate()
			if err == nil || !strings.Contains(err.Error(), testCase.wantFragment) {
				t.Fatalf("validate: got %v, want a refusal naming %q", err, testCase.wantFragment)
			}
		})
	}
}

// SameLauncherRun compares a pod member whole, and an actor member without its role: the role is the
// claim's, and a search after a restart names it from the claim's slot. A pane names no launcher's run,
// and a pod's run is never an actor's. Each case that is not the same run changes one field of it.
func TestSameLauncherRunComparesThePodOrTheActorAndItsRoleGeneration(t *testing.T) {
	edit := func(base func() Locator, change func(*Locator)) Locator {
		l := base()
		change(&l)
		return l
	}
	for _, testCase := range []struct {
		name string
		a, b Locator
		same bool
	}{
		{"the same pod", sandboxLocator(), sandboxLocator(), true},
		{"another pod name", sandboxLocator(), edit(sandboxLocator, func(l *Locator) { l.Sandbox.Name = "legion-omp-legion-209" }), false},
		{"another pod UID", sandboxLocator(), edit(sandboxLocator, func(l *Locator) { l.Sandbox.PodUID = "another-uid" }), false},
		{"another pod generation", sandboxLocator(), edit(sandboxLocator, func(l *Locator) { l.Sandbox.Generation = 8 }), false},
		{"the same actor", actorLocator(), actorLocator(), true},
		{"the same actor under its slot's name for the role", actorLocator(), edit(actorLocator, func(l *Locator) { l.Actor.Role = "tester-2" }), true},
		{"another atespace", actorLocator(), edit(actorLocator, func(l *Locator) { l.Actor.Atespace = "legion-other" }), false},
		{"another actor name", actorLocator(), edit(actorLocator, func(l *Locator) { l.Actor.Name = "infra-208-zxcvbnm" }), false},
		{"another actor UID", actorLocator(), edit(actorLocator, func(l *Locator) { l.Actor.UID = "another-uid" }), false},
		{"another role generation", actorLocator(), edit(actorLocator, func(l *Locator) { l.Actor.RoleGeneration = 5 }), false},
		{"a pod and an actor", sandboxLocator(), actorLocator(), false},
		{"an actor and a pod", actorLocator(), sandboxLocator(), false},
		{"a pane", tmuxLocator(), tmuxLocator(), false},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			if got := testCase.a.SameLauncherRun(testCase.b); got != testCase.same {
				t.Fatalf("SameLauncherRun(%+v, %+v) = %t, want %t", testCase.a, testCase.b, got, testCase.same)
			}
		})
	}
}
