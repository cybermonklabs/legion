package sandbox

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

func TestAKeptPodReadsAnUncleanEntryAsThePathItNames(t *testing.T) {
	t.Parallel()
	built := func(o *Options) {
		operatorTells(o, sharedOverlay)
		mountOverlay(o, "operator-overlay", sharedOverlay, "overlay.yml")
		mountOverlay(o, "role-tester", testerOverlay, "role-tester.yml")
		o.RoleConfigFiles = map[claim.Role][]string{claim.RoleTester: {testerOverlay}}
	}
	before := configuredRuntime(t, built)
	template := before.podTemplate(launchOf(t, before, workerSpec(t)))
	delete(template.Metadata.Annotations, settingsOverlaysAnnotation)
	s := &sandbox{Spec: sandboxSpec{PodTemplate: template}}
	keptUnder := func(t *testing.T, now func(*Options)) keptPod {
		t.Helper()
		after := configuredRuntime(t, now)
		kept, readable := after.keptBy(s, "", launchOf(t, after, workerSpec(t)))
		if !readable {
			t.Fatal("keptBy could not read the kept pod's template")
		}
		return kept
	}
	names := func(entries []string, spelled, clean string) bool {
		return slices.Contains(entries, spelled) || slices.Contains(entries, clean)
	}

	for _, spelled := range []string{"/etc/legion-operator//project.yml", "/etc/legion-operator/./project.yml"} {
		kept := keptUnder(t, func(o *Options) {
			built(o)
			operatorTells(o, sharedOverlay, spelled)
			mountOverlay(o, "operator-project", projectOverlay, "project.yml")
		})
		if names(kept.told, spelled, projectOverlay) {
			t.Errorf("the kept pod's tester is told %q: %q names %s, which the configuration mounts and the pod does not, and Oh My Pi refuses to start on it", kept.told, spelled, projectOverlay)
		}
		if !slices.ContainsFunc(kept.leftOut, func(entry string) bool {
			return (strings.Contains(entry, spelled) || strings.Contains(entry, projectOverlay)) && strings.HasSuffix(entry, ": "+addedSinceReason)
		}) {
			t.Errorf("the launch leaves out %q, want %q named as %q", kept.leftOut, spelled, addedSinceReason)
		}
	}

	for _, spelled := range []string{"/etc/legion-operator//overlay.yml", "/etc/legion-operator/./overlay.yml"} {
		kept := keptUnder(t, func(o *Options) {
			built(o)
			operatorTells(o, spelled)
		})
		if !names(kept.told, spelled, sharedOverlay) {
			t.Errorf("the kept pod's tester is told %q, want %q among it: it names %s, which the pod holds", kept.told, spelled, sharedOverlay)
		}
		if len(kept.leftOut) > 0 {
			t.Errorf("the launch leaves out %q, want nothing: the pod holds every entry", kept.leftOut)
		}
	}
}
