package tmux

import (
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
)

const operatorSpendAttributes = "acme.project=legion,acme.lane=legion-infra,acme.credential=gateway,acme.person=sami@example.com"

func TestEveryPaneCarriesTheOperatorsSpendAttributesWithItsOwnIssueAndRole(t *testing.T) {
	t.Parallel()
	tree := testSpec()
	inArms := testSpec()
	inArms.Variants = []runtime.Variant{{Experiment: "memory", Name: "none"}, {Experiment: "alpha", Name: "on"}}
	controller := controllerSpec(t, "omp")
	controller.Env = nil
	for name, tc := range map[string]struct {
		spec runtime.SpawnSpec
		want string
	}{
		"a tree pane":             {tree, operatorSpendAttributes + ",legion.issue=LEGION-43,legion.role=tester"},
		"a tree pane in two arms": {inArms, operatorSpendAttributes + ",legion.issue=LEGION-43,legion.role=tester,legion.arms=memory%3Anone%2Calpha%3Aon"},
		"a controller pane":       {controller, operatorSpendAttributes + ",legion.role=controller"},
	} {
		t.Run(name, func(t *testing.T) {
			in := PaneInputs{
				StateDir: "/state", Workspace: "/state/workspaces/LEGION-43", DaemonURL: "http://127.0.0.1:13370",
				EnvoyURL:    "http://127.0.0.1:9020",
				OperatorEnv: map[string]string{runtime.SpendAttributesVariable: operatorSpendAttributes},
			}
			var carried []string
			pairs := panePairs(tc.spec, in, secretFiles("/state", tc.spec))
			for i := 1; i < len(pairs); i += 2 {
				if value, ok := strings.CutPrefix(pairs[i], runtime.SpendAttributesVariable+"="); ok {
					carried = append(carried, value)
				}
			}
			if len(carried) != 1 || carried[0] != tc.want {
				t.Errorf("%s carries %s %q, want exactly one pair, %q", name, runtime.SpendAttributesVariable, carried, tc.want)
			}
		})
	}
	in := PaneInputs{StateDir: "/state", OperatorEnv: map[string]string{runtime.SpendAttributesVariable: operatorSpendAttributes}}
	for _, pair := range panePairs(controller, in, secretFiles("/state", controller)) {
		if strings.HasPrefix(pair, runtime.SpendAttributesVariable+"=") && strings.Contains(pair, runtime.SpendIssueAttribute) {
			t.Errorf("a controller pane is told %q, want no %s", pair, runtime.SpendIssueAttribute)
		}
	}
}

func TestCheckPaneEnvAcceptsTheOperatorsSpendAttributes(t *testing.T) {
	t.Parallel()
	if err := refusedPaneVariables(map[string]string{runtime.SpendAttributesVariable: operatorSpendAttributes}, nil); err != nil {
		t.Errorf("CheckOperatorNames with the operator's own spend attributes: %v", err)
	}
}

func TestNewRefusesAProviderKeyOfTheComposedSpendAttributes(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	dir := filepath.Join(stateDir, "secrets", "provider-env")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, runtime.SpendAttributesVariable), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := New(Options{
		Project: "omp", StateDir: stateDir, StreamAddress: "unix:///s", DaemonURL: "http://127.0.0.1:1",
		EnvoyURL: "http://127.0.0.1:2", Launchers: ompOnly("omp"), StopGrace: time.Second, ProbeInterval: time.Second,
		Conns: fake.NewConns(), Environ: []string{"PATH=/usr/bin:/bin"},
		Executable: func() (string, error) { return "/opt/legion", nil }, ProviderEnvDir: dir, GitHubBundles: appauth.BundlesOf(staticCredential),
		ControllerCredential: staticControllerCredential, GH: fakeGH, ClaimRepository: acmeWidgets, ClaimRole: claimNamedRole,
	})
	want := "tmux runtime: provider key " + runtime.SpendAttributesVariable + " is a variable every pane already carries"
	if err == nil || err.Error() != want {
		t.Fatalf("New = %v, want %q", err, want)
	}
}

func TestAPanesChildProcessReadsTheComposedSpendAttributes(t *testing.T) {
	t.Parallel()
	spec := testSpec()
	in := PaneInputs{
		StateDir: t.TempDir(), Workspace: "/state/workspaces/LEGION-43", DaemonURL: "http://127.0.0.1:13370",
		EnvoyURL:    "http://127.0.0.1:9020",
		OperatorEnv: map[string]string{runtime.SpendAttributesVariable: operatorSpendAttributes},
	}
	variables, err := PaneVariables(spec, in, secretFiles(in.StateDir, spec))
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command("/bin/sh", "-c", `printf '%s' "${`+runtime.SpendAttributesVariable+`-unset}"`)
	child.Env = variables
	read, err := child.Output()
	if err != nil {
		t.Fatalf("the child of a pane's variables: %v", err)
	}
	t.Logf("a pane's child process read %s=%s", runtime.SpendAttributesVariable, read)
	want := operatorSpendAttributes + ",legion.issue=LEGION-43,legion.role=tester"
	if string(read) != want {
		t.Errorf("a pane's child read %s=%q, want %q", runtime.SpendAttributesVariable, read, want)
	}
	if !strings.HasPrefix(string(read), operatorSpendAttributes+",legion.") {
		t.Errorf("a pane's child read %s=%q, want the operator's own %q first and the daemon's pairs after it: the detector assigns last-wins",
			runtime.SpendAttributesVariable, read, operatorSpendAttributes)
	}
}

func TestAPanesChildProcessReadsTheRepositoryItsIssueWorksIn(t *testing.T) {
	t.Parallel()
	spec := testSpec()
	spec.Repository = ghrepo.MustParse("acme/widgets")
	in := PaneInputs{
		StateDir: t.TempDir(), Workspace: "/state/workspaces/acme/widgets/legion-43", DaemonURL: "http://127.0.0.1:13370",
		EnvoyURL:    "http://127.0.0.1:9020",
		OperatorEnv: map[string]string{runtime.SpendAttributesVariable: operatorSpendAttributes},
	}
	variables, err := PaneVariables(spec, in, secretFiles(in.StateDir, spec))
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command("/bin/sh", "-c", `printf '%s' "${`+runtime.SpendAttributesVariable+`-unset}"`)
	child.Env = variables
	read, err := child.Output()
	if err != nil {
		t.Fatalf("the child of a pane's variables: %v", err)
	}
	t.Logf("a pane's child process read %s=%s", runtime.SpendAttributesVariable, read)
	want := operatorSpendAttributes + ",legion.issue=LEGION-43,legion.role=tester,legion.repository=acme%2Fwidgets"
	if string(read) != want {
		t.Errorf("a pane's child read %s=%q, want %q", runtime.SpendAttributesVariable, read, want)
	}
	if got := detectedAttributes(t, string(read))["legion.repository"]; got != "acme/widgets" {
		t.Errorf("the detector reads legion.repository=%q out of %q, want %q", got, read, "acme/widgets")
	}
}

func detectedAttributes(t *testing.T, value string) map[string]string {
	t.Helper()
	attrs := map[string]string{}
	for _, member := range strings.Split(value, ",") {
		if strings.TrimSpace(member) == "" {
			continue
		}
		key, encoded, found := strings.Cut(member, "=")
		if !found || strings.Contains(encoded, "=") {
			t.Fatalf("the detector throws on member %q of %q: it does not split on = into exactly two parts", member, value)
		}
		decoded, err := url.PathUnescape(strings.TrimSpace(encoded))
		if err != nil {
			t.Fatalf("the detector throws on the value of member %q of %q: %v", member, value, err)
		}
		attrs[strings.TrimSpace(key)] = decoded
	}
	return attrs
}
