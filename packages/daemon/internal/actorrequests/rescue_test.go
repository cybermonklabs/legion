package actorrequests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"
)

const rescueImage = "us-docker.pkg.dev/theorem/copy@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func issuedFor(uid string) IssuedClaim {
	return IssuedClaim{ActorUID: uid, ExternalVolumeUID: "5e6f7a8b-9c0d-4e1f-a2b3-c4d5e6f7a8b9", Namespace: RescueNamespace,
		ClaimName: "actor-" + uid, ClaimUID: "11111111-2222-4333-8444-555555555555", VolumeName: RescueNamespace + "-" + uid, ReadOnly: true}
}

// The daemon takes only the writer's read-only claim of the actor it asked for.
func TestARescueTakesOnlyTheReadOnlyClaimOfItsActor(t *testing.T) {
	t.Parallel()
	if err := CheckIssued(issuedFor(issueActor), issueActor); err != nil {
		t.Fatalf("CheckIssued of the writer's claim = %v, want nil", err)
	}
	for name, change := range map[string]func(*IssuedClaim){
		"a writable claim":           func(c *IssuedClaim) { c.ReadOnly = false },
		"another actor's claim":      func(c *IssuedClaim) { c.ActorUID = otherActor },
		"a claim in another place":   func(c *IssuedClaim) { c.Namespace = "default" },
		"a claim of another name":    func(c *IssuedClaim) { c.ClaimName = "actor-" + otherActor },
		"a volume of another name":   func(c *IssuedClaim) { c.VolumeName = "pv-" + issueActor },
		"a claim UID that is no UID": func(c *IssuedClaim) { c.ClaimUID = "x" },
		"no volume UID":              func(c *IssuedClaim) { c.ExternalVolumeUID = "" },
	} {
		claim := issuedFor(issueActor)
		change(&claim)
		if err := CheckIssued(claim, issueActor); err == nil {
			t.Errorf("CheckIssued of %s = nil, want a refusal", name)
		}
	}
}

// The claim client sends the writer the daemon's token from its file, read at each request, and the
// request as the writer reads it.
func TestTheClaimClientSendsTheDaemonsTokenAndTheActorsRecord(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var bearers []string
	var got ClaimRequest
	writer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != ClaimPath {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		bearers = append(bearers, r.Header.Get("Authorization"))
		mu.Unlock()
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(issuedFor(got.ActorUID))
	}))
	t.Cleanup(writer.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("first-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	client := ClaimClient{Origin: writer.URL, HTTP: writer.Client(), TokenFile: tokenFile}
	want := ClaimRequest{ActorUID: issueActor, Atespace: infraAtespace, ActorName: "legion-infra-208-abc", ExternalVolume: issueActor, Purpose: ClaimRescue}
	issued, err := client.Issue(context.Background(), want)
	if err != nil || CheckIssued(issued, issueActor) != nil || got != want {
		t.Fatalf("Issue = %+v, %v; the writer read %+v, want %+v and the writer's claim", issued, err, got, want)
	}
	if err := os.WriteFile(tokenFile, []byte("renewed-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Issue(context.Background(), want); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(bearers, []string{"Bearer first-token", "Bearer renewed-token"}) {
		t.Errorf("the writer got the bearers %q, want the file's token at each request", bearers)
	}
	for _, origin := range []string{"http://writer.internal", writer.URL + "/v1", "https://user@writer.internal"} {
		if _, err := (ClaimClient{Origin: origin, HTTP: writer.Client(), TokenFile: tokenFile}).Issue(context.Background(), want); err == nil {
			t.Errorf("Issue at %q = nil error, want a refusal of an address that is no https origin", origin)
		}
	}
}

// productionPlacement is production's rescue placement, as agent-infra's workernodes gives it: the
// shared microVM compute class, and its two taints.
var productionPlacement = Placement{
	NodeSelector: map[string]string{"cloud.google.com/compute-class": "shared-microvm"},
	Tolerations: []corev1.Toleration{
		{Key: "cloud.google.com/compute-class", Operator: corev1.TolerationOpEqual, Value: "shared-microvm", Effect: corev1.TaintEffectNoSchedule},
		{Key: "sandbox.gke.io/runtime", Operator: corev1.TolerationOpEqual, Value: "microvm", Effect: corev1.TaintEffectNoSchedule},
	},
}

// A rescue copies /work from the claim, mounted read-only in the rescue pod of actor-rescue that the
// caller names, less PID 1's state directory, and deletes the pod. The pod carries exactly the node
// selector and the tolerations of its placement, which the share's admission requires, and no other
// key. A placement the admission cannot admit is refused before any pod.
func TestARescueCopiesTheClaimReadOnlyAndDeletesItsPod(t *testing.T) {
	t.Parallel()
	kube := fake.NewClientset()
	var mu sync.Mutex
	var created *corev1.Pod
	deleted := false
	kube.PrependReactor("create", "pods", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		pod := action.(k8stesting.CreateAction).GetObject().(*corev1.Pod).DeepCopy()
		pod.UID = types.UID("9a9a9a9a-0000-4000-8000-000000000001")
		mu.Lock()
		created = pod.DeepCopy()
		mu.Unlock()
		return true, pod, nil
	})
	kube.PrependReactor("get", "pods", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		if created == nil || deleted {
			return true, nil, apierrors.NewNotFound(schema.GroupResource{Resource: "pods"}, action.(k8stesting.GetAction).GetName())
		}
		pod := created.DeepCopy()
		pod.Status.Phase = corev1.PodRunning
		pod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: rescueContainer, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}
		return true, pod, nil
	})
	kube.PrependReactor("delete", "pods", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		deleted = true
		return true, nil, nil
	})
	var command []string
	exec := func(_ context.Context, pod, container string, cmd []string, out io.Writer) error {
		command = append([]string{pod, container}, cmd...)
		_, err := io.WriteString(out, "tar bytes")
		return err
	}
	var out bytes.Buffer
	if err := CopyClaim(context.Background(), kube.CoreV1().Pods(RescueNamespace), exec, issuedFor(issueActor), "rescue-x1", rescueImage, productionPlacement, time.Now().Add(time.Minute), &out); err != nil {
		t.Fatalf("CopyClaim = %v", err)
	}
	if out.String() != "tar bytes" || !deleted {
		t.Fatalf("CopyClaim wrote %q, deleted the pod %t; want the archive and the pod deleted", out.String(), deleted)
	}
	if want := []string{"rescue-x1", rescueContainer, "tar", "-C", "/work", "--exclude=./" + ActorStateDir, "-cf", "-", "."}; !slices.Equal(command, want) {
		t.Errorf("the copy ran %q, want %q", command, want)
	}
	spec := created.Spec
	volume := spec.Volumes[0].PersistentVolumeClaim
	if created.Name != "rescue-x1" || created.Namespace != RescueNamespace || spec.ServiceAccountName != RescueAccount || volume == nil || volume.ClaimName != "actor-"+issueActor || !volume.ReadOnly ||
		!spec.Containers[0].VolumeMounts[0].ReadOnly || *spec.AutomountServiceAccountToken {
		t.Errorf("the rescue pod is %+v, want actor-rescue's pod that mounts the actor's claim read-only", created)
	}
	if !maps.Equal(spec.NodeSelector, productionPlacement.NodeSelector) || !slices.Equal(spec.Tolerations, productionPlacement.Tolerations) {
		t.Errorf("the rescue pod has the node selector %v and the tolerations %+v, want exactly %v and %+v",
			spec.NodeSelector, spec.Tolerations, productionPlacement.NodeSelector, productionPlacement.Tolerations)
	}
	withToleration := func(t corev1.Toleration) Placement {
		return Placement{NodeSelector: productionPlacement.NodeSelector, Tolerations: []corev1.Toleration{t}}
	}
	for name, c := range map[string]struct {
		image     string
		placement Placement
		want      string
	}{
		"an image by tag":               {"us-docker.pkg.dev/theorem/copy:latest", productionPlacement, "digest-pinned copy image"},
		"no node selector":              {rescueImage, Placement{Tolerations: productionPlacement.Tolerations}, "needs a node selector"},
		"a node selector with no value": {rescueImage, Placement{NodeSelector: map[string]string{"ate.theorem.dev/worker-class": ""}}, "is not a label and a value"},
		"a toleration by Exists": {rescueImage, withToleration(corev1.Toleration{Key: "sandbox.gke.io/runtime", Operator: corev1.TolerationOpExists,
			Effect: corev1.TaintEffectNoSchedule}), "the operator Equal"},
		"a toleration with no operator written": {rescueImage, withToleration(corev1.Toleration{Key: "sandbox.gke.io/runtime", Value: "microvm",
			Effect: corev1.TaintEffectNoSchedule}), "the operator Equal"},
		"a toleration with no effect": {rescueImage, withToleration(corev1.Toleration{Key: "sandbox.gke.io/runtime", Operator: corev1.TolerationOpEqual,
			Value: "microvm"}), "no taint effect"},
	} {
		if err := CopyClaim(context.Background(), kube.CoreV1().Pods(RescueNamespace), exec, issuedFor(issueActor), "rescue-x1", c.image, c.placement, time.Now().Add(time.Minute), io.Discard); err == nil ||
			!strings.Contains(err.Error(), c.want) {
			t.Errorf("CopyClaim with %s = %v, want a refusal naming %q before any pod", name, err, c.want)
		}
	}
}

// The review's round-2 defect 4: a rescue pod's create carries a server-side timeout, so that its
// record can learn when no create of the pod can still commit. Each request of the rescue pods
// carries the timeout parameter RescueCreateTimeout. A create that the API server's own timeout ends
// (504 Timeout, which does not undo a write the server sent on) is ErrRescuePodMayRemain. A create
// due before a time that passed is not sent. The control is RescuePods with no timeout of its own:
// its create carries no timeout parameter.
func TestARescuePodsCreateCarriesItsServerSideTimeoutAndIsSentOnlyBeforeItsSendBy(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var creates []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/namespaces/"+RescueNamespace+"/pods" {
			http.Error(w, "this fake API serves only the create of a rescue pod", http.StatusNotFound)
			return
		}
		mu.Lock()
		creates = append(creates, r.URL.Query().Get("timeout"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusGatewayTimeout)
		_ = json.NewEncoder(w).Encode(metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusFailure,
			Reason: metav1.StatusReasonTimeout, Code: http.StatusGatewayTimeout, Message: "Timeout: request did not complete within the allotted timeout"})
	}))
	t.Cleanup(api.Close)
	pods, err := RescuePods(&rest.Config{Host: api.URL})
	if err != nil {
		t.Fatal(err)
	}
	exec := func(context.Context, string, string, []string, io.Writer) error {
		t.Error("the copy ran although the pod's create got no answer")
		return nil
	}
	err = CopyClaim(context.Background(), pods, exec, issuedFor(issueActor), "rescue-x1", rescueImage, productionPlacement, time.Now().Add(time.Minute), io.Discard)
	if !errors.Is(err, ErrRescuePodMayRemain) {
		t.Errorf("CopyClaim whose create the API server's timeout ended = %v, want ErrRescuePodMayRemain", err)
	}
	mu.Lock()
	got := slices.Clone(creates)
	mu.Unlock()
	if want := RescueCreateTimeout.String(); len(got) != 1 || got[0] != want {
		t.Fatalf("the creates carried the timeout parameters %q, want one create with %q", got, want)
	}
	err = CopyClaim(context.Background(), pods, exec, issuedFor(issueActor), "rescue-x2", rescueImage, productionPlacement, time.Now().Add(-time.Second), io.Discard)
	if err == nil || errors.Is(err, ErrRescuePodMayRemain) || !strings.Contains(err.Error(), "nothing is sent") {
		t.Errorf("CopyClaim whose create was due before a time that passed = %v, want a refusal that sent nothing", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(creates) != 1 {
		t.Errorf("the API took %d creates, want only the first: the second was due before a time that passed", len(creates))
	}
}

// A worker pool takes the placement of its class: the class of its own name, or the longest class
// whose name and a `-` begin it. A pool of no configured class, and no pool, are refused.
func TestAWorkerPoolTakesThePlacementOfItsClass(t *testing.T) {
	t.Parallel()
	staging := func(class string) Placement {
		return Placement{NodeSelector: map[string]string{"ate.theorem.dev/worker-class": class},
			Tolerations: []corev1.Toleration{{Key: "ate.dev/sandboxClass", Operator: corev1.TolerationOpEqual, Value: "microvm", Effect: corev1.TaintEffectNoSchedule}}}
	}
	placements := Placements{"mvm-4g": staging("mvm-4g"), "mvm-8g": staging("mvm-8g"), "mvm-16g": staging("mvm-16g"), "mvm-16g-big": staging("mvm-16g")}
	for pool, want := range map[string]string{"mvm-8g": "mvm-8g", "mvm-8g-default": "mvm-8g", "mvm-16g-a.b": "mvm-16g", "mvm-16g-big-1": "mvm-16g-big"} {
		class, placement, err := placements.For(pool)
		if err != nil || class != want || !maps.Equal(placement.NodeSelector, placements[want].NodeSelector) {
			t.Errorf("For(%q) = %q, %+v, %v; want the class %s and its placement", pool, class, placement, err, want)
		}
	}
	for _, pool := range []string{"", "mvm-8gx", "default-pool", "stg-mvm-8g"} {
		if class, _, err := placements.For(pool); err == nil {
			t.Errorf("For(%q) = %q, want a refusal: the pool is of no configured class", pool, class)
		}
	}
}

// A rescue pod is gone only once the cluster answers NotFound for its name: RemovePod deletes a pod
// that is there and answers false while it terminates, since its containers may still mount the
// claim; an error of the read is no answer.
//
// Control: a RemovePod that takes a delete that succeeded for the pod's removal answers true for the
// pod that still terminates.
func TestARescuePodIsGoneOnlyOnceItsNameIsNotFound(t *testing.T) {
	t.Parallel()
	kube := fake.NewClientset()
	var mu sync.Mutex
	present, deletes, readErr := true, 0, error(nil)
	kube.PrependReactor("delete", "pods", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		deletes++
		if !present {
			return true, nil, apierrors.NewNotFound(schema.GroupResource{Resource: "pods"}, action.(k8stesting.DeleteAction).GetName())
		}
		return true, nil, nil
	})
	kube.PrependReactor("get", "pods", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		if readErr != nil {
			return true, nil, readErr
		}
		if !present {
			return true, nil, apierrors.NewNotFound(schema.GroupResource{Resource: "pods"}, action.(k8stesting.GetAction).GetName())
		}
		return true, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: RescueNamespace, Name: "rescue-x1"}}, nil
	})
	pods := kube.CoreV1().Pods(RescueNamespace)
	if gone, err := RemovePod(context.Background(), pods, "rescue-x1"); err != nil || gone || deletes != 1 {
		t.Fatalf("RemovePod of a pod that terminates = %t, %v (deletes %d), want false after one delete", gone, err, deletes)
	}
	mu.Lock()
	readErr = apierrors.NewServiceUnavailable("the cluster does not answer")
	mu.Unlock()
	if gone, err := RemovePod(context.Background(), pods, "rescue-x1"); err == nil || gone {
		t.Fatalf("RemovePod whose read fails = %t, %v, want an error and not gone", gone, err)
	}
	mu.Lock()
	present, readErr = false, nil
	mu.Unlock()
	if gone, err := RemovePod(context.Background(), pods, "rescue-x1"); err != nil || !gone {
		t.Fatalf("RemovePod of a pod whose name is not found = %t, %v, want gone", gone, err)
	}
}
