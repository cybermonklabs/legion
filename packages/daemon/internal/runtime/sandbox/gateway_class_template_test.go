package sandbox

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// Every pod-template builder of the runtime puts labelGatewayClass=high on the pod template alone
// and only on these pods: the project controller's pod always (in gVisor, in a microVM, and in the
// roles-dir form), and an issue pod whose store record resolves to P0. Every issue pod carries the
// counter annotation gatewayClassSeqAnnotation with the counter read (0 for no record), and the
// controller's pod carries the running boot's id; repository-cache pods and image-probe pods carry
// neither. No Sandbox's own labels or annotations, no Secret (secretMeta or cacheSecretMeta), and
// no volume claim template carries either key. A controller launch with no boot id set, and an
// issue launch whose store read fails, each fail their try rather than writing a guessed mark or
// counter 0.
func TestOnlyTheControllersPodAndAP0IssuesPodCarryTheGatewayClass(t *testing.T) {
	t.Parallel()

	checkCleanMeta := func(t *testing.T, what string, labels, annotations map[string]string) {
		t.Helper()
		if v, ok := labels[labelGatewayClass]; ok {
			t.Errorf("%s carries label %s=%q, want none", what, labelGatewayClass, v)
		}
		if v, ok := annotations[gatewayClassSeqAnnotation]; ok {
			t.Errorf("%s carries annotation %s=%q, want none", what, gatewayClassSeqAnnotation, v)
		}
	}

	checkTemplate := func(t *testing.T, what string, tmpl podTemplate, wantHigh bool, wantSeq *int64) {
		t.Helper()
		gotLabel, hasLabel := tmpl.Metadata.Labels[labelGatewayClass]
		if wantHigh {
			if !hasLabel || gotLabel != gatewayClassHigh {
				t.Errorf("%s label %s = (%q, %t), want (%q, true)", what, labelGatewayClass, gotLabel, hasLabel, gatewayClassHigh)
			}
		} else if hasLabel {
			t.Errorf("%s carries label %s=%q, want none", what, labelGatewayClass, gotLabel)
		}
		gotSeq, hasSeq := tmpl.Metadata.Annotations[gatewayClassSeqAnnotation]
		if wantSeq != nil {
			want := strconv.FormatInt(*wantSeq, 10)
			if !hasSeq || gotSeq != want {
				t.Errorf("%s annotation %s = (%q, %t), want (%q, true)", what, gatewayClassSeqAnnotation, gotSeq, hasSeq, want)
			}
		} else if hasSeq {
			t.Errorf("%s carries annotation %s=%q, want none", what, gatewayClassSeqAnnotation, gotSeq)
		}
	}

	checkManifest := func(t *testing.T, r *Runtime, l launch, wantHigh bool, wantSeq int64) {
		t.Helper()
		s := r.sandboxManifest(l)
		checkTemplate(t, "sandboxManifest.PodTemplate", s.Spec.PodTemplate, wantHigh, &wantSeq)
		checkTemplate(t, "podTemplate", r.podTemplate(l), wantHigh, &wantSeq)
		checkCleanMeta(t, "Sandbox metadata", s.Labels, s.Annotations)
		for i, vct := range s.Spec.VolumeClaimTemplates {
			checkCleanMeta(t, "VolumeClaimTemplate["+strconv.Itoa(i)+"]", vct.Metadata.Labels, nil)
		}
		s.UID = "uid-sandbox-check"
		sec := r.secretMeta(&s, l, secretName(s.Name))
		checkCleanMeta(t, "secretMeta", sec.Labels, sec.Annotations)
	}

	for _, tc := range []struct {
		name     string
		gc       runtime.GatewayClass
		sandbox  SandboxConfig
		wantHigh bool
		wantSeq  int64
	}{
		{
			name:     "issue pod high (own P0)",
			gc:       runtime.GatewayClass{Recorded: true, High: true, Seq: 7, OwnPriority: "P0", ResolvedKnown: true, ResolvedPriority: "P0"},
			wantHigh: true,
			wantSeq:  7,
		},
		{
			name:     "issue pod high (inherited P0, microVM kept volume)",
			gc:       runtime.GatewayClass{Recorded: true, High: true, Seq: 11, ResolvedKnown: true, ResolvedPriority: "P0", PriorityFrom: "LEGION-1"},
			sandbox:  SandboxConfig{Type: SandboxMicroVM, MicroVM: keptMicroVM()},
			wantHigh: true,
			wantSeq:  11,
		},
		{
			name:     "issue pod not high (P1)",
			gc:       runtime.GatewayClass{Recorded: true, High: false, Seq: 3, OwnPriority: "P1", ResolvedKnown: true, ResolvedPriority: "P1"},
			wantHigh: false,
			wantSeq:  3,
		},
		{
			name:     "issue pod no record",
			gc:       runtime.GatewayClass{},
			wantHigh: false,
			wantSeq:  0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := sandboxRuntime(t, tc.sandbox)
			r.store.(*fakeStore).setGatewayClass(testTree, tc.gc)
			l := launchOf(t, r, rootSpec(t))
			checkManifest(t, r, l, tc.wantHigh, tc.wantSeq)
		})
	}

	t.Run("controller pod in gVisor", func(t *testing.T) {
		const bootID int64 = 42
		r := sandboxRuntime(t, SandboxConfig{})
		r.gatewayClassBoot.Store(bootID)
		l := launchOf(t, r, controllerSpec(t))
		checkManifest(t, r, l, true, bootID)
	})

	t.Run("controller pod in a microVM", func(t *testing.T) {
		const bootID int64 = 43
		r := sandboxRuntime(t, SandboxConfig{Type: SandboxMicroVM, MicroVM: testMicroVM()})
		r.gatewayClassBoot.Store(bootID)
		l := launchOf(t, r, controllerSpec(t))
		checkManifest(t, r, l, true, bootID)
	})

	t.Run("controller pod in roles-dir form", func(t *testing.T) {
		const bootID int64 = 44
		r := storeRuntime(t, cloudSQLWriterStore)
		r.gatewayClassBoot.Store(bootID)
		l := launchOf(t, r, controllerSpec(t))
		checkManifest(t, r, l, true, bootID)
	})

	t.Run("repository-cache pod", func(t *testing.T) {
		r := sandboxRuntime(t, SandboxConfig{})
		r.gatewayClassBoot.Store(99)
		repo := ghrepo.MustParse("sjawhar/legion-smoke")
		s := r.cacheManifest(repo)
		checkTemplate(t, "cachePodTemplate", s.Spec.PodTemplate, false, nil)
		checkCleanMeta(t, "cache Sandbox metadata", s.Labels, s.Annotations)
		for i, vct := range s.Spec.VolumeClaimTemplates {
			checkCleanMeta(t, "cache VolumeClaimTemplate["+strconv.Itoa(i)+"]", vct.Metadata.Labels, nil)
		}
		s.UID = "uid-cache-check"
		sec := r.cacheSecretMeta(&s, repo)
		checkCleanMeta(t, "cacheSecretMeta", sec.Labels, sec.Annotations)
	})

	t.Run("image probe pod", func(t *testing.T) {
		r := sandboxRuntime(t, SandboxConfig{})
		r.gatewayClassBoot.Store(99)
		p := r.probeManifest(probeSandboxName, ImageProbe{Contract: 3, Resources: probeReservation(), RoleReferences: testRoleReferences}, time.Now())
		checkTemplate(t, "probeManifest.PodTemplate", p.Spec.PodTemplate, false, nil)
		checkCleanMeta(t, "probe Sandbox metadata", p.Labels, p.Annotations)
	})

	t.Run("live launches carry the mark on the template and pod alone", func(t *testing.T) {
		const bootID int64 = 17
		g := newRig(t, nil)
		g.r.gatewayClassBoot.Store(bootID)
		g.store.setGatewayClass(testTree, runtime.GatewayClass{
			Recorded: true, High: true, Seq: 5, OwnPriority: "P0", ResolvedKnown: true, ResolvedPriority: "P0",
		})
		g.store.setGatewayClass("LEGION-209", runtime.GatewayClass{
			Recorded: true, High: false, Seq: 2, OwnPriority: "P1", ResolvedKnown: true, ResolvedPriority: "P1",
		})

		highLoc := g.spawn(rootSpec(t))
		lowLoc := g.spawn(childSpec(t))
		unrecSpec := testSpec(t, mustToken(t, testProject, "LEGION-999", claim.RoleImplementer), claim.RoleImplementer, "LEGION-999")
		unrecLoc := g.spawn(unrecSpec)
		ctrlLoc := g.spawn(controllerSpec(t))

		for _, tc := range []struct {
			name     string
			sandbox  string
			wantHigh bool
			wantSeq  int64
			roles    []claim.Role
			hasProv  bool
		}{
			{"high issue", highLoc.Sandbox.Name, true, 5, claim.Roles, true},
			{"not-high issue", lowLoc.Sandbox.Name, false, 2, claim.Roles, true},
			{"unrecorded issue", unrecLoc.Sandbox.Name, false, 0, claim.Roles, true},
			{"controller", ctrlLoc.Sandbox.Name, true, bootID, []claim.Role{claim.RoleController}, false},
		} {
			s := g.sandbox(tc.sandbox)
			if s == nil {
				t.Fatalf("%s: no Sandbox %s", tc.name, tc.sandbox)
			}
			checkTemplate(t, tc.name+" Sandbox template", s.Spec.PodTemplate, tc.wantHigh, &tc.wantSeq)
			checkCleanMeta(t, tc.name+" Sandbox", s.Labels, s.Annotations)
			for i, vct := range s.Spec.VolumeClaimTemplates {
				checkCleanMeta(t, tc.name+" VCT["+strconv.Itoa(i)+"]", vct.Metadata.Labels, nil)
			}
			pod := g.pod(tc.sandbox)
			if pod == nil {
				t.Fatalf("%s: no pod %s", tc.name, tc.sandbox)
			}
			if tc.wantHigh {
				if pod.Labels[labelGatewayClass] != gatewayClassHigh {
					t.Errorf("%s pod label %s = %q, want %q", tc.name, labelGatewayClass, pod.Labels[labelGatewayClass], gatewayClassHigh)
				}
			} else if v, ok := pod.Labels[labelGatewayClass]; ok {
				t.Errorf("%s pod carries label %s=%q, want none", tc.name, labelGatewayClass, v)
			}
			if tc.hasProv {
				if sec := g.secret(secretName(tc.sandbox)); sec != nil {
					checkCleanMeta(t, tc.name+" provisioning Secret", sec.Labels, sec.Annotations)
				}
			}
			for _, role := range tc.roles {
				if sec := g.secret(roleSecretName(tc.sandbox, role)); sec != nil {
					checkCleanMeta(t, tc.name+" "+string(role)+" Secret", sec.Labels, sec.Annotations)
				}
			}
		}
	})

	t.Run("controller launch with no boot id set fails and never writes counter 0", func(t *testing.T) {
		g := newRig(t, nil)
		g.r.gatewayClassBoot.Store(0)
		g.launcher(controllerToken)
		_, err := g.r.Spawn(g.ctx, controllerSpec(t))
		if err == nil || !strings.Contains(err.Error(), "boot id") {
			t.Fatalf("controller Spawn with unset boot id = %v, want an error naming the unset boot id", err)
		}
		if s := g.sandbox(SandboxName(controllerToken)); s != nil {
			t.Fatalf("controller Spawn with unset boot id created Sandbox %s with seq %q, want none", s.Name, s.Spec.PodTemplate.Metadata.Annotations[gatewayClassSeqAnnotation])
		}

		// When a Suspended controller Sandbox already exists, a launch with boot id unset must also
		// fail before patching its pod template with counter 0.
		g.r.gatewayClassBoot.Store(7)
		loc := g.spawn(controllerSpec(t))
		if err := g.r.Release(g.ctx, runtime.Known{Claim: controllerToken, Locator: &loc}); err != nil {
			t.Fatal(err)
		}
		// The rig has no garbage collector. Finish the foreground delete's removal of the old
		// pod before recreating the Sandbox: a pod owned by the old UID at this name prevents
		// the controller from acknowledging the new Sandbox's suspension.
		if err := g.kube.Tracker().Delete(podsGVR, testNamespace, loc.Sandbox.Name); err != nil {
			t.Fatalf("collect the released controller's pod: %v", err)
		}
		// Seed a fresh Suspended controller Sandbox at counter 7, then clear boot id and try again.
		g.r.gatewayClassBoot.Store(7)
		l := launchOf(t, g.r, controllerSpec(t))
		created, err := g.r.createSandbox(g.ctx, l)
		if err != nil {
			t.Fatal(err)
		}
		g.eventually("the seeded controller's suspension acknowledgement to reach the store", func() bool {
			stored, err := g.r.storedObject(created.Name)
			return err == nil && stored != nil && stored.GetUID() == created.UID &&
				stored.GetResourceVersion() != created.ResourceVersion &&
				suspensionObserved(stored, created.Generation) && g.r.storedPod(created.Name) == nil
		})
		g.r.gatewayClassBoot.Store(0)
		g.launcher(controllerToken)
		_, err = g.r.Spawn(g.ctx, controllerSpec(t))
		if err == nil || !strings.Contains(err.Error(), "boot id") {
			t.Fatalf("controller Spawn over Suspended Sandbox with unset boot id = %v, want an error naming the unset boot id", err)
		}
		after := g.sandbox(created.Name)
		if after == nil {
			t.Fatal("the seeded Suspended controller Sandbox disappeared")
		}
		if got := after.Spec.PodTemplate.Metadata.Annotations[gatewayClassSeqAnnotation]; got != "7" {
			t.Errorf("template counter = %q after refused launch, want unchanged \"7\"", got)
		}
		if after.mode() != modeSuspended {
			t.Errorf("Sandbox operatingMode = %q after refused launch, want %q", after.mode(), modeSuspended)
		}
	})

	t.Run("issue launch fails its try when Store.GatewayClass fails", func(t *testing.T) {
		g := newRig(t, nil)
		boom := errors.New("gateway class store unavailable")
		g.store.failGatewayClass(boom)
		g.launcher(rootToken)
		_, err := g.r.Spawn(g.ctx, rootSpec(t))
		if !errors.Is(err, boom) {
			t.Fatalf("issue Spawn when Store.GatewayClass fails = %v, want %v", err, boom)
		}
		if s := g.sandbox(SandboxName(rootToken)); s != nil {
			t.Fatalf("issue Spawn when Store.GatewayClass fails created Sandbox %s, want none", s.Name)
		}
	})
}

func mustToken(t *testing.T, project, issue string, role claim.Role) claim.Token {
	t.Helper()
	tok, err := claim.NewToken(project, issue, role)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// PodDrift and IssuePodDrift read neither labelGatewayClass nor gatewayClassSeqAnnotation: adding
// or removing the mark and changing or removing its counter on a running pod's template produces
// no drift reason.
func TestTheGatewayClassMarkIsNoDrift(t *testing.T) {
	t.Parallel()

	patchTemplateMark := func(t *testing.T, g *rig, name string, ops ...jsonPatchOp) {
		t.Helper()
		body, err := json.Marshal(ops)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.dyn.Resource(sandboxGVR).Namespace(testNamespace).Patch(g.ctx, name, types.JSONPatchType, body, metav1.PatchOptions{}); err != nil {
			t.Fatalf("patch template mark on %s: %v", name, err)
		}
	}

	t.Run("mark added", func(t *testing.T) {
		g := newRig(t, nil)
		g.store.setGatewayClass(testTree, runtime.GatewayClass{
			Recorded: true, High: false, Seq: 1, OwnPriority: "P1", ResolvedKnown: true, ResolvedPriority: "P1",
		})
		loc := g.spawn(workerSpec(t))
		name := loc.Sandbox.Name
		before := g.sandbox(name)
		if before.Spec.PodTemplate.Metadata.Annotations[gatewayClassSeqAnnotation] != "1" {
			t.Fatalf("initial template seq = %q, want \"1\"", before.Spec.PodTemplate.Metadata.Annotations[gatewayClassSeqAnnotation])
		}

		patchTemplateMark(t, g, name,
			jsonPatchOp{Op: "add", Path: "/spec/podTemplate/metadata/labels/" + labelPatchEscape.Replace(labelGatewayClass), Value: gatewayClassHigh},
			jsonPatchOp{Op: "add", Path: "/spec/podTemplate/metadata/annotations/" + labelPatchEscape.Replace(gatewayClassSeqAnnotation), Value: "2"},
		)
		g.update(g.pod(name), func(p *corev1.Pod) {
			if p.Labels == nil {
				p.Labels = map[string]string{}
			}
			p.Labels[labelGatewayClass] = gatewayClassHigh
			if p.Annotations == nil {
				p.Annotations = map[string]string{}
			}
			p.Annotations[gatewayClassSeqAnnotation] = "2"
		})

		if drifted := driftReasonsOf(t, g, g.r, loc); len(drifted) > 0 {
			t.Errorf("PodDrift after adding mark = %v, want no drift", drifted)
		}
		if drifted, err := g.r.IssuePodDrift(g.ctx, testTree, loc.Sandbox.PodUID, []claim.Role{claim.RoleTester}); err != nil || len(drifted) > 0 {
			t.Errorf("IssuePodDrift after adding mark = (%v, %v), want no drift", drifted, err)
		}
	})

	t.Run("mark removed", func(t *testing.T) {
		g := newRig(t, nil)
		g.store.setGatewayClass(testTree, runtime.GatewayClass{
			Recorded: true, High: true, Seq: 4, OwnPriority: "P0", ResolvedKnown: true, ResolvedPriority: "P0",
		})
		loc := g.spawn(workerSpec(t))
		name := loc.Sandbox.Name
		before := g.sandbox(name)
		if before.Spec.PodTemplate.Metadata.Labels[labelGatewayClass] != gatewayClassHigh ||
			before.Spec.PodTemplate.Metadata.Annotations[gatewayClassSeqAnnotation] != "4" {
			t.Fatalf("initial template labels=%v annotations=%v, want high at seq 4",
				before.Spec.PodTemplate.Metadata.Labels, before.Spec.PodTemplate.Metadata.Annotations)
		}

		patchTemplateMark(t, g, name,
			jsonPatchOp{Op: "remove", Path: "/spec/podTemplate/metadata/labels/" + labelPatchEscape.Replace(labelGatewayClass)},
			jsonPatchOp{Op: "add", Path: "/spec/podTemplate/metadata/annotations/" + labelPatchEscape.Replace(gatewayClassSeqAnnotation), Value: "5"},
		)
		g.update(g.pod(name), func(p *corev1.Pod) {
			delete(p.Labels, labelGatewayClass)
			if p.Annotations == nil {
				p.Annotations = map[string]string{}
			}
			p.Annotations[gatewayClassSeqAnnotation] = "5"
		})

		if drifted := driftReasonsOf(t, g, g.r, loc); len(drifted) > 0 {
			t.Errorf("PodDrift after removing mark = %v, want no drift", drifted)
		}
		if drifted, err := g.r.IssuePodDrift(g.ctx, testTree, loc.Sandbox.PodUID, []claim.Role{claim.RoleTester}); err != nil || len(drifted) > 0 {
			t.Errorf("IssuePodDrift after removing mark = (%v, %v), want no drift", drifted, err)
		}

		// Removing the counter annotation too (rule (b) cleanup) is equally no drift.
		patchTemplateMark(t, g, name,
			jsonPatchOp{Op: "remove", Path: "/spec/podTemplate/metadata/annotations/" + labelPatchEscape.Replace(gatewayClassSeqAnnotation)},
		)
		if drifted := driftReasonsOf(t, g, g.r, loc); len(drifted) > 0 {
			t.Errorf("PodDrift after removing counter annotation = %v, want no drift", drifted)
		}
		if drifted, err := g.r.IssuePodDrift(g.ctx, testTree, loc.Sandbox.PodUID, []claim.Role{claim.RoleTester}); err != nil || len(drifted) > 0 {
			t.Errorf("IssuePodDrift after removing counter annotation = (%v, %v), want no drift", drifted, err)
		}
	})
}

// Patching only the gateway-class mark and counter on a running pod's Sandbox raises
// metadata.generation (generationTracker) while the Sandbox controller's status conditions still
// name the older generation. Both Observe and Probe continue to answer what they answered before.
func TestAMarkWrittenOverARunningPodLeavesItsObservationAsItWas(t *testing.T) {
	t.Parallel()

	for name, spec := range map[string]runtime.SpawnSpec{
		"issue pod":      workerSpec(t),
		"controller pod": controllerSpec(t),
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil)
			if spec.Issue != "" {
				g.store.setGatewayClass(spec.Issue, runtime.GatewayClass{
					Recorded: true, High: false, Seq: 1, OwnPriority: "P1", ResolvedKnown: true, ResolvedPriority: "P1",
				})
			}
			loc := g.spawn(spec)
			sbName := loc.Sandbox.Name
			before := g.sandbox(sbName)
			if before == nil {
				t.Fatalf("no Sandbox %s", sbName)
			}
			beforeGen := before.Generation

			// Record a Ready condition at the Sandbox's current generation, as the Agent Sandbox
			// controller leaves on a running Sandbox before a template patch.
			readyCond := []any{map[string]any{
				"type":               conditionReady,
				"status":             string(metav1.ConditionTrue),
				"reason":             "PodReady",
				"message":            "pod is ready",
				"observedGeneration": beforeGen,
			}}
			condPatch, err := json.Marshal([]jsonPatchOp{{Op: "add", Path: "/status", Value: map[string]any{"conditions": readyCond}}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := g.dyn.Resource(sandboxGVR).Namespace(testNamespace).Patch(g.ctx, sbName, types.JSONPatchType, condPatch, metav1.PatchOptions{}); err != nil {
				t.Fatalf("set status condition: %v", err)
			}
			g.eventually("the Ready condition at beforeGen to reach the store", func() bool {
				s, err := g.r.storedSandbox(sbName)
				return err == nil && s != nil && s.Generation == beforeGen && s.condition(conditionReady) != nil
			})

			beforeProbe, err := g.r.Probe(g.ctx, loc)
			if err != nil || beforeProbe.Kind != runtime.Alive {
				t.Fatalf("Probe before mark patch = (%+v, %v), want Alive", beforeProbe, err)
			}
			observations, err := g.r.Observe(g.ctx)
			if err != nil {
				t.Fatal(err)
			}
			beforeObs := next(t, observations)
			if beforeObs.Kind != runtime.Alive || beforeObs.Locator != loc {
				t.Fatalf("Observe before mark patch = %+v, want Alive at %+v", beforeObs, loc)
			}

			// Patch only the gateway-class mark and counter on the Sandbox's pod template;
			// generationTracker bumps metadata.generation while status.conditions still holds
			// observedGeneration == beforeGen.
			markOps := []jsonPatchOp{
				{Op: "add", Path: "/spec/podTemplate/metadata/labels/" + labelPatchEscape.Replace(labelGatewayClass), Value: gatewayClassHigh},
				{Op: "add", Path: "/spec/podTemplate/metadata/annotations/" + labelPatchEscape.Replace(gatewayClassSeqAnnotation), Value: "99"},
			}
			markPatch, err := json.Marshal(markOps)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := g.dyn.Resource(sandboxGVR).Namespace(testNamespace).Patch(g.ctx, sbName, types.JSONPatchType, markPatch, metav1.PatchOptions{}); err != nil {
				t.Fatalf("patch mark on %s: %v", sbName, err)
			}
			g.eventually("the Sandbox's raised generation to reach the store", func() bool {
				s, err := g.r.storedSandbox(sbName)
				return err == nil && s != nil && s.Generation > beforeGen
			})

			stored, err := g.r.storedSandbox(sbName)
			if err != nil || stored == nil {
				t.Fatalf("storedSandbox(%s) = (%v, %v)", sbName, stored, err)
			}
			if stored.Generation <= beforeGen {
				t.Fatalf("Sandbox generation = %d, want > %d after mark patch", stored.Generation, beforeGen)
			}
			if len(stored.Status.Conditions) == 0 || stored.Status.Conditions[0].ObservedGeneration != beforeGen {
				t.Fatalf("Sandbox conditions = %+v, want ObservedGeneration still at %d", stored.Status.Conditions, beforeGen)
			}
			if stored.condition(conditionReady) != nil {
				t.Fatalf("Sandbox condition(%q) matched despite stale ObservedGeneration", conditionReady)
			}

			afterObs := next(t, observations)
			if afterObs.Kind != beforeObs.Kind || afterObs.Locator != beforeObs.Locator || afterObs.Detail != beforeObs.Detail || afterObs.Displaced != beforeObs.Displaced {
				t.Errorf("Observe after mark patch = %+v, want same as before %+v", afterObs, beforeObs)
			}
			afterProbe, err := g.r.Probe(g.ctx, loc)
			if err != nil {
				t.Fatalf("Probe after mark patch: %v", err)
			}
			if afterProbe.Kind != beforeProbe.Kind || afterProbe.Locator != beforeProbe.Locator || afterProbe.Detail != beforeProbe.Detail || afterProbe.Displaced != beforeProbe.Displaced {
				t.Errorf("Probe after mark patch = %+v, want same as before %+v", afterProbe, beforeProbe)
			}
		})
	}
}
