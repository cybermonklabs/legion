package callerrecord

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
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
	// testNamespace is the contract's namespace, written here and not taken from the code.
	testNamespace = "model-gateway-callers"
	testProject   = "legion"
	// testIssuer is a synthetic issuer: no fixture names a real cluster.
	testIssuer = "https://issuer.example/clusters/test"
)

var (
	configMaps = schema.GroupResource{Resource: "configmaps"}
	namespaces = schema.GroupResource{Resource: "namespaces"}
)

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
	client.PrependReactor("create", "configmaps", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		stamp(action.(k8stesting.CreateAction).GetObject().(*corev1.ConfigMap))
		return false, nil, nil
	})
	client.PrependReactor("update", "configmaps", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		cm := action.(k8stesting.UpdateAction).GetObject().(*corev1.ConfigMap)
		if held, ok := stored(client, action.GetNamespace(), cm.Name); ok && held.ResourceVersion != cm.ResourceVersion {
			return true, nil, apierrors.NewConflict(configMaps, cm.Name, nil)
		}
		stamp(cm)
		return false, nil, nil
	})
	client.PrependReactor("delete", "configmaps", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		deleting := action.(k8stesting.DeleteAction)
		held, ok := stored(client, action.GetNamespace(), deleting.GetName())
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

// stored reads the fake's stored object without a client call, so it records no action.
func stored(client *kubefake.Clientset, namespace, name string) (*corev1.ConfigMap, bool) {
	obj, err := client.Tracker().Get(corev1.SchemeGroupVersion.WithResource("configmaps"), namespace, name)
	if err != nil {
		return nil, false
	}
	return obj.(*corev1.ConfigMap), true
}

// overtake stamps the stored record with another resourceVersion, as another writer's change does.
func overtake(t *testing.T, client *kubefake.Clientset, name string) {
	t.Helper()
	current, ok := stored(client, testNamespace, name)
	if !ok {
		t.Fatalf("no stored record %s to overtake", name)
	}
	other := current.DeepCopy()
	other.ResourceVersion = "999"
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

func refuse(client *kubefake.Clientset, verb string, err error) {
	client.PrependReactor(verb, "configmaps", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
		return true, nil, err
	})
}

func TestTheRecordsNameIsTheProjectAndTheHashOfItsIssuerAndUID(t *testing.T) {
	t.Parallel()
	// Each want is the project, a dash and the first 32 hex characters of
	// `printf '<issuer>\n<uid>' | sha256sum`, as the contract defines the name.
	for _, tc := range []struct{ project, issuer, uid, want string }{
		{"infra", "https://issuer.example/clusters/test", "7d3a1f4e-0b52-4c11-9e2a-5f8c6b9d0e21", "infra-075db6a3f85c7bc2422359ff56396e62"},
		{"legion", "https://issuer.example", "uid-pod-1", "legion-2963f5fe749171364bfade462fbfc68f"},
		{"legion", "https://issuer.example/clusters/other", "uid-pod-1", "legion-68a0f586b66b7314640812f5d4b32b88"},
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
			t.Fatalf("%s: no record at its name in %s", tc.name, testNamespace)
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
	if wantLabels := map[string]string{"model-gateway.theorem.dev/caller-record": "v1", "legion.dev/project": testProject}; !maps.Equal(after.Labels, wantLabels) {
		t.Errorf("the updated record carries the labels %v, want exactly %v", after.Labels, wantLabels)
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

// extras are the metadata the contract and the admission policy refuse on a record, each added to
// a record that is otherwise right.
var extras = []struct {
	name string
	add  func(*corev1.ConfigMap)
}{
	{"an extra label", func(cm *corev1.ConfigMap) { cm.Labels["team"] = "infra" }},
	{"an annotation", func(cm *corev1.ConfigMap) {
		cm.Annotations = map[string]string{"kubectl.kubernetes.io/last-applied-configuration": "{}"}
	}},
	{"a finalizer", func(cm *corev1.ConfigMap) { cm.Finalizers = []string{"example.com/hold"} }},
	{"an ownerReference", func(cm *corev1.ConfigMap) {
		cm.OwnerReferences = []metav1.OwnerReference{{APIVersion: "v1", Kind: "Pod", Name: "pod-1", UID: "uid-pod-1"}}
	}},
}

// contractShape is what is wrong with cm as a caller record of testProject that holds data, by the
// contract: exactly the two labels, exactly data, and no binaryData, annotations, finalizers or
// ownerReferences. It is empty for a right record.
func contractShape(cm *corev1.ConfigMap, data map[string]string) string {
	wantLabels := map[string]string{"model-gateway.theorem.dev/caller-record": "v1", "legion.dev/project": testProject}
	var wrong []string
	if !maps.Equal(cm.Labels, wantLabels) {
		wrong = append(wrong, fmt.Sprintf("the labels %v, want exactly %v", cm.Labels, wantLabels))
	}
	if !maps.Equal(cm.Data, data) {
		wrong = append(wrong, fmt.Sprintf("the data %v, want exactly %v", cm.Data, data))
	}
	if len(cm.BinaryData) > 0 {
		wrong = append(wrong, fmt.Sprintf("the binaryData %v", cm.BinaryData))
	}
	if len(cm.Annotations) > 0 {
		wrong = append(wrong, fmt.Sprintf("the annotations %v", cm.Annotations))
	}
	if len(cm.Finalizers) > 0 {
		wrong = append(wrong, fmt.Sprintf("the finalizers %v", cm.Finalizers))
	}
	if len(cm.OwnerReferences) > 0 {
		wrong = append(wrong, fmt.Sprintf("the ownerReferences %v", cm.OwnerReferences))
	}
	return strings.Join(wrong, "; ")
}

func TestAWriteLeavesTheRecordWithTheTwoLabelsAndNoOtherMetadata(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rec := Record{Issuer: testIssuer, UID: "uid-pod-1", Class: ClassHigh, Issue: "LEGION-208"}
	name := Name(testProject, testIssuer, rec.UID)
	want := map[string]string{"issuer": testIssuer, "uid": rec.UID, "class": "high", "issue": "LEGION-208"}
	ways := []struct {
		name string
		put  func(*Writer) (Outcome, error)
	}{
		{"Put", func(w *Writer) (Outcome, error) { return w.Put(ctx, rec) }},
		// As a pass writes: from the list, and not at all when the listed record is rec's.
		{"PutOver", func(w *Writer) (Outcome, error) {
			listed, err := w.List(ctx)
			if err != nil {
				return 0, err
			}
			held, ok := listed[name]
			if !ok {
				return 0, fmt.Errorf("the list holds no %s", name)
			}
			if held.Is(rec) {
				return Unchanged, nil
			}
			return w.PutOver(ctx, rec, &held)
		}},
	}
	for _, extra := range extras {
		// With the class right, the extra alone makes the record wrong. With the class wrong, the
		// record is written in any case, and the write must not carry the extra over.
		for _, class := range []string{"high", "normal"} {
			for _, way := range ways {
				held := heldRecord(rec.UID, class, rec.Issue)
				extra.add(held)
				client := versioned(t, held)
				outcome, err := way.put(newTestWriter(t, client))
				if err != nil || outcome != Updated {
					t.Errorf("%s over a record of class %s with %s = %s, %v; want it updated", way.name, class, extra.name, outcome, err)
					continue
				}
				cm, _ := stored(client, testNamespace, name)
				if wrong := contractShape(cm, want); wrong != "" {
					t.Errorf("%s over a record of class %s with %s left %s", way.name, class, extra.name, wrong)
				}
			}
		}
	}
}

func TestTheRecordCheckFailsOnAnyMetadataBeyondTheContract(t *testing.T) {
	t.Parallel()
	// The control for contractShape: it passes a right record, and fails each extra.
	data := recordData("uid-pod-1", "high", "LEGION-208")
	if wrong := contractShape(heldRecord("uid-pod-1", "high", "LEGION-208"), data); wrong != "" {
		t.Fatalf("a right record fails the check: %s", wrong)
	}
	for _, extra := range extras {
		cm := heldRecord("uid-pod-1", "high", "LEGION-208")
		extra.add(cm)
		if contractShape(cm, data) == "" {
			t.Errorf("a record with %s passes the check, want it to fail", extra.name)
		}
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
		raced.Do(func() { overtake(t, client, name) })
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
	refuse(always, "update", apierrors.NewConflict(configMaps, name, nil))
	if _, err := newTestWriter(t, always).Put(ctx, rec); !apierrors.IsConflict(err) {
		t.Fatalf("a Put that every write conflicts = %v, want the conflict after its tries", err)
	}
	if n := len(verbs(always, "update")); n != putAttempts {
		t.Errorf("a Put that every write conflicts wrote %d times, want %d", n, putAttempts)
	}
}

func TestAPutOverTheListWritesWithNoReadAndReadsOnlyAfterAConflict(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	name := Name(testProject, testIssuer, "uid-pod-1")
	held := foreignRecord(name, testProject, testNamespace)
	held.Data = map[string]string{"issuer": testIssuer, "uid": "uid-pod-1", "class": "normal", "issue": "LEGION-208"}
	client := versioned(t, held)
	w := newTestWriter(t, client)
	listed, err := w.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	atList, _ := stored(client, testNamespace, name)
	listedHeld, ok := listed[name]
	if !ok {
		t.Fatalf("the list holds %v, want %s", slices.Sorted(maps.Keys(listed)), name)
	}

	client.ClearActions()
	high := Record{Issuer: testIssuer, UID: "uid-pod-1", Class: ClassHigh, Issue: "LEGION-208"}
	if outcome, err := w.PutOver(ctx, high, &listedHeld); err != nil || outcome != Updated {
		t.Fatalf("PutOver of the listed record = %s, %v; want updated", outcome, err)
	}
	if gets := len(verbs(client, "get")); gets != 0 {
		t.Errorf("PutOver of a listed record read it %d times first, want no read", gets)
	}
	if updates := verbs(client, "update"); len(updates) != 1 || updates[0].(k8stesting.UpdateAction).GetObject().(*corev1.ConfigMap).ResourceVersion != atList.ResourceVersion {
		t.Errorf("PutOver sent updates %v, want one at the listed resourceVersion %s", updates, atList.ResourceVersion)
	}

	client.ClearActions()
	fresh := Record{Issuer: testIssuer, UID: "uid-pod-2", Class: ClassNormal, Issue: "LEGION-209"}
	if outcome, err := w.PutOver(ctx, fresh, nil); err != nil || outcome != Created {
		t.Fatalf("PutOver of a record the list did not find = %s, %v; want created", outcome, err)
	}
	if gets, creates := len(verbs(client, "get")), len(verbs(client, "create")); gets != 0 || creates != 1 {
		t.Errorf("PutOver of a record the list did not find read %d times and created %d times, want a create alone", gets, creates)
	}

	// The listed resourceVersion is now stale: the update above moved it.
	client.ClearActions()
	moved := high
	moved.Issue = "LEGION-210"
	if outcome, err := w.PutOver(ctx, moved, &listedHeld); err != nil || outcome != Updated {
		t.Fatalf("PutOver at a stale resourceVersion = %s, %v; want updated after a read", outcome, err)
	}
	if gets, updates := len(verbs(client, "get")), len(verbs(client, "update")); gets != 1 || updates != 2 {
		t.Errorf("PutOver at a stale resourceVersion read %d times and updated %d times, want the refused update, a read and an update", gets, updates)
	}

	// The record the list did not find was made after the list.
	client.ClearActions()
	fresh.Class = ClassHigh
	if outcome, err := w.PutOver(ctx, fresh, nil); err != nil || outcome != Updated {
		t.Fatalf("PutOver of a record made after the list = %s, %v; want updated after a read", outcome, err)
	}
	if gets, creates, updates := len(verbs(client, "get")), len(verbs(client, "create")), len(verbs(client, "update")); gets != 1 || creates != 1 || updates != 1 {
		t.Errorf("PutOver of a record made after the list read %d, created %d and updated %d times, want the refused create, a read and an update", gets, creates, updates)
	}
	for uid, want := range map[string]map[string]string{
		"uid-pod-1": {"issuer": testIssuer, "uid": "uid-pod-1", "class": "high", "issue": "LEGION-210"},
		"uid-pod-2": {"issuer": testIssuer, "uid": "uid-pod-2", "class": "high", "issue": "LEGION-209"},
	} {
		if cm, ok := stored(client, testNamespace, Name(testProject, testIssuer, uid)); !ok || !maps.Equal(cm.Data, want) {
			t.Errorf("the record of %s is %v, want %v", uid, cm, want)
		}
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

func TestADeleteThatAConflictRefusesReadsAgainAndDeletes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	name := Name(testProject, testIssuer, "uid-pod-1")

	// Another writer changes the record between the delete's read and its delete.
	client := versioned(t, foreignRecord(name, testProject, testNamespace))
	var raced sync.Once
	client.PrependReactor("delete", "configmaps", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
		raced.Do(func() { overtake(t, client, name) })
		return false, nil, nil
	})
	if deleted, err := newTestWriter(t, client).DeleteNamed(ctx, name); err != nil || !deleted {
		t.Fatalf("DeleteNamed after a conflict = %t, %v; want the record deleted", deleted, err)
	}
	if gets, deletes := len(verbs(client, "get")), len(verbs(client, "delete")); gets != 2 || deletes != 2 {
		t.Errorf("DeleteNamed read %d times and deleted %d times, want a read and a delete, refused, then again", gets, deletes)
	}
	if _, ok := stored(client, testNamespace, name); ok {
		t.Error("the record stands after the delete's retry, want it deleted")
	}

	// Another writer changes the record after the list.
	listedClient := versioned(t, foreignRecord(name, testProject, testNamespace))
	w := newTestWriter(t, listedClient)
	listed, err := w.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	atList, _ := stored(listedClient, testNamespace, name)
	overtake(t, listedClient, name)
	listedClient.ClearActions()
	if deleted, err := w.DeleteListed(ctx, listed[name]); err != nil || !deleted {
		t.Fatalf("DeleteListed of a record that changed after the list = %t, %v; want it deleted", deleted, err)
	}
	deletes := verbs(listedClient, "delete")
	if gets := len(verbs(listedClient, "get")); gets != 1 || len(deletes) != 2 {
		t.Fatalf("DeleteListed read %d times and deleted %d times, want the refused delete, a read and a delete", gets, len(deletes))
	}
	if pre := deletes[0].(k8stesting.DeleteAction).GetDeleteOptions().Preconditions; pre == nil || pre.ResourceVersion == nil || *pre.ResourceVersion != atList.ResourceVersion ||
		pre.UID == nil || *pre.UID != atList.UID {
		t.Errorf("the first delete carried preconditions %+v, want the listed UID %s and resourceVersion %s", pre, atList.UID, atList.ResourceVersion)
	}
	if _, ok := stored(listedClient, testNamespace, name); ok {
		t.Error("the record stands after DeleteListed, want it deleted")
	}

	always := versioned(t, foreignRecord(name, testProject, testNamespace))
	refuse(always, "delete", apierrors.NewConflict(configMaps, name, nil))
	if _, err := newTestWriter(t, always).DeleteNamed(ctx, name); !apierrors.IsConflict(err) {
		t.Fatalf("a delete that every try conflicts = %v, want the conflict after its tries", err)
	}
	if n := len(verbs(always, "delete")); n != putAttempts {
		t.Errorf("a delete that every try conflicts tried %d times, want %d", n, putAttempts)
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

func TestASweepDeletesEveryRecordOfTheProjectAtItsListedVersionAndNoOther(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// The record of a pod whose issue was P0 when the daemon last wrote it, and is P2 now.
	demoted := foreignRecord(Name(testProject, testIssuer, "uid-pod-1"), testProject, testNamespace)
	demoted.Data = map[string]string{"issuer": testIssuer, "uid": "uid-pod-1", "class": "high", "issue": "LEGION-1"}
	normal := foreignRecord(Name(testProject, testIssuer, "uid-pod-2"), testProject, testNamespace)
	normal.Data = map[string]string{"issuer": testIssuer, "uid": "uid-pod-2", "class": "normal", "issue": "LEGION-2"}
	odd := foreignRecord(testProject+"-not-a-canonical-name", testProject, testNamespace)
	theirs := foreignRecord(Name("other", testIssuer, "uid-pod-3"), "other", testNamespace)
	unlabelled := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: Name(testProject, testIssuer, "uid-pod-4"), Namespace: testNamespace,
		Labels: map[string]string{"legion.dev/project": testProject}}, Data: map[string]string{"issuer": testIssuer, "uid": "uid-pod-4", "class": "high"}}
	elsewhere := foreignRecord(Name(testProject, testIssuer, "uid-pod-5"), testProject, "default")
	client := versioned(t, demoted, normal, odd, theirs, unlabelled, elsewhere)
	atList := map[string]*corev1.ConfigMap{}
	for _, name := range []string{demoted.Name, normal.Name, odd.Name} {
		atList[name], _ = stored(client, testNamespace, name)
	}
	w := newTestWriter(t, client)
	deleted, err := w.Sweep(ctx)
	if err != nil || deleted != len(atList) {
		t.Fatalf("Sweep = %d, %v; want the project's %d records deleted", deleted, err, len(atList))
	}
	if gets := len(verbs(client, "get")); gets != 0 {
		t.Errorf("the sweep read %d records before it deleted them, want it to delete from its list", gets)
	}
	deletes := verbs(client, "delete")
	var deletedNames []string
	for _, action := range deletes {
		deleting := action.(k8stesting.DeleteAction)
		deletedNames = append(deletedNames, deleting.GetName())
		listedAt, ok := atList[deleting.GetName()]
		pre := deleting.GetDeleteOptions().Preconditions
		if !ok || pre == nil || pre.UID == nil || *pre.UID != listedAt.UID || pre.ResourceVersion == nil || *pre.ResourceVersion != listedAt.ResourceVersion {
			t.Errorf("the sweep deleted %s with preconditions %+v, want one of the project's records at its listed UID and resourceVersion", deleting.GetName(), pre)
		}
	}
	if want := slices.Sorted(maps.Keys(atList)); !slices.Equal(slices.Sorted(slices.Values(deletedNames)), want) {
		t.Errorf("the sweep deleted %v, want each of %v once", deletedNames, want)
	}
	all, err := client.CoreV1().ConfigMaps(testNamespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, cm := range all.Items {
		left = append(left, cm.Name)
		if cm.Data["uid"] == "uid-pod-1" {
			t.Errorf("a record of the demoted pod's UID stands after the sweep: %s %v", cm.Name, cm.Data)
		}
	}
	if want := []string{theirs.Name, unlabelled.Name}; !slices.Equal(slices.Sorted(slices.Values(left)), slices.Sorted(slices.Values(want))) {
		t.Errorf("after the sweep %s holds %v, want another project's record and the unlabelled one alone, %v", testNamespace, left, want)
	}
	if _, ok := stored(client, "default", elsewhere.Name); !ok {
		t.Error("the sweep deleted a record outside its namespace")
	}
	if deleted, err := w.Sweep(ctx); err != nil || deleted != 0 {
		t.Errorf("a second sweep = %d, %v; want nothing to delete", deleted, err)
	}

	refused := versioned(t, demoted)
	refuse(refused, "list", apierrors.NewForbidden(configMaps, "", errors.New("no grant")))
	if deleted, err := newTestWriter(t, refused).Sweep(ctx); deleted != 0 || !NotDeployed(err) {
		t.Errorf("a sweep whose list is refused = %d, %v; want nothing deleted and an error that shows the records are not deployed", deleted, err)
	}

	stops := versioned(t, demoted, normal)
	refuse(stops, "delete", apierrors.NewForbidden(configMaps, demoted.Name, errors.New("no delete grant")))
	if _, err := newTestWriter(t, stops).Sweep(ctx); !NotDeployed(err) {
		t.Errorf("a sweep whose deletes are refused = %v, want an error that shows the records are not deployed", err)
	}
	if n := len(verbs(stops, "delete")); n != 1 {
		t.Errorf("a sweep whose deletes are refused tried %d deletes, want it to stop at the first", n)
	}
}

func TestNotDeployedIsAForbiddenOrACreateInAMissingNamespace(t *testing.T) {
	t.Parallel()
	forbidden := apierrors.NewForbidden(configMaps, "", errors.New("no RoleBinding for the project"))
	missing := apierrors.NewNotFound(namespaces, testNamespace)
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"a 403", forbidden, true},
		{"a wrapped 403", fmt.Errorf("caller records: list: %w", forbidden), true},
		{"a missing namespace", missing, true},
		{"a wrapped missing namespace", fmt.Errorf("caller records: create: %w", missing), true},
		{"a missing record", apierrors.NewNotFound(configMaps, "legion-x"), false},
		{"an admission refusal", apierrors.NewInvalid(schema.GroupKind{Kind: "ConfigMap"}, "legion-x", nil), false},
		{"a busy server", apierrors.NewServiceUnavailable("busy"), false},
		{"a conflict", apierrors.NewConflict(configMaps, "legion-x", nil), false},
		{"a plain error", errors.New("forbidden namespaces"), false},
		{"no error", nil, false},
	} {
		if got := NotDeployed(tc.err); got != tc.want {
			t.Errorf("NotDeployed(%s: %v) = %t, want %t", tc.name, tc.err, got, tc.want)
		}
	}

	ctx := context.Background()
	rec := Record{Issuer: testIssuer, UID: "uid-pod-1", Class: ClassHigh, Issue: "LEGION-1"}
	detailless := &apierrors.StatusError{ErrStatus: metav1.Status{Status: metav1.StatusFailure, Code: 404, Reason: metav1.StatusReasonNotFound, Message: "not found"}}
	for _, tc := range []struct {
		name string
		verb string
		err  error
		op   func(*Writer) error
		want bool
	}{
		{"a create in a missing namespace", "create", missing, func(w *Writer) error { _, err := w.Put(ctx, rec); return err }, true},
		{"a create refused with a NotFound that names no kind", "create", detailless, func(w *Writer) error { _, err := w.Put(ctx, rec); return err }, true},
		{"a create of the list's absent record in a missing namespace", "create", missing, func(w *Writer) error { _, err := w.PutOver(ctx, rec, nil); return err }, true},
		{"a refused list", "list", forbidden, func(w *Writer) error { _, err := w.List(ctx); return err }, true},
		{"a refused read", "get", forbidden, func(w *Writer) error { _, err := w.Put(ctx, rec); return err }, true},
		{"a delete whose read is refused", "get", forbidden, func(w *Writer) error { _, err := w.Delete(ctx, rec.Key()); return err }, true},
		{"a create the admission policy refuses", "create", apierrors.NewInvalid(schema.GroupKind{Kind: "ConfigMap"}, "legion-x", nil),
			func(w *Writer) error { _, err := w.Put(ctx, rec); return err }, false},
	} {
		client := versioned(t)
		refuse(client, tc.verb, tc.err)
		err := tc.op(newTestWriter(t, client))
		if err == nil {
			t.Errorf("%s passed, want it refused", tc.name)
			continue
		}
		if got := NotDeployed(err); got != tc.want {
			t.Errorf("NotDeployed(%s: %v) = %t, want %t", tc.name, err, got, tc.want)
		}
	}
}
