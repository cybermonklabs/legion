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

func TestRepositoryRunKeysReserveTenantNamespaces(t *testing.T) {
	fake, store := newObjectTestStore(t)
	ctx := t.Context()
	const job = "cgb-update-7f3a9c"
	receipt := RunResult{
		RepositoryID: objectTestRepositoryID, Job: job, PodUID: objectTestPodUID,
		Attempt: 2, Generation: objectTestGeneration, Reason: "listed",
	}
	for _, host := range []string{"list", "grant-probe", "LiSt", "GRANT-PROBE", "github.com"} {
		t.Run(host, func(t *testing.T) {
			repo := host + "/example/widget"
			prefix := "runs/v1/" + host + "/example/widget/repositories/123456789/"
			name := prefix + objectTestEngineHash + "/" + job + "/" + objectTestPodUID + ".json"
			version := fake.putJSON(name, receipt)
			before := len(fake.history())
			gotPrefix, prefixErr := RepositoryObjectPrefix("runs", repo, objectTestRepositoryID)
			gotName, keyErr := RunResultObjectName(repo, objectTestRepositoryID, objectTestEngineHash, job, objectTestPodUID)
			latest, latestErr := store.ReadRunResult(ctx, objectTestBucket, repo, objectTestRepositoryID, objectTestEngineHash, job, objectTestPodUID)
			listed, listedErr := store.ReadRunResultVersion(ctx, objectTestBucket, repo, objectTestRepositoryID, objectTestEngineHash, job, objectTestPodUID, version)
			sourceErr := validateSources(Sources{Revision: 2, Sources: []Source{
				{RepositoryID: objectTestRepositoryID, Repo: repo, DefaultBranch: "main"},
			}})
			if host == "github.com" {
				if !ValidRepo(repo) || sourceErr != nil {
					t.Errorf("ordinary repository %q failed validation: %v", repo, sourceErr)
				}
				if gotPrefix != prefix || prefixErr != nil || gotName != name || keyErr != nil {
					t.Errorf("normal run prefix and key = %q %v, %q %v", gotPrefix, prefixErr, gotName, keyErr)
				}
				if latestErr != nil || listedErr != nil || latest.Reason != receipt.Reason || listed.Reason != receipt.Reason {
					t.Errorf("normal receipt reads = %+v %v, %+v %v", latest, latestErr, listed, listedErr)
				}
				if requests := fake.history()[before:]; len(requests) != 2 {
					t.Errorf("normal reads made %d requests, want 2", len(requests))
				}
				return
			}
			if ValidRepo(repo) {
				t.Errorf("repository validator accepted reserved host %q", host)
			}
			want := `reserved repository host "` + strings.ToLower(host) + `"`
			for name, err := range map[string]error{
				"source": sourceErr, "prefix": prefixErr, "key": keyErr, "latest read": latestErr, "listed read": listedErr,
			} {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("%s accepted reserved host or omitted its name: %v, want %s", name, err, want)
				}
			}
			if requests := fake.history()[before:]; len(requests) > 0 {
				t.Errorf("reserved host caused Cloud Storage requests: %v", requests)
			}
			if _, err := IndexObjectName(repo, objectTestRepositoryID, objectTestEngineHash); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("index constructor error = %v, want %s", err, want)
			}
		})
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
	for _, tc := range []struct {
		name   string
		change func(*RunResult)
	}{
		{"repository ID", func(r *RunResult) { r.RepositoryID = objectTestRepositoryID }},
		{"generation", func(r *RunResult) { r.Generation = objectTestGeneration }},
		{"parent", func(r *RunResult) { r.Parent = &RunParent{Generation: objectTestGeneration, Bucket: objectTestBucket} }},
		{"zero attempt", func(r *RunResult) { r.Attempt = 0 }},
		{"negative bytes", func(r *RunResult) { r.Bytes = -1 }},
		{"bucket entry", func(r *RunResult) {
			r.Buckets = map[string]BucketResult{"west": {Result: "ok", Entry: objectTestGeneration}}
		}},
		{"unknown bucket result", func(r *RunResult) {
			r.Buckets = map[string]BucketResult{"west": {Result: "unexpected"}}
		}},
	} {
		result := valid
		tc.change(&result)
		if err := store.WriteListRunResult(t.Context(), objectTestBucket, listReceiptRun, 8, result); err == nil {
			t.Errorf("list writer accepted %s", tc.name)
		}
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
	withPhase := bytes.Replace(listed, []byte(`"phases": []`), []byte(`"phases": [{"step":"publish","start":"2027-01-05T10:00:03Z","end":"2027-01-05T10:00:41Z"}]`), 1)
	phaseVersion := fake.put(listReceiptKey, withPhase)
	withPhaseResult, err := store.ReadListRunResult(ctx, objectTestBucket, listReceiptRun, listReceiptJob, objectTestPodUID, phaseVersion)
	if err != nil || len(withPhaseResult.Phases) != 1 || withPhaseResult.Phases[0].Step != "publish" {
		t.Fatalf("versioned receipt with a complete phase = %+v, %v", withPhaseResult, err)
	}
	invalid := [][]byte{
		bytes.Replace(listed, []byte(`"listRevision": 8,`), nil, 1),
		bytes.Replace(listed, []byte(listReceiptRun), []byte(objectTestGeneration), 1),
		bytes.Replace(listed, []byte(`"listRevision": 8,`), []byte(`"listRevision": 8, "repositoryId": 123456789,`), 1),
		bytes.Replace(listed, []byte(`"listRevision": 8,`), []byte(`"listRevision": 8, "ListRevision": 9,`), 1),
		bytes.Replace(listed, []byte(`"listRevision": 8,`), []byte(`"listRevision": 8, "listRevision": 9,`), 1),
		bytes.Replace(listed, []byte(`"phases": []`), []byte(`"phases": [{}]`), 1),
		bytes.Replace(withPhase, []byte(`"step":"publish",`), nil, 1),
		bytes.Replace(withPhase, []byte(`"start":"2027-01-05T10:00:03Z",`), nil, 1),
		bytes.Replace(withPhase, []byte(`,"end":"2027-01-05T10:00:41Z"`), nil, 1),
		bytes.Replace(withPhase, []byte(`"end":"2027-01-05T10:00:41Z"`), []byte(`"end":null`), 1),
		bytes.Replace(withPhase, []byte(`"step":"publish"`), []byte(`"step":"publish","Step":"replace"`), 1),
		bytes.Replace(listed, []byte(`"result": "ok"`), []byte(`"result": "ok", "entry": ""`), 1),
		bytes.Replace(listed, []byte(`"result": "ok"`), []byte(`"result": null`), 1),
		bytes.Replace(listed, []byte(`"reason": ""`), []byte(`"reason": "", "outcome": null`), 1),
	}
	for _, body := range invalid {
		if bytes.Equal(body, listed) || bytes.Equal(body, withPhase) {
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
	for _, name := range []string{
		"run", "listRevision", "job", "attempt", "cluster", "kubernetesServiceAccount",
		"googleAccount", "podUID", "buckets", "phases", "bytes", "reason",
	} {
		value := golden[name]
		delete(golden, name)
		var result ListRunResult
		body, err := json.Marshal(golden)
		if err != nil {
			t.Fatal(err)
		}
		if err := schema.Validate(golden); err == nil {
			t.Errorf("schema accepted a missing %s", name)
		}
		if err := json.Unmarshal(body, &result); err == nil {
			t.Errorf("decoder accepted a missing %s", name)
		}
		golden[name] = value
	}
	for binding, value := range map[string]any{
		"repo": objectTestRepo, "repositoryId": objectTestRepositoryID, "engineHash": objectTestEngineHash,
		"generation": objectTestGeneration,
		"parent":     map[string]any{"generation": objectTestOtherGeneration, "bucket": objectTestBucket},
	} {
		golden[binding] = value
		if err := schema.Validate(golden); err == nil {
			t.Errorf("schema accepted %s in a tenant-wide receipt", binding)
		}
		delete(golden, binding)
	}
	if err := schema.Validate(golden); err != nil {
		t.Errorf("schema rejected the list receipt after the last source left: %v", err)
	}
}
