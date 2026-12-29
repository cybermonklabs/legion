package codegraphbases

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
)

func TestRunReceiptsAreCreateOnlyAndSeparateByPodUID(t *testing.T) {
	fake, store := newObjectTestStore(t)
	const (
		job       = "cgb-update-7f3a9c"
		firstPod  = "660f80d4-3795-42da-8831-93813afc462f"
		secondPod = "768632b9-580e-41c5-81cc-5ed2764d33ee"
	)
	result := func(pod, generation, reason string) RunResult {
		t.Helper()
		var receipt RunResult
		data := `{"repositoryId":123456789,"job":"` + job + `","attempt":1,"cluster":"worker","kubernetesServiceAccount":"builds/acceptance","googleAccount":"builder@example.invalid","podUID":"` + pod + `","generation":"` + generation + `","outcome":"preempted","reason":"` + reason + `"}`
		if err := json.Unmarshal([]byte(data), &receipt); err != nil {
			t.Fatal(err)
		}
		return receipt
	}
	write := func(r RunResult) error {
		return store.WriteRunResult(t.Context(), objectTestBucket, objectTestRepo, objectTestEngineHash, r)
	}
	for _, receipt := range []RunResult{result(firstPod, objectTestGeneration, "first"), result(secondPod, objectTestOtherGeneration, "second")} {
		if err := write(receipt); err != nil {
			t.Fatal(err)
		}
	}
	if err := write(result(firstPod, objectTestGeneration, "late duplicate")); !storePreconditionFailed(err) {
		t.Errorf("duplicate result = %v, want create-only precondition failure", err)
	}
	prefix := "runs/v1/github.com/example/widget/repositories/123456789/" + objectTestEngineHash + "/" + job + "/"
	want := []storageTestRequest{{"upload", prefix + firstPod + ".json", "0"}, {"upload", prefix + secondPod + ".json", "0"}, {"upload", prefix + firstPod + ".json", "0"}}
	if got := fake.history(); !slices.Equal(got, want) {
		t.Fatalf("Cloud Storage requests = %v, want %v", got, want)
	}
	for pod, reason := range map[string]string{firstPod: "first", secondPod: "second"} {
		name := prefix + pod + ".json"
		body := fake.objects[name][fake.live[name]]
		if !strings.Contains(string(body), `"reason":"`+reason+`"`) {
			t.Errorf("receipt for %s = %s, want reason %q", pod, body, reason)
		}
	}
}

const listReceiptRun = "2bd1f467-0f52-4bfb-8368-443829cd10d5"
const listReceiptJob = "cgb-list-7f3a9c"
const listReceiptPrefix = "runs/v1/list/2bd1f467-0f52-4bfb-8368-443829cd10d5/cgb-list-7f3a9c/"
const listReceiptKey = listReceiptPrefix + "660f80d4-3795-42da-8831-93813afc462f.json"

func TestListReceiptAfterRemovingLastSource(t *testing.T) {
	fake, store := newObjectTestStore(t)
	ctx := t.Context()
	fake.putJSON(SourcesObjectName, Sources{
		Revision: 7,
		Sources:  []Source{{RepositoryID: objectTestRepositoryID, Repo: objectTestRepo, DefaultBranch: "main"}},
	})
	current, _, err := store.ReadSources(ctx, objectTestBucket)
	if err != nil || current.Revision != 7 || len(current.Sources) != 1 {
		t.Fatalf("final-row fixture = %+v, %v", current, err)
	}
	published, err := store.PublishSources(ctx, objectTestBucket, Sources{Revision: 8, Sources: []Source{}})
	if err != nil || !published {
		t.Fatalf("publish empty list = %t, %v", published, err)
	}
	got, _, err := store.ReadSources(ctx, objectTestBucket)
	if err != nil || got.Revision != 8 || got.Sources == nil || len(got.Sources) != 0 {
		t.Fatalf("replacement list = %+v, %v", got, err)
	}
	result := RunResult{
		Job: listReceiptJob, Attempt: 2, PodUID: objectTestPodUID,
		Cluster: "worker", KubernetesServiceAccount: "builds/acceptance", GoogleAccount: "builder@example.invalid",
		Buckets: map[string]BucketResult{"us-west1": {Result: "ok"}, "us-central1": {Result: "skipped"}},
	}
	if err := store.WriteListRunResult(ctx, objectTestBucket, listReceiptRun, got.Revision, result); err != nil {
		t.Fatal(err)
	}
	result.Reason = "late duplicate"
	if err := store.WriteListRunResult(ctx, objectTestBucket, listReceiptRun, got.Revision, result); !storePreconditionFailed(err) {
		t.Fatalf("duplicate list receipt = %v, want create-only precondition failure", err)
	}
	var receiptWrites []storageTestRequest
	for _, request := range fake.history() {
		if request.kind == "upload" && request.name != SourcesObjectName {
			receiptWrites = append(receiptWrites, request)
		}
	}
	create := storageTestRequest{"upload", listReceiptKey, "0"}
	if want := []storageTestRequest{create, create}; !slices.Equal(receiptWrites, want) {
		t.Fatalf("receipt writes = %v, want %v", receiptWrites, want)
	}
	var want bytes.Buffer
	if err := json.Compact(&want, readObjectGolden(t, "list-run-result")); err != nil {
		t.Fatal(err)
	}
	if body := fake.objects[listReceiptKey][fake.live[listReceiptKey]]; !bytes.Equal(body, want.Bytes()) {
		t.Fatalf("receipt body = %s, want %s", body, want.Bytes())
	}
}

func TestListReceiptKeysAndInvalidBindings(t *testing.T) {
	fake, store := newObjectTestStore(t)
	if prefix, err := ListRunResultsPrefix(listReceiptRun, listReceiptJob); err != nil || prefix != listReceiptPrefix {
		t.Fatalf("list receipt prefix = %q, %v", prefix, err)
	}
	if key, err := ListRunResultObjectName(listReceiptRun, listReceiptJob, objectTestPodUID); err != nil || key != listReceiptKey {
		t.Fatalf("list receipt key = %q, %v", key, err)
	}
	const wantPhase = listReceiptPrefix + "660f80d4-3795-42da-8831-93813afc462f.phase-4.json"
	if key, err := ListPhaseReceiptObjectName(listReceiptRun, listReceiptJob, objectTestPodUID, 4); err != nil || key != wantPhase {
		t.Fatalf("list phase key = %q, %v", key, err)
	}
	if _, err := ListPhaseReceiptObjectName(listReceiptRun, listReceiptJob, objectTestPodUID, 0); err == nil {
		t.Error("phase constructor accepted sequence zero")
	}
	for _, invalid := range []struct {
		run, job, pod string
	}{
		{"github.com/example/widget", listReceiptJob, objectTestPodUID},
		{strings.Repeat("0", 64), listReceiptJob, objectTestPodUID},
		{listReceiptRun, "../" + listReceiptJob, objectTestPodUID},
		{listReceiptRun, listReceiptJob, "../" + objectTestPodUID},
	} {
		if key, err := ListRunResultObjectName(invalid.run, invalid.job, invalid.pod); err == nil {
			t.Errorf("list receipt accepted invalid key %q", key)
		}
	}
	valid := RunResult{Job: listReceiptJob, Attempt: 2, PodUID: objectTestPodUID}
	bound := valid
	bound.RepositoryID = objectTestRepositoryID
	if err := store.WriteListRunResult(t.Context(), objectTestBucket, listReceiptRun, 8, bound); err == nil {
		t.Error("list writer accepted a repository binding")
	}
	if err := store.WriteListRunResult(t.Context(), objectTestBucket, listReceiptRun, -1, valid); err == nil {
		t.Error("list writer accepted a negative revision")
	}
	if history := fake.history(); len(history) != 0 {
		t.Fatalf("invalid list receipt reached Cloud Storage: %v", history)
	}
}

func TestTerminalReceiptReadsPinListedVersion(t *testing.T) {
	fake, store := newObjectTestStore(t)
	ctx := t.Context()
	const job = "cgb-update-7f3a9c"
	repoKey := "runs/v1/github.com/example/widget/repositories/123456789/" + objectTestEngineHash + "/" + job + "/" + objectTestPodUID + ".json"
	receipt := RunResult{
		RepositoryID: objectTestRepositoryID, Job: job, PodUID: objectTestPodUID,
		Attempt: 2, Generation: objectTestGeneration, Reason: "listed",
	}
	version := fake.putJSON(repoKey, receipt)
	receipt.Reason = "replacement"
	fake.putJSON(repoKey, receipt)
	got, err := store.ReadRunResultVersion(ctx, objectTestBucket, objectTestRepo, objectTestRepositoryID, objectTestEngineHash, job, objectTestPodUID, version)
	if err != nil || got.Reason != "listed" {
		t.Errorf("versioned repository receipt = %+v, %v, want listed", got, err)
	}
	listed := readObjectGolden(t, "list-run-result")
	version = fake.put(listReceiptKey, listed)
	latest := fake.put(listReceiptKey, bytes.Replace(listed, []byte(`"reason": ""`), []byte(`"reason": "replacement"`), 1))
	list, err := store.ReadListRunResult(ctx, objectTestBucket, listReceiptRun, listReceiptJob, objectTestPodUID, version)
	if err != nil || list.ListRevision != 8 || list.Reason != "" {
		t.Fatalf("versioned list receipt = %+v, %v, want listed revision 8", list, err)
	}
	invalid := [][]byte{
		bytes.Replace(listed, []byte(`"listRevision": 8,`), nil, 1),
		bytes.Replace(listed, []byte(listReceiptRun), []byte(objectTestGeneration), 1),
		bytes.Replace(listed, []byte(`"listRevision": 8,`), []byte(`"listRevision": 8, "repositoryId": 123456789,`), 1),
	}
	for _, body := range invalid {
		if bytes.Equal(body, listed) {
			t.Fatal("invalid receipt fixture did not change")
		}
		bad := fake.put(listReceiptKey, body)
		if _, err = store.ReadListRunResult(ctx, objectTestBucket, listReceiptRun, listReceiptJob, objectTestPodUID, bad); err == nil {
			t.Errorf("read accepted an invalid list receipt: %s", body)
		}
	}
	fake.mu.Lock()
	fake.mediaGeneration[listReceiptKey] = latest
	fake.mu.Unlock()
	if _, err = store.ReadListRunResult(ctx, objectTestBucket, listReceiptRun, listReceiptJob, objectTestPodUID, version); err == nil {
		t.Fatal("reader accepted a response reporting a different object generation")
	}
}

func TestListReceiptSchema(t *testing.T) {
	const name = "list-run-result.schema.json"
	schemaFile, err := os.Open("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	defer schemaFile.Close()
	document, err := jsonschema.UnmarshalJSON(schemaFile)
	if err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	compiler.AssertFormat()
	if err := compiler.AddResource(name, document); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile(name)
	if err != nil {
		t.Fatal(err)
	}
	var golden map[string]any
	if err := json.Unmarshal(readObjectGolden(t, "list-run-result"), &golden); err != nil {
		t.Fatal(err)
	}
	revision := golden["listRevision"]
	delete(golden, "listRevision")
	if err := schema.Validate(golden); err == nil {
		t.Error("schema accepted a missing list revision")
	}
	golden["listRevision"] = revision
	for _, binding := range []string{"repo", "repositoryId", "engineHash", "generation", "parent"} {
		golden[binding] = "synthetic"
		if err := schema.Validate(golden); err == nil {
			t.Errorf("schema accepted %s in a tenant-wide receipt", binding)
		}
		delete(golden, binding)
	}
	if err := schema.Validate(golden); err != nil {
		t.Errorf("schema rejected the list receipt after the last source left: %v", err)
	}
}
