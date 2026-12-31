package callerrecord

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// The contract's values, written here and not taken from the code.
const (
	testNamespace = "model-gateway-callers"
	testProject   = "legion"
	testName      = "legion-callers"
	// testIssuer is a made-up issuer: no fixture names a real cluster.
	testIssuer = "https://container.googleapis.com/v1/projects/example/locations/example-1/clusters/example"
)

var configMaps = schema.GroupResource{Resource: "configmaps"}

// versioned makes the fake clientset keep resourceVersions as an API server does: each create and
// update stamps a new one, and an update whose resourceVersion is not the stored object's is
// refused with 409 Conflict. The plain fake stores no resourceVersion and refuses nothing, so a
// writer that ignored the version would pass against it.
func versioned(t *testing.T, objects ...*corev1.ConfigMap) *kubefake.Clientset {
	t.Helper()
	client := kubefake.NewSimpleClientset()
	var next atomic.Int64
	next.Store(100)
	stamp := func(cm *corev1.ConfigMap) {
		cm.ResourceVersion = strconv.FormatInt(next.Add(1), 10)
		if cm.UID == "" {
			cm.UID = types.UID("uid-of-" + cm.Namespace + "-" + cm.Name)
		}
	}
	client.PrependReactor("update", "configmaps", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		cm := action.(k8stesting.UpdateAction).GetObject().(*corev1.ConfigMap)
		if held, ok := stored(client, action.GetNamespace(), cm.Name); ok && held.ResourceVersion != cm.ResourceVersion {
			return true, nil, apierrors.NewConflict(configMaps, cm.Name, errors.New("the object has been modified"))
		}
		stamp(cm)
		return false, nil, nil
	})
	for _, cm := range objects {
		held := cm.DeepCopy()
		stamp(held)
		if err := client.Tracker().Add(held); err != nil {
			t.Fatal(err)
		}
	}
	return client
}

// deployed is the project's record as the deployment makes it: the name, the two labels and an
// empty callers array, with no writtenAt.
func deployed() *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: testName, Namespace: testNamespace, Labels: map[string]string{
			"model-gateway.theorem.dev/caller-record": "v1", "legion.dev/project": testProject}},
		Data: map[string]string{"callers": "[]"},
	}
}

// stored reads the fake's stored object without a client call, so it records no action.
func stored(client *kubefake.Clientset, namespace, name string) (*corev1.ConfigMap, bool) {
	obj, err := client.Tracker().Get(corev1.SchemeGroupVersion.WithResource("configmaps"), namespace, name)
	if err != nil {
		return nil, false
	}
	return obj.(*corev1.ConfigMap), true
}

// overtake writes the stored record as another writer does, which gives it a new resourceVersion.
func overtake(t *testing.T, client *kubefake.Clientset) {
	t.Helper()
	current, ok := stored(client, testNamespace, testName)
	if !ok {
		t.Fatalf("no stored record %s to overtake", testName)
	}
	other := current.DeepCopy()
	other.ResourceVersion = "9" + current.ResourceVersion
	other.Data = map[string]string{"callers": "[]", "writtenAt": "2026-12-31T00:00:00Z"}
	if err := client.Tracker().Update(corev1.SchemeGroupVersion.WithResource("configmaps"), other, testNamespace); err != nil {
		t.Error(err)
	}
}

func newTestWriter(t *testing.T, client *kubefake.Clientset) *Writer {
	t.Helper()
	w, err := NewWriter(client, testProject)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func actions(client *kubefake.Clientset, verb string) []k8stesting.Action {
	var matched []k8stesting.Action
	for _, action := range client.Actions() {
		if action.GetVerb() == verb && action.GetResource().Resource == "configmaps" {
			matched = append(matched, action)
		}
	}
	return matched
}

func refuse(client *kubefake.Clientset, verb string, err error) {
	client.PrependReactor(verb, "configmaps", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
		return true, nil, err
	})
}

// entryJSON is one entry of the callers array as the contract spells it, written here: the issue is
// absent for the controller.
func entryJSON(uid, class, issue string) string {
	if issue == "" {
		return fmt.Sprintf(`{"issuer":%q,"uid":%q,"class":%q}`, testIssuer, uid, class)
	}
	return fmt.Sprintf(`{"issuer":%q,"uid":%q,"class":%q,"issue":%q}`, testIssuer, uid, class, issue)
}

func TestAWriteSetsTheCallersAndWrittenAtAloneAndKeepsTheDeploymentsMetadata(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	held := deployed()
	// What the deployment or a person may add beside the contract: a label, an annotation, a stale
	// data key and binaryData. A wrong project label and a missing record label are set right.
	held.Labels["app.kubernetes.io/managed-by"] = "pulumi"
	held.Labels["legion.dev/project"] = "other"
	delete(held.Labels, "model-gateway.theorem.dev/caller-record")
	held.Annotations = map[string]string{"pulumi.com/autonamed": "false"}
	held.Data["stale"] = "x"
	held.BinaryData = map[string][]byte{"blob": []byte("x")}
	client := versioned(t, held)
	w := newTestWriter(t, client)
	if w.Name() != testName {
		t.Fatalf("the writer's object is %s, want %s", w.Name(), testName)
	}
	read, err := w.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	callers := "[" + entryJSON("uid-pod-1", "high", "LEGION-208") + "]"
	at := time.Date(2026, 12, 31, 5, 0, 0, 0, time.FixedZone("UTC+2", 2*3600))
	if _, err := w.Write(ctx, read, callers, at); err != nil {
		t.Fatal(err)
	}
	cm, _ := stored(client, testNamespace, testName)
	wantData := map[string]string{"callers": callers, "writtenAt": "2026-12-31T03:00:00Z"}
	wantLabels := map[string]string{"model-gateway.theorem.dev/caller-record": "v1", "legion.dev/project": "legion", "app.kubernetes.io/managed-by": "pulumi"}
	switch {
	case !maps.Equal(cm.Data, wantData):
		t.Errorf("data = %v, want %v", cm.Data, wantData)
	case cm.BinaryData != nil:
		t.Errorf("binaryData = %v, want none", cm.BinaryData)
	case !maps.Equal(cm.Labels, wantLabels):
		t.Errorf("labels = %v, want %v", cm.Labels, wantLabels)
	case !maps.Equal(cm.Annotations, held.Annotations):
		t.Errorf("annotations = %v, want the deployment's %v", cm.Annotations, held.Annotations)
	}
	if n := len(actions(client, "create")) + len(actions(client, "delete")); n != 0 {
		t.Errorf("the writer sent %d creates or deletes, want none: the deployment makes the object", n)
	}
}

func TestAWriteAtAnOlderResourceVersionIsRefusedAndChangesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	client := versioned(t, deployed())
	w := newTestWriter(t, client)
	read, err := w.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	overtake(t, client)
	before, _ := stored(client, testNamespace, testName)
	_, err = w.Write(ctx, read, "["+entryJSON("uid-pod-1", "high", "LEGION-208")+"]", time.Now())
	if !apierrors.IsConflict(err) {
		t.Fatalf("the write at the old resourceVersion = %v, want a 409 Conflict", err)
	}
	if after, _ := stored(client, testNamespace, testName); !maps.Equal(after.Data, before.Data) {
		t.Errorf("the refused write changed the data to %v, want %v", after.Data, before.Data)
	}
}

func TestEncodeSortsByIssuerThenUIDAndLeavesOutTheControllersIssue(t *testing.T) {
	t.Parallel()
	const other = "https://container.googleapis.com/v1/projects/example/locations/example-2/clusters/example"
	got, err := Encode([]Entry{
		{Issuer: testIssuer, UID: "uid-c", Class: "normal", Issue: "LEGION-3"},
		{Issuer: other, UID: "uid-a", Class: "high", Issue: "LEGION-1"},
		{Issuer: testIssuer, UID: "uid-ctl", Class: "high"},
		{Issuer: testIssuer, UID: "uid-b", Class: "high", Issue: "LEGION-2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "[" + entryJSON("uid-b", "high", "LEGION-2") + "," + entryJSON("uid-c", "normal", "LEGION-3") + "," +
		entryJSON("uid-ctl", "high", "") + "," +
		fmt.Sprintf(`{"issuer":%q,"uid":"uid-a","class":"high","issue":"LEGION-1"}`, other) + "]"
	if got != want {
		t.Errorf("Encode =\n%s\nwant\n%s", got, want)
	}
	if empty, err := Encode(nil); err != nil || empty != "[]" {
		t.Errorf("Encode(nil) = %q, %v; want [] (an empty array, not null)", empty, err)
	}
}

func TestEncodeRefusesAnEntryOutsideTheContractAndAnArrayTooLargeForAConfigMap(t *testing.T) {
	t.Parallel()
	for name, e := range map[string]Entry{
		"a class neither high nor normal": {Issuer: testIssuer, UID: "uid-1", Class: "urgent", Issue: "LEGION-1"},
		"no uid":                          {Issuer: testIssuer, Class: "high", Issue: "LEGION-1"},
		"no issuer":                       {UID: "uid-1", Class: "high", Issue: "LEGION-1"},
		"an issuer with whitespace":       {Issuer: testIssuer + " ", UID: "uid-1", Class: "high"},
		"an issue with whitespace":        {Issuer: testIssuer, UID: "uid-1", Class: "high", Issue: " LEGION-1"},
	} {
		if got, err := Encode([]Entry{{Issuer: testIssuer, UID: "uid-ok", Class: "normal", Issue: "LEGION-9"}, e}); err == nil {
			t.Errorf("%s: Encode = %s, want a refusal", name, got)
		}
	}
	// About 165 bytes an entry: 8000 entries are more than a ConfigMap's 1 MiB, 1000 are far less.
	many := make([]Entry, 8000)
	for i := range many {
		many[i] = Entry{Issuer: testIssuer, UID: fmt.Sprintf("uid-%08d", i), Class: "normal", Issue: fmt.Sprintf("LEGION-%d", i)}
	}
	if got, err := Encode(many); err == nil {
		t.Errorf("Encode of 8000 entries = %d bytes and no error, want a refusal above a ConfigMap's 1 MiB", len(got))
	}
	if _, err := Encode(many[:1000]); err != nil {
		t.Errorf("Encode of 1000 entries = %v, want them written", err)
	}
}

func TestNotDeployedIsAForbiddenOrAMissingObject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"403":                   {apierrors.NewForbidden(configMaps, testName, errors.New("no grant")), true},
		"no object":             {apierrors.NewNotFound(configMaps, testName), true},
		"no namespace":          {apierrors.NewNotFound(schema.GroupResource{Resource: "namespaces"}, testNamespace), true},
		"409":                   {apierrors.NewConflict(configMaps, testName, errors.New("modified")), false},
		"500":                   {apierrors.NewInternalError(errors.New("etcd")), false},
		"422":                   {apierrors.NewInvalid(schema.GroupKind{Kind: "ConfigMap"}, testName, nil), false},
		"a plain error":         {errors.New("dial tcp: refused"), false},
		"a wrapped 403":         {fmt.Errorf("read: %w", apierrors.NewForbidden(configMaps, testName, errors.New("no grant"))), true},
		"no error":              {nil, false},
		"a wrapped plain error": {fmt.Errorf("read: %w", errors.New("timeout")), false},
	} {
		if got := NotDeployed(tc.err); got != tc.want {
			t.Errorf("%s: NotDeployed(%v) = %v, want %v", name, tc.err, got, tc.want)
		}
	}
	// The writer's own errors keep the API's status for NotDeployed.
	client := versioned(t)
	if _, err := newTestWriter(t, client).Read(ctx); !NotDeployed(err) || !strings.Contains(err.Error(), testName) {
		t.Errorf("the read of a missing object = %v, want a NotDeployed error that names %s", err, testName)
	}
	refusing := versioned(t, deployed())
	refuse(refusing, "update", apierrors.NewForbidden(configMaps, testName, errors.New("no grant")))
	w := newTestWriter(t, refusing)
	read, err := w.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(ctx, read, "[]", time.Now()); !NotDeployed(err) {
		t.Errorf("the refused write = %v, want a NotDeployed error", err)
	}
}

func TestNewWriterRefusesAProjectNoObjectNameCanStartWith(t *testing.T) {
	t.Parallel()
	for _, project := range []string{"", "Legion", "le_gion", "-legion"} {
		if _, err := NewWriter(kubefake.NewSimpleClientset(), project); err == nil {
			t.Errorf("NewWriter(%q) gave a writer, want a refusal", project)
		}
	}
	if _, err := NewWriter(nil, testProject); err == nil {
		t.Error("NewWriter with no client gave a writer, want a refusal")
	}
	w := newTestWriter(t, versioned(t, deployed()))
	if _, err := w.Write(context.Background(), nil, "[]", time.Now()); err == nil {
		t.Error("a write with no read object succeeded, want a refusal")
	}
}
