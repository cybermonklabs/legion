package sandbox

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"maps"
	"path"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// The settings overlays of the tests below, as a deployment mounts them: each a file under
// /etc/legion-operator, mounted by subPath from a ConfigMap volume of its own whose items list the
// key the mount reaches (mountOverlay), so a kept pod's template shows that the pod holds it.
// imageOverlay is a file no mount holds, in a pod or in a configuration: a file of the image.
const (
	sharedOverlay   = "/etc/legion-operator/overlay.yml"
	projectOverlay  = "/etc/legion-operator/project.yml"
	testerOverlay   = "/etc/legion-operator/role-tester.yml"
	reviewerOverlay = "/etc/legion-operator/role-reviewer.yml"
	armOverlay      = "/etc/legion-operator/alpha.yml"
	imageOverlay    = "/opt/legion-test/image.yml"
)

// The reason a role started in a kept pod with a record is not told an entry the configuration
// names and the record does not.
const notRecordedReason = "not in the pod's record"

// leavesOutMessage is the line a launch that keeps a pod writes once it has sent its role's start,
// where it leaves out an entry a launch building the pod now would tell that role (relaunch).
const leavesOutMessage = "sandbox runtime: the pod this launch keeps cannot be shown to hold these settings overlays, so its role starts without them until the pod is replaced"

// leftOutLines are the lines of logs a launch that kept its pod wrote for the entries it left out
// (leavesOutMessage).
func leftOutLines(logs *lockedLog) []string {
	return linesHolding(logs.String(), leavesOutMessage)
}

// operatorTells sets the operator's own PI_CONFIG_FILES (runtime.kubernetes.pod env) to entries,
// in order.
func operatorTells(o *Options, entries ...string) {
	if o.Pod.Env == nil {
		o.Pod.Env = map[string]string{}
	}
	o.Pod.Env["PI_CONFIG_FILES"] = strings.Join(entries, ":")
}

// mountOverlay adds to the operator's pod the settings overlay file as a deployment mounts one: a
// mount at file, by subPath, of a ConfigMap volume of its own named volume, whose items list the
// key at subPath and each key of more at its own name.
func mountOverlay(o *Options, volume, file, subPath string, more ...string) {
	items := []corev1.KeyToPath{item(path.Base(subPath), subPath)}
	for _, key := range more {
		items = append(items, item(key, key))
	}
	o.Pod.Volumes = append(o.Pod.Volumes, configMapVolume(volume, "legion-"+volume, false, items...))
	o.Pod.VolumeMounts = append(o.Pod.VolumeMounts, fileMount(volume, file, subPath))
}

// alphaArms are the two arms of the one experiment these tests declare: `on`, which names
// armOverlay under the key an operator wrote it, and `off`, the control, which names nothing.
func alphaArms() []runtime.Variant {
	return []runtime.Variant{
		{Experiment: "alpha", Name: "on", ConfigFiles: []string{armOverlay}, ConfigFilesField: "projects.LEGION.experiments.alpha.variants.on.config_files"},
		{Experiment: "alpha", Name: "off"},
	}
}

// drawnIntoAlpha is the tester's launch for a tree drawn into alpha's `on` arm, as the draw hands
// the arm to a launch: the declared arm itself, its names, its files and the key they stand under.
func drawnIntoAlpha(t *testing.T) runtime.SpawnSpec {
	t.Helper()
	spec := workerSpec(t)
	spec.Variants = alphaArms()[:1]
	return spec
}

// toldKeptTester compares the read-only overlay query with the tester's actual generation 2
// PI_CONFIG_FILES. The launch must keep loc's pod.
func toldKeptTester(t *testing.T, g *rig, r *Runtime, loc runtime.Locator) string {
	t.Helper()
	spec := workerSpec(t)
	queried, err := r.LaunchOverlays(g.ctx, spec.Claim, spec.Role, spec.Variants)
	if err != nil {
		t.Fatalf("LaunchOverlays: %v", err)
	}
	kept := resumeTester(t, g, r, loc)
	if kept.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Fatalf("Resume replaced the pod %s with %s; this test is about the pod a launch keeps", loc.Sandbox.PodUID, kept.Sandbox.PodUID)
	}
	told := startEnv(startSent(t, g, 2))["PI_CONFIG_FILES"]
	if strings.Join(queried, ":") != told {
		t.Errorf("LaunchOverlays = %q, want the actual kept launch's PI_CONFIG_FILES %q", queried, told)
	}
	return told
}

// keptOf is what r reads of loc's stored Sandbox for a launch of spec that keeps its pod (keptBy).
// The rig hands a test no launch of its own, so a test reads the pod as its launch did, beside the
// start command that launch sent.
func keptOf(t *testing.T, g *rig, r *Runtime, loc runtime.Locator, spec runtime.SpawnSpec) keptPod {
	t.Helper()
	s := g.sandbox(loc.Sandbox.Name)
	if s == nil {
		t.Fatalf("sandbox %s is absent", loc.Sandbox.Name)
	}
	kept, readable := r.keptBy(s, loc.Sandbox.PodUID, launchOf(t, r, spec))
	if !readable {
		t.Fatalf("keptBy could not read the template of sandbox %s", loc.Sandbox.Name)
	}
	return kept
}

// holdOverlayRecord sets the settings overlays record of the stored Sandbox's pod template to
// record, as the daemon that built its pod wrote it, or drops it where record is empty, leaving
// the template of a pod made before the record existed, and waits for the store the runtime reads
// to hold it.
func holdOverlayRecord(t *testing.T, g *rig, r *Runtime, name, record string) {
	t.Helper()
	s := g.sandbox(name)
	if s == nil {
		t.Fatalf("sandbox %s is absent", name)
	}
	annotations := map[string]string{}
	for key, value := range s.Spec.PodTemplate.Metadata.Annotations {
		if key != settingsOverlaysAnnotation {
			annotations[key] = value
		}
	}
	if record != "" {
		annotations[settingsOverlaysAnnotation] = record
	}
	s.Spec.PodTemplate.Metadata.Annotations = annotations
	u, err := encodeSandbox(*s)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.dyn.Tracker().Update(sandboxGVR, u, testNamespace); err != nil {
		t.Fatal(err)
	}
	g.eventually("the sandbox store to see "+name+" recording the settings overlays "+record, func() bool {
		stored, err := r.storedSandbox(name)
		return err == nil && stored != nil && stored.Spec.PodTemplate.Metadata.Annotations[settingsOverlaysAnnotation] == record
	})
}

// storedOverlayRecord is the settings overlays record a stored pod template carries, decoded as
// any reader of the annotation decodes it and not through the daemon's own type: each list is a
// pointer, so a list written as null, or not written, reads apart from one written empty.
type storedOverlayRecord struct {
	Roles map[string]struct {
		Operator *[]string `json:"operator"`
		Own      *[]string `json:"own"`
	} `json:"roles"`
	Arms *[]string `json:"arms"`
}

// overlayRecordOf decodes the settings overlays record of the stored Sandbox's pod template, and
// fails the test where the template carries none.
func overlayRecordOf(t *testing.T, g *rig, name string) storedOverlayRecord {
	t.Helper()
	s := g.sandbox(name)
	if s == nil {
		t.Fatalf("sandbox %s is absent", name)
	}
	raw, written := s.Spec.PodTemplate.Metadata.Annotations[settingsOverlaysAnnotation]
	if !written {
		t.Fatalf("the stored pod template of %s carries no %s annotation; its annotations are %v",
			name, settingsOverlaysAnnotation, slices.Sorted(maps.Keys(s.Spec.PodTemplate.Metadata.Annotations)))
	}
	var record storedOverlayRecord
	if err := json.Unmarshal([]byte(raw), &record); err != nil {
		t.Fatalf("the stored pod template of %s records %s=%s, which does not decode: %v", name, settingsOverlaysAnnotation, raw, err)
	}
	return record
}

// A role started in a kept pod is told no operator's entry that the configuration gained after
// the pod was made. The pod was built under the shared overlay and the tester's own; the restarted
// daemon's configuration adds the project's overlay, with the volume and the mount that hold it,
// which the kept pod lacks, and Oh My Pi refuses to start on an entry whose file is not there. So
// the tester's next generation, started in that pod, is told the two entries the pod was made for.
//
// Two subtests hold the same of an added entry the kept pod can be shown to hold, a second item
// of a directory mount its template already lists, and of an added file of the image, which no
// mount holds: a pod with a record keeps the settings it was made with, so neither is told, and
// the launch names each as left out because the pod's record does not hold it, in its one log
// line too. A third holds the other way a pod lacks an entry: one its record holds and its own
// template shows is not there.
func TestAKeptPodsRoleIsToldNoEntryThePodLacks(t *testing.T) {
	t.Parallel()
	built := func(o *Options) {
		operatorTells(o, sharedOverlay)
		mountOverlay(o, "operator-overlay", sharedOverlay, "overlay.yml")
		mountOverlay(o, "role-tester", testerOverlay, "role-tester.yml")
		o.RoleConfigFiles = map[claim.Role][]string{claim.RoleTester: {testerOverlay}}
	}
	g := newRig(t, nil, withOptions(built))
	loc := g.spawn(workerSpec(t))
	r2 := restartedOver(t, g, loc, func(o *Options) {
		built(o)
		operatorTells(o, sharedOverlay, projectOverlay)
		mountOverlay(o, "operator-project", projectOverlay, "project.yml")
	})
	if got, want := toldKeptTester(t, g, r2, loc), sharedOverlay+":"+testerOverlay; got != want {
		t.Errorf("the tester's generation 2 in the kept pod is told PI_CONFIG_FILES = %q, want exactly %q: the pod holds no %s", got, want, projectOverlay)
	}

	const (
		dirMountPath = "/etc/legion-operator/dir"
		builtEntry   = dirMountPath + "/x.yml"
		heldEntry    = dirMountPath + "/y.yml"
	)
	directory := func(entries ...string) func(*Options) {
		return func(o *Options) {
			operatorTells(o, entries...)
			o.Pod.Volumes = append(o.Pod.Volumes, configMapVolume("dir", "legion-dir", false, item("x.yml", "x.yml"), item("y.yml", "y.yml")))
			o.Pod.VolumeMounts = append(o.Pod.VolumeMounts, dirMount("dir", dirMountPath))
			mountOverlay(o, "role-tester", testerOverlay, "role-tester.yml")
			o.RoleConfigFiles = map[claim.Role][]string{claim.RoleTester: {testerOverlay}}
		}
	}
	for _, tc := range []struct {
		name, added string
		// shown is what the kept pod's template shows of the added entry, which the case rests
		// on: a file the pod holds, or a file no mount of the pod or of the configuration holds.
		shown overlayAnswer
	}{
		{"added-entry-the-pod-holds", heldEntry, overlayAnswer{hold: overlayHeld, volume: "dir"}},
		{"added-image-entry", imageOverlay, overlayAnswer{hold: overlayImageFile}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, nil, withOptions(directory(builtEntry)))
			loc := g.spawn(workerSpec(t))
			logs := &lockedLog{}
			r2 := restartedOver(t, g, loc, func(o *Options) {
				directory(builtEntry, tc.added)(o)
				o.Log = slogTo(logs)
			})
			if got, want := toldKeptTester(t, g, r2, loc), builtEntry+":"+testerOverlay; got != want {
				t.Errorf("the tester's generation 2 in the kept pod is told PI_CONFIG_FILES = %q, want exactly %q: %s is not in the pod's record", got, want, tc.added)
			}
			stored := g.sandbox(loc.Sandbox.Name).Spec.PodTemplate.Spec
			seen, readable := roleMounts(stored, claim.RoleTester)
			if !readable {
				t.Fatal("the kept template holds no container for the tester")
			}
			if got := r2.overlayHolding(seen, stored.Volumes, tc.added); got != tc.shown {
				t.Fatalf("the kept template shows %s of %s, want %s, or this case proves nothing", describeAnswer(got), tc.added, describeAnswer(tc.shown))
			}
			kept := keptOf(t, g, r2, loc, workerSpec(t))
			if want := []string{"pod.env PI_CONFIG_FILES " + tc.added + ": " + notRecordedReason}; !slices.Equal(kept.leftOut, want) {
				t.Errorf("the launch leaves out %q, want exactly %q", kept.leftOut, want)
			}
			if string(kept.overlaysRecord) != "recorded" {
				t.Errorf("the launch reads the pod's record as %q, want recorded", kept.overlaysRecord)
			}
			if lines := leftOutLines(logs); len(lines) != 1 || !strings.Contains(lines[0], tc.added+": "+notRecordedReason) {
				t.Errorf("the launch logged %q, want one line naming %s as %s", lines, tc.added, notRecordedReason)
			}
		})
	}

	// A recorded entry that the kept pod's own template shows it does not hold, an item its
	// directory's volume never listed, is left out with the held test's reason, under the key that
	// names it now, or as `recorded` where the configuration has dropped it since.
	t.Run("recorded-entry-the-pod-lacks", func(t *testing.T) {
		const lackedEntry = dirMountPath + "/z.yml"
		before := configuredRuntime(t, directory(builtEntry, lackedEntry))
		s := &sandbox{Spec: sandboxSpec{PodTemplate: before.podTemplate(launchOf(t, before, workerSpec(t)))}}
		for _, tc := range []struct {
			name   string
			now    func(*Options)
			source string
		}{
			{"an entry the configuration still names", directory(builtEntry, lackedEntry), "pod.env PI_CONFIG_FILES"},
			{"an entry the configuration dropped", directory(builtEntry), "recorded"},
		} {
			after := configuredRuntime(t, tc.now)
			kept, readable := after.keptBy(s, "", launchOf(t, after, workerSpec(t)))
			if !readable {
				t.Fatalf("%s: keptBy could not read the pod's template", tc.name)
			}
			if want := []string{builtEntry, testerOverlay}; !slices.Equal(kept.told, want) {
				t.Errorf("%s: the launch tells %q, want exactly %q: the pod's volume lists no item at %s", tc.name, kept.told, want, lackedEntry)
			}
			if want := []string{tc.source + " " + lackedEntry + ": " + noItemReason("dir")}; !slices.Equal(kept.leftOut, want) {
				t.Errorf("%s: the launch leaves out %q, want exactly %q", tc.name, kept.leftOut, want)
			}
		}
	})
}

// A role started in a kept pod is told the entries the pod was made for, in the order it was made
// with, whatever the configuration says since. The pod was built under the shared overlay, the
// project's and the tester's own; the restarted daemon's configuration renames the shared overlay,
// moving its mount with it, and names the project's first. The kept pod holds the old file and not
// the new one, so the tester's next generation is told the three it was made for, in their first
// order: the configuration's value would start it on a file its pod lacks.
//
// The record is the pod's, for each role of it: the reviewer, which the restarted daemon starts
// in that pod for the first time, is told the entries the pod's build recorded for the reviewer,
// its own overlay under the name it had then.
func TestAKeptPodsRoleIsToldTheEntriesItWasMadeFor(t *testing.T) {
	t.Parallel()
	const (
		renamedShared   = "/etc/legion-operator/overlay-v2.yml"
		renamedReviewer = "/etc/legion-operator/role-reviewer-v2.yml"
	)
	configured := func(shared, reviewer string, operator ...string) func(*Options) {
		return func(o *Options) {
			operatorTells(o, operator...)
			mountOverlay(o, "operator-overlay", shared, "overlay.yml")
			mountOverlay(o, "operator-project", projectOverlay, "project.yml")
			mountOverlay(o, "role-tester", testerOverlay, "role-tester.yml")
			mountOverlay(o, "role-reviewer", reviewer, "role-reviewer.yml")
			o.RoleConfigFiles = map[claim.Role][]string{claim.RoleTester: {testerOverlay}, claim.RoleReviewer: {reviewer}}
		}
	}
	built := configured(sharedOverlay, reviewerOverlay, sharedOverlay, projectOverlay)
	renamed := configured(renamedShared, renamedReviewer, projectOverlay, renamedShared)

	g := newRig(t, nil, withOptions(built))
	loc := g.spawn(workerSpec(t))
	r2 := restartedOver(t, g, loc, renamed)
	if got, want := toldKeptTester(t, g, r2, loc), strings.Join([]string{sharedOverlay, projectOverlay, testerOverlay}, ":"); got != want {
		t.Errorf("the tester's generation 2 in the kept pod is told PI_CONFIG_FILES = %q, want exactly %q: the pod was made for these, and holds no %s", got, want, renamedShared)
	}

	t.Run("another-role", func(t *testing.T) {
		g := newRig(t, nil, withOptions(built))
		loc := g.spawn(workerSpec(t))
		restartedOver(t, g, loc, renamed)
		reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
		if reviewer.Sandbox.PodUID != loc.Sandbox.PodUID {
			t.Fatalf("the reviewer's first launch replaced the pod %s with %s; this case is about the pod a launch keeps", loc.Sandbox.PodUID, reviewer.Sandbox.PodUID)
		}
		start := lastStart(t, g, otherToken)
		if start.Generation != 1 {
			t.Fatalf("the reviewer's launcher last received generation %d's start command, want generation 1's", start.Generation)
		}
		if got, want := startEnv(start)["PI_CONFIG_FILES"], strings.Join([]string{sharedOverlay, projectOverlay, reviewerOverlay}, ":"); got != want {
			t.Errorf("the reviewer's first generation in the kept pod is told PI_CONFIG_FILES = %q, want exactly %q: the pod's record holds these for the reviewer", got, want)
		}
	})
}

// A role started in a kept pod keeps every overlay the pod holds when the volume that holds it
// changed in the configuration. The pod was built under the shared overlay, the project's, the
// tester's own and the overlay of the arm its tree was drawn into. The restarted daemon's
// configuration adds an item to each of the four volumes, and reaches the shared overlay by
// another subPath of its volume. The kept pod's own template still mounts each file from an item
// its own volume lists, so the pod holds all four, and the tester's next generation is told all
// four and runs in its arm, which its spend attributes name.
func TestAKeptPodsRoleKeepsAnOverlayWhoseVolumeChanged(t *testing.T) {
	t.Parallel()
	configured := func(sharedSubPath string, more ...string) func(*Options) {
		return func(o *Options) {
			operatorTells(o, sharedOverlay, projectOverlay)
			mountOverlay(o, "operator-overlay", sharedOverlay, sharedSubPath, more...)
			mountOverlay(o, "operator-project", projectOverlay, "project.yml", more...)
			mountOverlay(o, "role-tester", testerOverlay, "role-tester.yml", more...)
			mountOverlay(o, "arm-alpha", armOverlay, "alpha.yml", more...)
			o.RoleConfigFiles = map[claim.Role][]string{claim.RoleTester: {testerOverlay}}
			o.ExperimentVariants = alphaArms()
		}
	}
	g := newRig(t, nil, withOptions(configured("overlay.yml")))
	spec := drawnIntoAlpha(t)
	loc := g.spawn(spec)
	restartedOver(t, g, loc, configured("shared/overlay.yml", "added.yml"))
	kept := g.resumeNext(loc, &spec)
	if kept.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Fatalf("Resume replaced the pod %s with %s; this test is about the pod a launch keeps", loc.Sandbox.PodUID, kept.Sandbox.PodUID)
	}
	env := startEnv(startSent(t, g, 2))
	want := []string{sharedOverlay, projectOverlay, testerOverlay, armOverlay}
	got := strings.Split(env["PI_CONFIG_FILES"], ":")
	for _, overlay := range want {
		if !slices.Contains(got, overlay) {
			t.Errorf("the tester's generation 2 in the kept pod is not told %s, which its pod holds", overlay)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("the tester's generation 2 in the kept pod is told PI_CONFIG_FILES = %q, want exactly %q", got, want)
	}
	if arms := runtime.SpendArmsAttribute + "=alpha%3Aon"; !slices.Contains(strings.Split(env[runtime.SpendAttributesVariable], ","), arms) {
		t.Errorf("the tester's generation 2 names %s=%q, want %s among it: its pod holds the arm's overlay", runtime.SpendAttributesVariable, env[runtime.SpendAttributesVariable], arms)
	}
}

// A pod made before the record existed carries none. A launch keeps it as it keeps every pod
// whose drift drains, and tells its role the configuration's entries that the pod can be shown to
// hold, in the configuration's order. The pod was built under the shared overlay and the tester's
// own; the restarted daemon's configuration names the shared overlay, a file of the image and the
// project's overlay, mounts the project's, and changes the items of the shared overlay's volume.
// The tester is told the shared overlay, which its template still mounts from an item it lists,
// the image's file, which no mount holds and is told as written, and its own; it is not told the
// project's, whose mount the pod lacks. Nothing of this breaks the pod: its drift only drains.
//
// The two subtests hold what a record the daemon cannot use is read as: one that does not
// decode, and one with no key for the launching role, are each read as no record, with one line
// in the log, and the pod's template stays readable.
func TestAPodWithNoRecordIsKeptAndToldTheEntriesItHolds(t *testing.T) {
	t.Parallel()
	configured := func(operator []string, more ...string) func(*Options) {
		return func(o *Options) {
			operatorTells(o, operator...)
			mountOverlay(o, "operator-overlay", sharedOverlay, "overlay.yml", more...)
			mountOverlay(o, "role-tester", testerOverlay, "role-tester.yml")
			o.RoleConfigFiles = map[claim.Role][]string{claim.RoleTester: {testerOverlay}}
		}
	}
	changed := func(o *Options) {
		configured([]string{sharedOverlay, imageOverlay, projectOverlay}, "added.yml")(o)
		mountOverlay(o, "operator-project", projectOverlay, "project.yml")
	}
	g := newRig(t, nil, withOptions(configured([]string{sharedOverlay})))
	loc := g.spawn(workerSpec(t))
	r2 := restartedOver(t, g, loc, changed)
	holdOverlayRecord(t, g, r2, loc.Sandbox.Name, "")
	drifted := driftReasonsOf(t, g, r2, loc)
	if len(drifted) == 0 {
		t.Fatal("the pod has drifted from nothing, so this test does not show that its drift only drains")
	}
	if drifted.Breaks() {
		t.Errorf("PodDrift = %s, want no reason of a kind that breaks: no round opens over a pod for its overlays or for its missing record", drifted)
	}
	if got, want := toldKeptTester(t, g, r2, loc), strings.Join([]string{sharedOverlay, imageOverlay, testerOverlay}, ":"); got != want {
		t.Errorf("the tester's generation 2 in the kept pod with no record is told PI_CONFIG_FILES = %q, want exactly %q: the pod holds no %s", got, want, projectOverlay)
	}
	kept := keptOf(t, g, r2, loc, workerSpec(t))
	if string(kept.overlaysRecord) != "none" {
		t.Errorf("the launch reads the pod's record as %q, want none", kept.overlaysRecord)
	}
	if want := []string{"pod.env PI_CONFIG_FILES " + projectOverlay + ": " + addedSinceReason}; !slices.Equal(kept.leftOut, want) {
		t.Errorf("the launch leaves out %q, want exactly %q", kept.leftOut, want)
	}

	for _, tc := range []struct {
		name, record, logged string
	}{
		{"undecodable-record", `{"roles":`, "unexpected end of JSON input"},
		{"no-key-for-the-role", `{"roles":{"reviewer":{"operator":[],"own":[]}},"arms":[]}`, "tester"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, after := configuredRuntime(t, configured([]string{sharedOverlay})), configuredRuntime(t, changed)
			template := before.podTemplate(launchOf(t, before, workerSpec(t)))
			template.Metadata.Annotations[settingsOverlaysAnnotation] = tc.record
			s := &sandbox{Spec: sandboxSpec{PodTemplate: template}}
			s.Name = "legion-issue-pod"
			l := launchOf(t, after, workerSpec(t))
			logs := &bytes.Buffer{}
			after.log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
			kept, readable := after.keptBy(s, "uid-kept-pod", l)
			if !readable {
				t.Fatal("keptBy answers that the template cannot be read, which replaces the pod: a record is no reason to replace one")
			}
			if string(kept.overlaysRecord) != "unreadable" {
				t.Errorf("the launch reads the pod's record as %q, want unreadable", kept.overlaysRecord)
			}
			if want := []string{sharedOverlay, imageOverlay, testerOverlay}; !slices.Equal(kept.told, want) {
				t.Errorf("the launch tells %q, want exactly %q, as of a pod with no record", kept.told, want)
			}
			line := logs.String()
			if n := strings.Count(line, "level=WARN"); n != 1 {
				t.Errorf("the launch logged %d warnings, want one:\n%s", n, line)
			}
			for _, named := range []string{"sandbox=legion-issue-pod", "pod=uid-kept-pod", tc.logged} {
				if !strings.Contains(line, named) {
					t.Errorf("the launch logged\n%s\nwant one line naming %s", line, named)
				}
			}
		})
	}
}

// A launch that builds its pod tells its role every entry, as it always did: the operator's, then
// the role's own, then the files of the arm its tree was drawn into. It records on the pod's
// stored template what the pod's launches are told for each role of the pod: under each of the
// six workflow roles the operator's entries and that role's own, a role with none recording an
// empty list and never no list, and once for the pod the files of every arm the project declares,
// which stand under no role. The controller's pod records the same under its one role. A launch
// spec that names PI_CONFIG_FILES itself is refused before any Sandbox is touched: the value is
// the runtime's to compose (composed), and a spec's own would be a second pair of that name.
func TestABuiltPodsRoleIsToldEveryEntry(t *testing.T) {
	t.Parallel()
	configured := func(o *Options) {
		operatorTells(o, sharedOverlay, projectOverlay)
		mountOverlay(o, "operator-overlay", sharedOverlay, "overlay.yml")
		mountOverlay(o, "operator-project", projectOverlay, "project.yml")
		mountOverlay(o, "role-tester", testerOverlay, "role-tester.yml")
		mountOverlay(o, "arm-alpha", armOverlay, "alpha.yml")
		o.RoleConfigFiles = map[claim.Role][]string{claim.RoleTester: {testerOverlay}}
		o.ExperimentVariants = alphaArms()
	}
	g := newRig(t, nil, withOptions(configured))
	loc := g.spawn(drawnIntoAlpha(t))
	if got, want := startEnv(startSent(t, g, 1))["PI_CONFIG_FILES"], strings.Join([]string{sharedOverlay, projectOverlay, testerOverlay, armOverlay}, ":"); got != want {
		t.Errorf("the tester's first generation in the pod its launch built is told PI_CONFIG_FILES = %q, want exactly %q", got, want)
	}
	record := overlayRecordOf(t, g, loc.Sandbox.Name)
	var roles []string
	for _, role := range claim.Roles {
		roles = append(roles, string(role))
	}
	slices.Sort(roles)
	if got := slices.Sorted(maps.Keys(record.Roles)); !slices.Equal(got, roles) {
		t.Fatalf("the issue pod's template records the roles %q, want exactly the six of the workflow, %q", got, roles)
	}
	for role, entries := range record.Roles {
		if entries.Operator == nil || entries.Own == nil {
			t.Errorf("the issue pod's template records the %s with a list that is null or not written (operator %v, own %v), want each list written, an empty one as []", role, entries.Operator, entries.Own)
			continue
		}
		if want := []string{sharedOverlay, projectOverlay}; !slices.Equal(*entries.Operator, want) {
			t.Errorf("the issue pod's template records the %s's operator entries %q, want %q", role, *entries.Operator, want)
		}
		own := []string{}
		if role == string(claim.RoleTester) {
			own = []string{testerOverlay}
		}
		if !slices.Equal(*entries.Own, own) {
			t.Errorf("the issue pod's template records the %s's own entries %q, want %q", role, *entries.Own, own)
		}
		if slices.Contains(slices.Concat(*entries.Operator, *entries.Own), armOverlay) {
			t.Errorf("the issue pod's template records the arm's file %s under the %s: the arms a launch runs in are its unit's, not its role's", armOverlay, role)
		}
	}
	if want := []string{armOverlay}; record.Arms == nil || !slices.Equal(*record.Arms, want) {
		t.Errorf("the issue pod's template records the arms' files %v, want %q, the files of every arm the project declares", record.Arms, want)
	}

	t.Run("controller", func(t *testing.T) {
		const controllerOverlay = "/etc/legion-operator/role-controller.yml"
		g := newRig(t, nil, withOptions(func(o *Options) {
			configured(o)
			mountOverlay(o, "role-controller", controllerOverlay, "role-controller.yml")
			o.RoleConfigFiles[claim.RoleController] = []string{controllerOverlay}
		}))
		loc := g.spawn(controllerSpec(t))
		start := lastStart(t, g, controllerToken)
		if got, want := startEnv(start)["PI_CONFIG_FILES"], strings.Join([]string{sharedOverlay, projectOverlay, controllerOverlay}, ":"); got != want {
			t.Errorf("the controller's first generation in the pod its launch built is told PI_CONFIG_FILES = %q, want exactly %q", got, want)
		}
		record := overlayRecordOf(t, g, loc.Sandbox.Name)
		if got, want := slices.Sorted(maps.Keys(record.Roles)), []string{string(claim.RoleController)}; !slices.Equal(got, want) {
			t.Fatalf("the controller's pod's template records the roles %q, want exactly %q", got, want)
		}
		entries := record.Roles[string(claim.RoleController)]
		if entries.Operator == nil || !slices.Equal(*entries.Operator, []string{sharedOverlay, projectOverlay}) {
			t.Errorf("the controller's pod's template records the operator's entries %v, want %q", entries.Operator, []string{sharedOverlay, projectOverlay})
		}
		if entries.Own == nil || !slices.Equal(*entries.Own, []string{controllerOverlay}) {
			t.Errorf("the controller's pod's template records the controller's own entries %v, want %q", entries.Own, []string{controllerOverlay})
		}
	})

	t.Run("spec-env", func(t *testing.T) {
		g := newRig(t, nil, withOptions(configured))
		spec := drawnIntoAlpha(t)
		spec.Env["PI_CONFIG_FILES"] = imageOverlay
		// The claim's launcher is wanted, as g.spawn has it, so a launch the runtime does not refuse
		// starts its role rather than waiting out its launcher's bound.
		g.launcher(spec.Claim)
		const refusal = "Env sets PI_CONFIG_FILES"
		if _, err := g.r.Spawn(g.ctx, spec); err == nil || !strings.Contains(err.Error(), refusal) {
			t.Errorf("Spawn of a spec whose Env sets PI_CONFIG_FILES = %v, want a refusal containing %q", err, refusal)
		}
		if s := g.sandbox(SandboxName(spec.Claim)); s != nil {
			t.Errorf("the refused launch left the Sandbox %s in the API, want none: the spec is refused before any Sandbox is touched", s.Name)
		}
	})
}

// A launch that keeps a pod and leaves out an entry its role would be told in a pod built now
// says so in one line once its start is sent: the issue, the role, the generation, the pod and
// every entry it left out, whatever its source, with the arms it does not carry and how it read
// the pod's record. The pod was built under the shared overlay, the tester's own and alpha's
// files, alpha the one experiment the project declared then, each file mounted by subPath from a
// volume whose items list it. The restarted daemon's configuration adds the project's overlay with
// its volume and mount, moves the tester's own overlay to another file and mount, and declares beta
// too, whose file it mounts and the pod does not; the tester's next generation is drawn into alpha
// and beta. So that launch leaves out an operator's entry, a role's own and an arm's file, and its
// one line names all three. A launch under the configuration the pod was built with leaves nothing
// out and writes no such line.
//
// beta is declared after the build: the pod's record holds the files of every arm declared when
// the pod was made, and an arm's file the record holds is told whether or not the pod mounts it.
func TestALaunchLogsEachEntryItLeavesOutOnce(t *testing.T) {
	t.Parallel()
	const renamedTester = "/etc/legion-operator/role-tester-v2.yml"
	declared := twoExperimentVariants()
	for i := range declared {
		declared[i].ConfigFilesField = "projects.LEGION.experiments." + declared[i].Experiment + ".variants." + declared[i].Name + ".config_files"
	}
	mountArms := func(o *Options, files []string) {
		for _, file := range files {
			mountOverlay(o, "arm-"+strings.TrimSuffix(path.Base(file), ".yml"), file, path.Base(file))
		}
	}
	built := func(o *Options) {
		operatorTells(o, sharedOverlay)
		mountOverlay(o, "operator-overlay", sharedOverlay, "overlay.yml")
		mountOverlay(o, "role-tester", testerOverlay, "role-tester.yml")
		mountArms(o, alphaOverlays)
		o.RoleConfigFiles = map[claim.Role][]string{claim.RoleTester: {testerOverlay}}
		o.ExperimentVariants = declared[:2]
	}
	logs := &lockedLog{}
	g := newRig(t, nil, withOptions(built))
	spec := workerSpec(t)
	spec.Variants = []runtime.Variant{declared[0]}
	loc := g.spawn(spec)
	restartedOver(t, g, loc, func(o *Options) {
		operatorTells(o, sharedOverlay, projectOverlay)
		mountOverlay(o, "operator-overlay", sharedOverlay, "overlay.yml")
		mountOverlay(o, "operator-project", projectOverlay, "project.yml")
		mountOverlay(o, "role-tester", renamedTester, "role-tester.yml")
		mountArms(o, slices.Concat(alphaOverlays, betaOverlays))
		o.RoleConfigFiles = map[claim.Role][]string{claim.RoleTester: {renamedTester}}
		o.ExperimentVariants = declared
		o.Log = slogTo(logs)
	})
	spec.Variants = []runtime.Variant{declared[0], declared[2]}
	kept := g.resumeNext(loc, &spec)
	if kept.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Fatalf("Resume replaced the pod %s with %s; this test is about the pod a launch keeps", loc.Sandbox.PodUID, kept.Sandbox.PodUID)
	}
	startSent(t, g, 2)
	lines := leftOutLines(logs)
	if len(lines) != 1 {
		t.Fatalf("the tester's generation 2 in the kept pod logged %d lines of the entries it left out, want one:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	for _, named := range []string{
		"issue=" + spec.Issue, "role=tester", "generation=2", "pod=" + loc.Sandbox.PodUID,
		projectOverlay + ": " + notRecordedReason,
		renamedTester + ": " + notRecordedReason,
		betaOverlays[0] + ": " + addedSinceReason,
		"notCarried=[beta/on]", "record=recorded",
	} {
		if !strings.Contains(lines[0], named) {
			t.Errorf("the tester's generation 2 in the kept pod logged\n%s\nwant the line to name %s", lines[0], named)
		}
	}

	restartedOver(t, g, kept, func(o *Options) {
		built(o)
		o.Log = slogTo(logs)
	})
	spec.Variants = spec.Variants[:1]
	if again := g.resumeNext(kept, &spec); again.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Fatalf("Resume under the build's configuration replaced the pod %s with %s; this case is about the pod a launch keeps", loc.Sandbox.PodUID, again.Sandbox.PodUID)
	}
	startSent(t, g, 3)
	if lines := leftOutLines(logs); len(lines) != 1 {
		t.Errorf("after generation 3, started in the kept pod under the configuration it was built with, the log holds %d lines of entries a launch left out, want generation 2's alone:\n%s",
			len(lines), strings.Join(lines, "\n"))
	}
}

func TestLaunchOverlaysKeepsEmptyAndUnreadableRecordsConsistentWithLaunches(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, record string
		want         []string
	}{
		{"recorded-empty", `{"roles":{"tester":{"operator":[],"own":[]}},"arms":[]}`, nil},
		{"undecodable-record", `{"roles":`, []string{sharedOverlay, testerOverlay}},
		{"missing-role-record", `{"roles":{"reviewer":{"operator":[],"own":[]}},"arms":[]}`, []string{sharedOverlay, testerOverlay}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			built := func(o *Options) {
				operatorTells(o, sharedOverlay)
				mountOverlay(o, "operator-overlay", sharedOverlay, "overlay.yml")
				mountOverlay(o, "role-tester", testerOverlay, "tester.yml")
				o.RoleConfigFiles = map[claim.Role][]string{claim.RoleTester: {testerOverlay}}
			}
			g := newRig(t, nil, withWaitsToTheDeadline(), withOptions(built))
			loc := g.spawn(workerSpec(t))
			r2 := restartedOver(t, g, loc, func(o *Options) {
				built(o)
				operatorTells(o, projectOverlay, sharedOverlay)
				mountOverlay(o, "operator-project", projectOverlay, "project.yml")
			})
			holdOverlayRecord(t, g, r2, loc.Sandbox.Name, tc.record)
			if got, want := toldKeptTester(t, g, r2, loc), strings.Join(tc.want, ":"); got != want {
				t.Errorf("PI_CONFIG_FILES = %q, want %q from the record and held files", got, want)
			}
		})
	}
}
