package codegraphbases

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestRunReceiptsAreCreateOnlyAndSeparateByPodUID(t *testing.T) {
	fake, store := newObjectTestStore(t)
	const (
		job = "cgb-update-7f3a9c"
		firstPod = "660f80d4-3795-42da-8831-93813afc462f"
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
		if !strings.Contains(string(body), `"reason":"` + reason + `"`) {
			t.Errorf("receipt for %s = %s, want reason %q", pod, body, reason)
		}
	}
}
