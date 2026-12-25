package contracts

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type flowEnvelopeFixture struct {
	Name     string         `json:"name"`
	Body     map[string]any `json:"body"`
	Envelope Envelope       `json:"envelope"`
}

func TestFlowFixtureEnvelopesAreNormalizerOutput(t *testing.T) {
	t.Parallel()
	path := filepath.Join("..", "..", "..", "daemon", "internal", "daemon", "testdata", "flow-membership.json")
	if *updateGoldens {
		writeFlowEnvelopeFixture(t, path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fixture []flowEnvelopeFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture) != 21 {
		t.Fatalf("webhook envelopes: got %d, want 21", len(fixture))
	}
	examples := map[string]map[string]any{"opened": flowExample(t, "opened"), "closed": flowExample(t, "closed")}
	for _, row := range fixture {
		action, _ := row.Body["action"].(string)
		if example, ok := examples[action]; !ok {
			t.Errorf("%s: action %q has no octokit pull_request example", row.Name, action)
		} else if missing := flowMissingKeys("", example, row.Body); len(missing) > 0 {
			slices.Sort(missing)
			t.Errorf("%s: body has no %s, which octokit's pull_request %s example carries (%d of its keys missing)",
				row.Name, missing[0], action, len(missing))
		}
		got := flowNormalized(row.Name, row.Body)
		var actualPayload, expectedPayload map[string]string
		if err := json.Unmarshal([]byte(got.Payload), &actualPayload); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(row.Envelope.Payload), &expectedPayload); err != nil {
			t.Fatalf("%s: decode committed payload: %v", row.Name, err)
		}
		for key, value := range actualPayload {
			if expectedPayload[key] != value {
				t.Errorf("%s: payload %s: got %q in fixture, want %q from normalizer", row.Name, key, expectedPayload[key], value)
			}
		}
		if !reflect.DeepEqual(got, row.Envelope) {
			t.Errorf("%s: normalized envelope: got %#v in fixture, want %#v", row.Name, row.Envelope, got)
		}
	}
}

func flowExamplePath(action string) string {
	return filepath.Join("testdata", "pull_request."+action+".provider-example.json")
}

func flowExample(t *testing.T, action string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(flowExamplePath(action))
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode octokit's pull_request %s example: %v", action, err)
	}
	return body
}

func flowMissingKeys(path string, example, body any) []string {
	var missing []string
	switch want := example.(type) {
	case map[string]any:
		got, _ := body.(map[string]any)
		for key, child := range want {
			at := key
			if path != "" {
				at = path + "." + key
			}
			value, ok := got[key]
			if !ok {
				missing = append(missing, at)
				continue
			}
			missing = append(missing, flowMissingKeys(at, child, value)...)
		}
	case []any:
		got, _ := body.([]any)
		for i, child := range want {
			at := fmt.Sprintf("%s[%d]", path, i)
			if i >= len(got) {
				missing = append(missing, at)
				continue
			}
			missing = append(missing, flowMissingKeys(at, child, got[i])...)
		}
	}
	return missing
}

func flowNormalized(name string, body map[string]any) Envelope {
	e := GithubEnvelope(GithubEnvelopeInput{Event: "pull_request", Delivery: name, Body: body, EventID: name, TraceID: name})
	e.IssuedAt = 1
	return e
}

func writeFlowEnvelopeFixture(t *testing.T, path string) {
	t.Helper()
	const repo, worker, at = "acme/widgets", "legion-implementer", "2026-12-23T06:38:23Z"
	examples := map[string][]byte{}
	for _, action := range []string{"opened", "closed"} {
		raw, err := os.ReadFile(flowExamplePath(action))
		if err != nil {
			t.Fatal(err)
		}
		examples[action] = raw
	}
	var rows []flowEnvelopeFixture
	add := func(action string, number int, branch, author, headRepo string, merged bool) {
		name := fmt.Sprintf("pr-%d-%s", number, action)
		var body map[string]any
		if err := json.Unmarshal(examples[action], &body); err != nil {
			t.Fatal(err)
		}
		body["action"], body["number"] = action, float64(number)
		pr := flowObject(t, body, "pull_request")
		pr["number"], pr["title"], pr["html_url"] = float64(number), name, fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
		pr["state"], pr["merged"], pr["updated_at"] = "open", merged, at
		flowObject(t, pr, "user")["login"] = author
		head := flowObject(t, pr, "head")
		head["ref"], head["sha"] = branch, fmt.Sprintf("%040x", number)
		flowRepository(t, flowObject(t, head, "repo"), headRepo)
		base := flowObject(t, pr, "base")
		base["ref"] = "main"
		flowRepository(t, flowObject(t, base, "repo"), repo)
		flowRepository(t, flowObject(t, body, "repository"), repo)
		if action == "closed" {
			pr["state"], pr["closed_at"] = "closed", at
		}
		if merged {
			pr["merged_at"], pr["merge_commit_sha"] = at, fmt.Sprintf("%040x", 1000+number)
		}
		rows = append(rows, flowEnvelopeFixture{Name: name, Body: body, Envelope: flowNormalized(name, body)})
	}
	for n := 1; n <= 6; n++ {
		branch := fmt.Sprintf("legion/FP-%d", n)
		add("opened", n, branch, worker, repo, false)
		add("closed", n, branch, worker, repo, true)
	}
	add("opened", 11, "legion/FP-11", worker, repo, false)
	add("opened", 12, "legion/FP-12", worker, repo, false)
	add("closed", 12, "legion/FP-12", worker, repo, false)
	add("opened", 112, "legion/FP-12", "sjawhar-agent", repo, false)
	add("closed", 11, "legion/FP-11", worker, repo, true)
	add("opened", 42, "unrelated-work", worker, repo, false)
	add("closed", 42, "unrelated-work", worker, repo, true)
	add("closed", 14, "legion/FP-14", worker, "fork/widgets", true)
	add("closed", 112, "legion/FP-12", "sjawhar-agent", repo, true)
	data, err := json.MarshalIndent(rows, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

func flowObject(t *testing.T, parent map[string]any, key string) map[string]any {
	t.Helper()
	object, ok := parent[key].(map[string]any)
	if !ok {
		t.Fatalf("octokit's pull_request example has no object %s", key)
	}
	return object
}

func flowRepository(t *testing.T, repository map[string]any, fullName string) {
	t.Helper()
	owner, name, _ := strings.Cut(fullName, "/")
	repository["full_name"], repository["name"], repository["default_branch"] = fullName, name, "main"
	flowObject(t, repository, "owner")["login"] = owner
}
