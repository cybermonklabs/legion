package actorrequests

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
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

// A rescue copies /work from the claim, mounted read-only in a rescue pod of actor-rescue, less PID
// 1's state directory, and deletes the pod.
func TestARescueCopiesTheClaimReadOnlyAndDeletesItsPod(t *testing.T) {
	t.Parallel()
	kube := fake.NewClientset()
	var mu sync.Mutex
	var created *corev1.Pod
	deleted := false
	kube.PrependReactor("create", "pods", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		pod := action.(k8stesting.CreateAction).GetObject().(*corev1.Pod).DeepCopy()
		pod.Name, pod.UID = pod.GenerateName+"x1", types.UID("9a9a9a9a-0000-4000-8000-000000000001")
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
	if err := CopyClaim(context.Background(), kube.CoreV1().Pods(RescueNamespace), exec, issuedFor(issueActor), rescueImage, "stg-mvm-8g", &out); err != nil {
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
	if created.Namespace != RescueNamespace || spec.ServiceAccountName != RescueAccount || volume == nil || volume.ClaimName != "actor-"+issueActor || !volume.ReadOnly ||
		!spec.Containers[0].VolumeMounts[0].ReadOnly || *spec.AutomountServiceAccountToken || spec.NodeSelector["cloud.google.com/gke-nodepool"] != "stg-mvm-8g" {
		t.Errorf("the rescue pod is %+v, want actor-rescue's pod that mounts the actor's claim read-only on the worker pool", created)
	}
	for name, args := range map[string][2]string{
		"an image by tag":          {"us-docker.pkg.dev/theorem/copy:latest", "stg-mvm-8g"},
		"a pool the share refuses": {rescueImage, "default-pool"},
	} {
		if err := CopyClaim(context.Background(), kube.CoreV1().Pods(RescueNamespace), exec, issuedFor(issueActor), args[0], args[1], io.Discard); err == nil ||
			!strings.Contains(err.Error(), "digest-pinned copy image and a worker pool") {
			t.Errorf("CopyClaim with %s = %v, want a refusal before any pod", name, err)
		}
	}
}
