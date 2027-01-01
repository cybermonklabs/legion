package sandbox

import (
	"encoding/json"
	"net/url"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

const smokeRepositoryPair = ",legion.repository=sjawhar%2Flegion-smoke"

const operatorSpendAttributes = "acme.project=legion,acme.lane=legion-infra,acme.credential=gateway,acme.person=sami@example.com"

func TestEveryLaunchCarriesTheOperatorsSpendAttributesWithItsOwnIssueAndRole(t *testing.T) {
	t.Parallel()
	opts := testOptions()
	opts.Pod = Pod{Env: map[string]string{runtime.SpendAttributesVariable: operatorSpendAttributes}}
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		spec runtime.SpawnSpec
		want string
	}{
		"a worker":             {workerSpec(t), operatorSpendAttributes + ",legion.issue=" + testTree + ",legion.role=tester" + smokeRepositoryPair},
		"a Claude Code worker": {claudeWorkerSpec(t), operatorSpendAttributes + ",legion.issue=" + testTree + ",legion.role=tester" + smokeRepositoryPair},
		"the controller":       {controllerSpec(t), operatorSpendAttributes + ",legion.role=controller"},
	} {
		t.Run(name, func(t *testing.T) {
			var carried []string
			for _, entry := range workerOf(t, r, tc.spec).Env {
				if entry.Name == runtime.SpendAttributesVariable {
					carried = append(carried, entry.Value)
				}
			}
			if len(carried) != 1 || carried[0] != tc.want {
				t.Errorf("%s carries %s %q, want exactly one pair, %q", name, runtime.SpendAttributesVariable, carried, tc.want)
			}
		})
	}
}

func TestTheImageProbeIsToldTheOperatorsSpendAttributesAlone(t *testing.T) {
	t.Parallel()
	opts := goldenOptions()
	opts.Pod = Pod{Env: map[string]string{runtime.SpendAttributesVariable: operatorSpendAttributes}}
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	var carried []string
	for _, entry := range r.probeManifest(probeSandboxName, ImageProbe{Contract: 3}, time.Now()).Spec.PodTemplate.Spec.Containers[0].Env {
		if entry.Name == runtime.SpendAttributesVariable {
			carried = append(carried, entry.Value)
		}
	}
	if len(carried) != 1 || carried[0] != operatorSpendAttributes {
		t.Fatalf("the probe container carries %s %q, want exactly one pair, the operator's own %q",
			runtime.SpendAttributesVariable, carried, operatorSpendAttributes)
	}
	if strings.Contains(carried[0], runtime.SpendIssueAttribute) || strings.Contains(carried[0], runtime.SpendRoleAttribute) {
		t.Errorf("the probe container carries %s = %q, want no %s and no %s: it runs no role and serves no issue",
			runtime.SpendAttributesVariable, carried[0], runtime.SpendIssueAttribute, runtime.SpendRoleAttribute)
	}
}

func TestAGenerationsChildProcessReadsTheComposedSpendAttributes(t *testing.T) {
	t.Parallel()
	opts := testOptions()
	opts.Pod = Pod{Env: map[string]string{runtime.SpendAttributesVariable: operatorSpendAttributes}}
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		spec       runtime.SpawnSpec
		want       string
		repository string
	}{
		"a worker":       {workerSpec(t), operatorSpendAttributes + ",legion.issue=" + testTree + ",legion.role=tester" + smokeRepositoryPair, "sjawhar/legion-smoke"},
		"the controller": {controllerSpec(t), operatorSpendAttributes + ",legion.role=controller", ""},
	} {
		t.Run(name, func(t *testing.T) {
			_, plain := r.launchEnvironment(launchOf(t, r, tc.spec))
			child := exec.Command("/bin/sh", "-c", `printf '%s' "${`+runtime.SpendAttributesVariable+`-unset}"`)
			child.Env = plain
			read, err := child.Output()
			if err != nil {
				t.Fatalf("the child of %s's start command: %v", name, err)
			}
			t.Logf("%s: its child process read %s=%s", name, runtime.SpendAttributesVariable, read)
			if string(read) != tc.want {
				t.Errorf("the child of %s read %s=%q, want %q", name, runtime.SpendAttributesVariable, read, tc.want)
			}
			if got, named := detectedAttributes(t, string(read))["legion.repository"]; got != tc.repository || named != (tc.repository != "") {
				t.Errorf("the detector reads legion.repository=%q (named: %t) out of %q, want %q", got, named, read, tc.repository)
			}
		})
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

func TestTheComposedSpendAttributesTravelInTheStartCommandAndNoPodSpecification(t *testing.T) {
	t.Parallel()
	opts := testOptions()
	opts.Pod = Pod{Env: map[string]string{runtime.SpendAttributesVariable: operatorSpendAttributes}}
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	l := launchOf(t, r, workerSpec(t))
	_, plain := r.launchEnvironment(l)
	var carried []string
	for _, pair := range plain {
		if strings.HasPrefix(pair, runtime.SpendAttributesVariable+"=") {
			carried = append(carried, pair)
		}
	}
	t.Logf("the generation's start command carries: %s", strings.Join(carried, " "))
	want := runtime.SpendAttributesVariable + "=" + operatorSpendAttributes + ",legion.issue=" + testTree + ",legion.role=tester" + smokeRepositoryPair
	if len(carried) != 1 || carried[0] != want {
		t.Errorf("the start command carries %q, want exactly one pair, %q", carried, want)
	}
	template := r.podTemplate(l)
	container := containerNamed(t, template.Spec, l.kind.container())
	var sources []string
	podUID := "no POD_UID at all"
	for _, entry := range container.Env {
		switch {
		case entry.ValueFrom != nil && entry.ValueFrom.FieldRef != nil:
			sources = append(sources, entry.Name+" from the downward API's "+entry.ValueFrom.FieldRef.FieldPath)
			if entry.Name == "POD_UID" {
				podUID = entry.ValueFrom.FieldRef.FieldPath
			}
		case entry.ValueFrom != nil:
			sources = append(sources, entry.Name+" from "+entry.ValueFrom.String())
		default:
			sources = append(sources, entry.Name+"="+entry.Value)
		}
	}
	t.Logf("the pod specification's %s container carries: %s", container.Name, strings.Join(sources, ", "))
	if podUID != "metadata.uid" {
		t.Errorf("the %s container carries POD_UID from %q, want the downward API's metadata.uid: it is the control this read tells the pod specification by",
			container.Name, podUID)
	}
	encoded, err := json.Marshal(template)
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{runtime.SpendAttributesVariable, operatorSpendAttributes} {
		if strings.Contains(string(encoded), text) {
			t.Errorf("the pod template names %q: the composed value travels in the generation's start command alone, so that no role already running is restarted for it", text)
		}
	}
}
