package sandbox

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

// An entry of the operator's PI_CONFIG_FILES is a path Oh My Pi opens as the kernel resolves it,
// so a doubled slash or a `.` part names the same file as the clean path, and the held test reads
// the entry as that path. The loader refuses an unclean role or arm overlay, but not an unclean
// entry of pod.env's PI_CONFIG_FILES. The pod was built under the shared overlay and the tester's
// own, and its template carries no record, as a pod made before the record. The restarted
// daemon's configuration adds the project's overlay with its volume and mount, which the kept pod
// lacks, and spells the new entry with redundant parts: the pod holds no file there, and Oh My Pi
// refuses to start on it, so the entry is left out, as its clean spelling is, and named so. An
// unclean spelling of the shared overlay, whose file the pod holds, is told, and nothing is left
// out.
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
