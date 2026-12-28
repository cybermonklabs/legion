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
		"notifications.github.*.*.ci.receipt",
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

func payloadMembers(t *testing.T, item contracts.Envelope) map[string]json.RawMessage {
	t.Helper()
	var members map[string]json.RawMessage
	if err := json.Unmarshal([]byte(item.Payload), &members); err != nil {
		t.Fatalf("decode the payload %s: %v", item.Payload, err)
	}
	return members
}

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
		if want := "repair:workflow_run:octo-org/octo-repo:1000006/2:1797651667500000000"; item.SourceEventID != want || item.DedupeKey != want {
			t.Fatalf("message id %q (dedupe key %q), want %q", item.SourceEventID, item.DedupeKey, want)
		}
		other := in
		other.Attempt = 1
		if got := contracts.RepairMessageID(other); got != "repair:workflow_run:octo-org/octo-repo:1000006/1:1797651667500000000" {
			t.Fatalf("same-clock attempt 1 id = %q", got)
		}
		other.Attempt = 0
		if got := contracts.RepairMessageID(other); got != "repair:workflow_run:octo-org/octo-repo:1000006:1797651667500000000" {
			t.Fatalf("latest-attempt read id = %q", got)
		}
		if item.Topic != "notifications.github.octo-org.octo-repo.ci.repair" {
			t.Fatalf("topic %q, want the repository's repair subject", item.Topic)
		}
	})
}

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

// A read answer carries the claim generation of the read that made it, so the CI intake ends only
// that claim; an answer with no generation (a read of a release before the claim lease) names none.
// The generation is no part of the message id, so republishing an answer keeps its id.
func TestARepairAnswerCarriesItsClaimGeneration(t *testing.T) {
	t.Parallel()
	in := contracts.RepairInput{Kind: contracts.GithubCheckRun, Repo: "acme/app", ObjectID: 70000, Need: "11",
		HeadSHA: "0123456789abcdef0123456789abcdef01234567", Reason: contracts.RepairOverdue, Boundary: 3, BoundaryEpoch: 9,
		ReadAt: time.Unix(1_800_000_000, 0), Status: 200, Phase: contracts.RepairPhaseObject, Body: json.RawMessage(`{"id":70000}`),
		ClaimGeneration: 41}
	got, err := contracts.DecodeCIRepair([]byte(contracts.GithubCIRepairEnvelope(in).Payload))
	if err != nil || got.ClaimGeneration != 41 {
		t.Fatalf("the answer of generation 41 decodes with generation %d, %v; want 41", got.ClaimGeneration, err)
	}
	without := in
	without.ClaimGeneration = 0
	if a, b := contracts.RepairMessageID(in), contracts.RepairMessageID(without); a != b {
		t.Errorf("the message id with generation 41 is %q and without it %q, want one id", a, b)
	}
	payload := contracts.GithubCIRepairEnvelope(without).Payload
	if bytes.Contains([]byte(payload), []byte("claim_generation")) {
		t.Errorf("an answer with no generation names one: %s", payload)
	}
	if got, err := contracts.DecodeCIRepair([]byte(payload)); err != nil || got.ClaimGeneration != 0 {
		t.Errorf("the answer with no generation decodes with generation %d, %v; want 0", got.ClaimGeneration, err)
	}
}
