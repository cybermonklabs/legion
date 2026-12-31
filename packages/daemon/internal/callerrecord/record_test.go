package callerrecord

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const (
	testNamespace = "model-gateway-callers"
	testProject   = "legion"
	testIssuer    = "https://container.googleapis.com/v1/projects/theorem-agent-staging/locations/us-west1/clusters/dispatch-stg"
)

var configMaps = schema.GroupResource{Resource: "configmaps"}

// versioned makes the fake clientset keep resourceVersions as an API server does: each create and
// update stamps a new one, and an update or a delete whose resourceVersion or UID precondition is
// not the stored object's is refused with 409 Conflict. The plain fake stores no resourceVersion
// and refuses nothing, so a writer that ignored the version would pass against it.
func versioned(t *testing.T, objects ...k8sruntime.Object) *kubefake.Clientset {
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
	stored := func(ns, name string) (*corev1.ConfigMap, bool) {
		obj, err := client.Tracker().Get(corev1.SchemeGroupVersion.WithResource("configmaps"), ns, name)
		if err != nil {
			return nil, false
		}
		return obj.(*corev1.ConfigMap), true
	}
	client.PrependReactor("create", "configmaps", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		stamp(action.(k8stesting.CreateAction).GetObject().(*corev1.ConfigMap))
		return false, nil, nil
	})
	client.PrependReactor("update", "configmaps", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		cm := action.(k8stesting.UpdateAction).GetObject().(*corev1.ConfigMap)
		if held, ok := stored(action.GetNamespace(), cm.Name); ok && held.ResourceVersion != cm.ResourceVersion {
			return true, nil, apierrors.NewConflict(configMaps, cm.Name, nil)
		}
		stamp(cm)
		return false, nil, nil
	})
	client.PrependReactor("delete", "configmaps", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		deleting := action.(k8stesting.DeleteAction)
		held, ok := stored(action.GetNamespace(), deleting.GetName())
		if pre := deleting.GetDeleteOptions().Preconditions; ok && pre != nil &&
			(pre.ResourceVersion != nil && *pre.ResourceVersion != held.ResourceVersion || pre.UID != nil && *pre.UID != held.UID) {
			return true, nil, apierrors.NewConflict(configMaps, deleting.GetName(), nil)
		}
		return false, nil, nil
	})
	for _, obj := range objects {
		cm := obj.(*corev1.ConfigMap).DeepCopy()
		stamp(cm)
		if err := client.Tracker().Add(cm); err != nil {
			t.Fatal(err)
		}
	}
	return client
}

func newTestWriter(t *testing.T, client *kubefake.Clientset) *Writer {
	t.Helper()
	w, err := NewWriter(client, testNamespace, testProject)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func readRecord(t *testing.T, client *kubefake.Clientset, namespace, name string) (*corev1.ConfigMap, bool) {
	t.Helper()
	cm, err := client.CoreV1().ConfigMaps(namespace).Get(context.Background(), name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return cm, true
}

func verbs(client *kubefake.Clientset, verb string) []k8stesting.Action {
	var matched []k8stesting.Action
	for _, action := range client.Actions() {
		if action.GetVerb() == verb && action.GetResource().Resource == "configmaps" {
			matched = append(matched, action)
		}
	}
	return matched
}

func foreignRecord(name, project, namespace string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: map[string]string{
			"model-gateway.theorem.dev/caller-record": "v1", "legion.dev/project": project}},
		Data: map[string]string{"issuer": testIssuer, "uid": "uid-" + name, "class": "high", "issue": "OTHER-1"},
	}
}

func TestTheRecordsNameIsTheProjectAndTheHashOfItsIssuerAndUID(t *testing.T) {
	t.Parallel()
	// Each want is the project, a dash and the first 32 hex characters of
	// `printf '<issuer>\n<uid>' | sha256sum`, as the contract defines the name.
	for _, tc := range []struct{ project, issuer, uid, want string }{
		{"infra", "https://container.googleapis.com/v1/projects/theorem-agent-infra/locations/us-west1/clusters/dispatch",
			"7d3a1f4e-0b52-4c11-9e2a-5f8c6b9d0e21", "infra-7b8844178ba4356fa37d2e5b6c0e0c50"},
		{"legion", "https://issuer.example", "uid-pod-1", "legion-2963f5fe749171364bfade462fbfc68f"},
	} {
		if got := Name(tc.project, tc.issuer, tc.uid); got != tc.want {
			t.Errorf("Name(%q, %q, %q) = %q, want %q", tc.project, tc.issuer, tc.uid, got, tc.want)
		}
	}
	if Name("legion", "https://a.example", "b") == Name("legion", "https://a.example\nb", "") {
		t.Error("the issuer and the uid run together in the name's hash, want them kept apart by the newline")
	}
}

func TestAPutCreatesTheRecordWithTheContractsLabelsAndDataAlone(t *testing.T) {
	t.Parallel()
	client := versioned(t)
	w := newTestWriter(t, client)
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		rec  Record
		data map[string]string
	}{
		{"an issue pod", Record{Issuer: testIssuer, UID: "uid-pod-1", Class: ClassHigh, Issue: "LEGION-208"},
			map[string]string{"issuer": testIssuer, "uid": "uid-pod-1", "class": "high", "issue": "LEGION-208"}},
		{"the controller", Record{Issuer: testIssuer, UID: "uid-pod-2", Class: ClassHigh},
			map[string]string{"issuer": testIssuer, "uid": "uid-pod-2", "class": "high"}},
		{"a normal issue pod", Record{Issuer: testIssuer, UID: "uid-pod-3", Class: ClassNormal, Issue: "LEGION-209"},
			map[string]string{"issuer": testIssuer, "uid": "uid-pod-3", "class": "normal", "issue": "LEGION-209"}},
	} {
		outcome, err := w.Put(ctx, tc.rec)
		if err != nil || outcome != Created {
			t.Fatalf("%s: Put = %s, %v; want created", tc.name, outcome, err)
		}
		cm, ok := readRecord(t, client, testNamespace, Name(testProject, testIssuer, tc.rec.UID))
		if !ok {
			t.Fatalf("%s: no record at its name", tc.name)
		}
		wantLabels := map[string]string{"model-gateway.theorem.dev/caller-record": "v1", "legion.dev/project": testProject}
		if !maps.Equal(cm.Labels, wantLabels) || !maps.Equal(cm.Data, tc.data) || len(cm.BinaryData) != 0 {
			t.Errorf("%s: record labels %v, data %v, binaryData %v; want labels %v and data %v alone", tc.name, cm.Labels, cm.Data, cm.BinaryData, wantLabels, tc.data)
		}
	}
	for _, bad := range []Record{
		{Issuer: "", UID: "u", Class: ClassHigh},
		{Issuer: testIssuer, UID: "", Class: ClassHigh},
		{Issuer: testIssuer, UID: "u", Class: "urgent"},
	} {
		if _, err := w.Put(ctx, bad); err == nil {
			t.Errorf("Put(%+v) passed, want it refused", bad)
		}
	}
}

func TestAPutUpdatesTheRecordAtTheResourceVersionItReadAndLeavesASameRecordAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	name := Name(testProject, testIssuer, "uid-pod-1")
	held := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace, Labels: map[string]string{
			"model-gateway.theorem.dev/caller-record": "v1", "legion.dev/project": testProject, "kept": "yes"}},
		Data:       map[string]string{"issuer": testIssuer, "uid": "uid-pod-1", "class": "normal", "issue": "LEGION-208", "stray": "x"},
		BinaryData: map[string][]byte{"blob": []byte("x")},
	}
	client := versioned(t, held)
	w := newTestWriter(t, client)
	before, _ := readRecord(t, client, testNamespace, name)
	rec := Record{Issuer: testIssuer, UID: "uid-pod-1", Class: ClassHigh, Issue: "LEGION-208"}
	if outcome, err := w.Put(ctx, rec); err != nil || outcome != Updated {
		t.Fatalf("Put = %s, %v; want updated", outcome, err)
	}
	updates := verbs(client, "update")
	if len(updates) != 1 {
		t.Fatalf("%d updates, want one", len(updates))
	}
	if sent := updates[0].(k8stesting.UpdateAction).GetObject().(*corev1.ConfigMap); sent.ResourceVersion != before.ResourceVersion {
		t.Errorf("the update carried resourceVersion %q, want the %q the writer read", sent.ResourceVersion, before.ResourceVersion)
	}
	after, _ := readRecord(t, client, testNamespace, name)
	if want := map[string]string{"issuer": testIssuer, "uid": "uid-pod-1", "class": "high", "issue": "LEGION-208"}; !maps.Equal(after.Data, want) || len(after.BinaryData) != 0 {
		t.Errorf("the updated record holds %v and binaryData %v, want %v alone", after.Data, after.BinaryData, want)
	}
	if after.Labels["kept"] != "yes" {
		t.Errorf("the update dropped a label the writer does not own: %v", after.Labels)
	}
	if outcome, err := w.Put(ctx, rec); err != nil || outcome != Unchanged {
		t.Fatalf("a second Put of the same record = %s, %v; want unchanged", outcome, err)
	}
	if n := len(verbs(client, "update")); n != 1 {
		t.Errorf("a Put of a record the cluster already holds sent %d updates in all, want still one", n)
	}
	rec.Issue = ""
	if outcome, err := w.Put(ctx, rec); err != nil || outcome != Updated {
		t.Fatalf("Put without the issue = %s, %v; want updated", outcome, err)
	}
	if after, _ := readRecord(t, client, testNamespace, name); after.Data["issue"] != "" || len(after.Data) != 3 {
		t.Errorf("a record without an issue holds %v, want no issue key", after.Data)
	}
}

func TestAPutThatAnotherWritersChangeOvertookReadsAgainAndWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	name := Name(testProject, testIssuer, "uid-pod-1")
	held := foreignRecord(name, testProject, testNamespace)
	held.Data = map[string]string{"issuer": testIssuer, "uid": "uid-pod-1", "class": "normal", "issue": "LEGION-208"}
	client := versioned(t, held)
	w := newTestWriter(t, client)
	var raced sync.Once
	client.PrependReactor("update", "configmaps", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		raced.Do(func() {
			current, _ := client.Tracker().Get(corev1.SchemeGroupVersion.WithResource("configmaps"), testNamespace, name)
			other := current.(*corev1.ConfigMap).DeepCopy()
			other.ResourceVersion = "999"
			other.Data["issue"] = "LEGION-209"
			if err := client.Tracker().Update(corev1.SchemeGroupVersion.WithResource("configmaps"), other, testNamespace); err != nil {
				t.Error(err)
			}
		})
		return false, nil, nil
	})
	rec := Record{Issuer: testIssuer, UID: "uid-pod-1", Class: ClassHigh, Issue: "LEGION-208"}
	if outcome, err := w.Put(ctx, rec); err != nil || outcome != Updated {
		t.Fatalf("Put = %s, %v; want updated after the conflict", outcome, err)
	}
	if gets, updates := len(verbs(client, "get")), len(verbs(client, "update")); gets != 2 || updates != 2 {
		t.Errorf("the Put read %d times and wrote %d times, want a read and a write, refused, then again", gets, updates)
	}
	if after, _ := readRecord(t, client, testNamespace, name); after.Data["issue"] != "LEGION-208" || after.Data["class"] != "high" {
		t.Errorf("the record holds %v after the retry, want the writer's own record", after.Data)
	}

	always := versioned(t, held)
	always.PrependReactor("update", "configmaps", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
		return true, nil, apierrors.NewConflict(configMaps, name, nil)
	})
	if _, err := newTestWriter(t, always).Put(ctx, rec); !apierrors.IsConflict(err) {
		t.Fatalf("a Put that every write conflicts = %v, want the conflict after its tries", err)
	}
	if n := len(verbs(always, "update")); n != putAttempts {
		t.Errorf("a Put that every write conflicts wrote %d times, want %d", n, putAttempts)
	}
}

func TestADeleteRemovesTheProjectsRecordAndNoOtherProjects(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	key := runtime.CallerKey{Issuer: testIssuer, UID: "uid-pod-1"}
	ours := foreignRecord(Name(testProject, key.Issuer, key.UID), testProject, testNamespace)
	labelledElsewhere := foreignRecord(Name(testProject, testIssuer, "uid-pod-2"), "other", testNamespace)
	theirs := foreignRecord(Name("other", testIssuer, "uid-pod-3"), "other", testNamespace)
	client := versioned(t, ours, labelledElsewhere, theirs)
	w := newTestWriter(t, client)
	if deleted, err := w.Delete(ctx, key); err != nil || !deleted {
		t.Fatalf("Delete = %t, %v; want the record deleted", deleted, err)
	}
	if _, ok := readRecord(t, client, testNamespace, ours.Name); ok {
		t.Fatal("the record still stands after its delete")
	}
	if pre := verbs(client, "delete")[0].(k8stesting.DeleteAction).GetDeleteOptions().Preconditions; pre == nil || pre.UID == nil || pre.ResourceVersion == nil {
		t.Errorf("the delete carried preconditions %+v, want the UID and resourceVersion it read", pre)
	}
	if deleted, err := w.Delete(ctx, key); err != nil || deleted {
		t.Fatalf("a Delete of a record that is gone = %t, %v; want nothing deleted and no error", deleted, err)
	}
	if _, err := w.DeleteNamed(ctx, labelledElsewhere.Name); err == nil {
		t.Error("a delete of a record named for the project but labelled for another passed, want it refused")
	}
	if _, err := w.DeleteNamed(ctx, theirs.Name); err == nil {
		t.Error("a delete of another project's record passed, want it refused")
	}
	if _, err := w.Put(ctx, Record{Issuer: testIssuer, UID: "uid-pod-2", Class: ClassHigh, Issue: "LEGION-1"}); err == nil {
		t.Error("a Put over a record labelled for another project passed, want it refused")
	}
	for _, name := range []string{labelledElsewhere.Name, theirs.Name} {
		if cm, ok := readRecord(t, client, testNamespace, name); !ok || cm.Data["issue"] != "OTHER-1" {
			t.Errorf("another project's record %s is %v after the refusals, want it as it stood", name, cm)
		}
	}
}

func TestAListReturnsTheProjectsRecordsAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	first := foreignRecord(Name(testProject, testIssuer, "uid-pod-1"), testProject, testNamespace)
	first.Data = map[string]string{"issuer": testIssuer, "uid": "uid-pod-1", "class": "high", "issue": "LEGION-1"}
	second := foreignRecord(Name(testProject, testIssuer, "uid-pod-2"), testProject, testNamespace)
	second.Data = map[string]string{"issuer": testIssuer, "uid": "uid-pod-2", "class": "normal", "issue": "LEGION-2"}
	theirs := foreignRecord(Name("other", testIssuer, "uid-pod-3"), "other", testNamespace)
	unlabelled := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: Name(testProject, testIssuer, "uid-pod-4"), Namespace: testNamespace,
		Labels: map[string]string{"legion.dev/project": testProject}}, Data: map[string]string{"issuer": testIssuer, "uid": "uid-pod-4", "class": "high"}}
	elsewhere := foreignRecord(Name(testProject, testIssuer, "uid-pod-5"), testProject, "default")
	client := versioned(t, first, second, theirs, unlabelled, elsewhere)
	listed, err := newTestWriter(t, client).List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := slices.Sorted(maps.Keys(listed)), []string{first.Name, second.Name}; !slices.Equal(got, want) {
		t.Fatalf("the list holds %v, want the project's two records %v", got, want)
	}
	if rec := (Record{Issuer: testIssuer, UID: "uid-pod-1", Class: ClassHigh, Issue: "LEGION-1"}); !listed[first.Name].Is(rec) {
		t.Errorf("the listed %s is %+v, want it to hold %+v", first.Name, listed[first.Name], rec)
	}
	if listed[second.Name].Is(Record{Issuer: testIssuer, UID: "uid-pod-2", Class: ClassHigh, Issue: "LEGION-2"}) {
		t.Errorf("the listed normal record reads as a high one")
	}
}
