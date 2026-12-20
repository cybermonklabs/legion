package contracts_test

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestDispatchCIFiltersIncludeStatusAndExcludeOtherCopies(t *testing.T) {
	t.Parallel()
	want := []string{
		"notifications.github.*.*.ci.workflow_job.>",
		"notifications.github.*.*.ci.workflow_run.>",
		"notifications.github.*.*.ci.check_run.>",
		"notifications.github.*.*.ci.check_suite.>",
		"notifications.github.*.*.ci.status.>",
		"notifications.github.*.*.ci.repair",
	}
	got := contracts.DispatchCIFilterSubjects()
	if len(got) != len(want) {
		t.Fatalf("filters = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("filters = %v, want %v", got, want)
		}
	}
}

// A run's output digest covers its text and annotation count, not only what the record keeps; a
// null member digests as its empty value; an absent, null or non-object output is unknown (""), and
// member order does not matter. Mutant: the digest of the title and summary alone (the text change
// leaves it equal; fails).
func TestCheckRunOutputDigestCoversTheWholeOutput(t *testing.T) {
	t.Parallel()
	base := contracts.CheckRunOutputDigest(json.RawMessage(`{"title":"t","summary":"s","text":"x","annotations_count":2}`))
	if base == "" || len(base) != 64 {
		t.Fatalf("digest %q, want 64 hex digits", base)
	}
	for name, output := range map[string]string{
		"another text":             `{"title":"t","summary":"s","text":"y","annotations_count":2}`,
		"another annotation count": `{"title":"t","summary":"s","text":"x","annotations_count":3}`,
		"no text":                  `{"title":"t","summary":"s","annotations_count":2}`,
	} {
		if got := contracts.CheckRunOutputDigest(json.RawMessage(output)); got == base || got == "" {
			t.Errorf("%s digests %q, want another known digest", name, got)
		}
	}
	if got := contracts.CheckRunOutputDigest(json.RawMessage(`{"annotations_count":2,"text":"x","summary":"s","title":"t"}`)); got != base {
		t.Errorf("reordered members digest %q, want %q", got, base)
	}
	if a, b := contracts.CheckRunOutputDigest(json.RawMessage(`{"title":null}`)), contracts.CheckRunOutputDigest(json.RawMessage(`{"title":""}`)); a != b || a == "" {
		t.Errorf("a null title digests %q and an empty one %q, want the same known digest", a, b)
	}
	for _, unknown := range []string{``, `null`, `"text"`, `[1]`} {
		if got := contracts.CheckRunOutputDigest(json.RawMessage(unknown)); got != "" {
			t.Errorf("output %q digests %q, want unknown", unknown, got)
		}
	}
}

// checkRunAnswer is GitHub's answer to GET /repos/{o}/{r}/check-runs/{id} as the repair publisher
// hands it on: output.text already removed (lanerepair.Publisher.Read).
const checkRunAnswer = `{"id":1000001,"name":"merge-window","head_sha":"ec26c3e57ca3a959ca5aad62de7213c562f8c821","status":"completed","conclusion":"success","started_at":"2026-12-19T03:20:00Z","completed_at":"2026-12-19T03:21:00Z","output":{"title":"ok","summary":"all passed"},"app":{"id":15368,"slug":"github-actions"},"check_suite":{"id":1000005}}`

func repairInput(reason string) contracts.RepairInput {
	return contracts.RepairInput{
		Kind:          contracts.GithubCheckRun,
		Repo:          "octo-org/octo-repo",
		ObjectID:      1000001,
		Need:          "4",
		HeadSHA:       "ec26c3e57ca3a959ca5aad62de7213c562f8c821",
		Reason:        reason,
		Boundary:      98765432,
		BoundaryEpoch: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).UnixMicro(),
		ReadAt:        time.Date(2026, 12, 19, 3, 41, 7, 500_000_000, time.UTC),
		Status:        200,
		Phase:         contracts.RepairPhaseObject,
		Body:          json.RawMessage(checkRunAnswer),
		EventID:       "9f2c4e1a7b3d4f60a1c2e3f405162738",
		TraceID:       "0a1b2c3d4e5f60718293a4b5c6d7e8f9",
	}
}

// payloadMembers decodes an envelope's payload into its members, each kept as the raw bytes the
// producer wrote.
func payloadMembers(t *testing.T, item contracts.Envelope) map[string]json.RawMessage {
	t.Helper()
	var members map[string]json.RawMessage
	if err := json.Unmarshal([]byte(item.Payload), &members); err != nil {
		t.Fatalf("decode the payload %s: %v", item.Payload, err)
	}
	return members
}

// TestTheRepairEnvelopeEmbedsGitHubsAnswerAsAJSONObject: D19's body is GitHub's answer embedded as
// a raw JSON object, never a JSON string, and absent (no member at all) for read_failed, too_large
// and phase token; a lost workflow-run end is published as kind workflow_run, reason overdue, with
// the run id, the attempt and the attempts/{n} answer as body.
func TestTheRepairEnvelopeEmbedsGitHubsAnswerAsAJSONObject(t *testing.T) {
	t.Parallel()
	item := contracts.GithubCIRepairEnvelope(repairInput(contracts.RepairOverdue))
	members := payloadMembers(t, item)
	body, ok := members["body"]
	if !ok {
		t.Fatalf("payload %s holds no body member", item.Payload)
	}
	if len(body) == 0 || body[0] != '{' {
		t.Fatalf("body is %.40s…, want a JSON object (its first byte {), never a JSON string", body)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, []byte(checkRunAnswer)); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(body, compact.Bytes()) {
		t.Fatalf("body = %s, want GitHub's answer %s", body, compact.Bytes())
	}
	decoded, err := contracts.DecodeCIRepair([]byte(item.Payload))
	if err != nil {
		t.Fatalf("DecodeCIRepair: %v", err)
	}
	if !bytes.Equal(decoded.Body, compact.Bytes()) {
		t.Fatalf("DecodeCIRepair's Body = %s, want GitHub's answer as raw JSON", decoded.Body)
	}
	if decoded.Kind != contracts.GithubCheckRun || decoded.ObjectID != 1000001 || decoded.Boundary != 98765432 ||
		decoded.BoundaryEpoch != repairInput("").BoundaryEpoch || !decoded.ReadAt.Equal(repairInput("").ReadAt) || decoded.Need != "4" {
		t.Fatalf("DecodeCIRepair = %+v, want the input's kind, object, boundary pair, read time and need", decoded)
	}

	for _, tc := range []struct {
		name string
		edit func(*contracts.RepairInput)
	}{
		{"read_failed", func(in *contracts.RepairInput) { in.Reason, in.Status = contracts.RepairReadFailed, 502 }},
		{"too_large", func(in *contracts.RepairInput) { in.TooLarge = true }},
		{"phase token", func(in *contracts.RepairInput) { in.Phase, in.Status = contracts.RepairPhaseToken, 404 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := repairInput(contracts.RepairOverdue)
			tc.edit(&in)
			members := payloadMembers(t, contracts.GithubCIRepairEnvelope(in))
			if raw, ok := members["body"]; ok {
				t.Fatalf("payload holds body %s, want no body member at all", raw)
			}
		})
	}

	t.Run("a lost workflow-run end", func(t *testing.T) {
		attempt := `{"id":1000006,"run_attempt":2,"status":"completed","conclusion":"success","check_suite_id":1000005}`
		in := repairInput(contracts.RepairOverdue)
		in.Kind, in.ObjectID, in.Attempt, in.Need, in.Body = contracts.GithubWorkflowRun, 1000006, 2, "10", json.RawMessage(attempt)
		item := contracts.GithubCIRepairEnvelope(in)
		decoded, err := contracts.DecodeCIRepair([]byte(item.Payload))
		if err != nil {
			t.Fatalf("DecodeCIRepair: %v", err)
		}
		if decoded.Kind != contracts.GithubWorkflowRun || decoded.Reason != contracts.RepairOverdue ||
			decoded.ObjectID != 1000006 || decoded.Attempt != 2 || string(decoded.Body) != attempt {
			t.Fatalf("decoded %+v, want kind workflow_run, reason overdue, object 1000006, attempt 2 and the attempt's answer", decoded)
		}
		if want := "repair:workflow_run:octo-org/octo-repo:1000006:1797651667500000000"; item.SourceEventID != want || item.DedupeKey != want {
			t.Fatalf("message id %q (dedupe key %q), want %q", item.SourceEventID, item.DedupeKey, want)
		}
		if item.Topic != "notifications.github.octo-org.octo-repo.ci.repair" {
			t.Fatalf("topic %q, want the repository's repair subject", item.Topic)
		}
	})
}

// TestARepairEnvelopeOfEachReasonValidates: the envelope GithubCIRepairEnvelope builds for each
// reason passes listenerwire's generated Validate, so its source, dispatch-repair, is in the
// envelope schema's list.
func TestARepairEnvelopeOfEachReasonValidates(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{
		contracts.RepairOverdue, contracts.RepairBodyOmitted, contracts.RepairUnresolved,
		contracts.RepairSuiteShort, contracts.RepairReadFailed, contracts.RepairColdStart,
	} {
		t.Run(reason, func(t *testing.T) {
			item := contracts.GithubCIRepairEnvelope(repairInput(reason))
			if item.Source != contracts.CIRepairSource {
				t.Fatalf("source %q, want %q", item.Source, contracts.CIRepairSource)
			}
			if err := item.Validate(); err != nil {
				t.Fatalf("Validate() = %v, want nil", err)
			}
		})
	}
	t.Run(contracts.RepairReplay, func(t *testing.T) {
		item := contracts.GithubCIRepairEnvelope(contracts.RepairInput{
			Kind: contracts.GithubWorkflowJob, Repo: "octo-org/octo-repo", Reason: contracts.RepairReplay,
			Delivery: "a1b2c3d4-e5f6-11ef-8a9b-0c1d2e3f4a5b",
			ReplayOf: &contracts.ReplayOf{PublishedAt: time.Date(2026, 12, 19, 3, 20, 11, 250_000_000, time.UTC), StreamEpoch: 1796083200000000, StreamSeq: 98761234},
			Body:     json.RawMessage(`{"action":"completed","workflow_job":{"id":1}}`),
			EventID:  "9f2c4e1a7b3d4f60a1c2e3f405162738", TraceID: "0a1b2c3d4e5f60718293a4b5c6d7e8f9",
		})
		if err := item.Validate(); err != nil {
			t.Fatalf("Validate() = %v, want nil", err)
		}
		if want := "replay:workflow_job:1796083200000000:98761234"; item.SourceEventID != want {
			t.Fatalf("message id %q, want %q", item.SourceEventID, want)
		}
	})
}
