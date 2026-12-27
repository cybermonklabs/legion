package event

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
)

func TestStopIDsRoundTrip(t *testing.T) {
	t.Parallel()
	parent := uuid.MustParse("d0d098a4-ab58-4d08-b2e4-94513b478ab4")
	child := uuid.MustParse("ad9c02f8-a43b-498d-a35c-7099065e3cad")
	if got, want := StopTreeDeliveryID(parent, 41), "stop:"+parent.String()+":41"; got != want {
		t.Errorf("StopTreeDeliveryID = %q, want %q", got, want)
	}
	if got, want := StopReleaseDeliveryID(9), "stop-release:9"; got != want {
		t.Errorf("StopReleaseDeliveryID = %q, want %q", got, want)
	}
	if got, want := ChildResultDeliveryID(child, "call-7"), "child-result:"+child.String()+":call-7"; got != want {
		t.Errorf("ChildResultDeliveryID = %q, want %q", got, want)
	}
}

func TestLaunchReservationRoundTrip(t *testing.T) {
	t.Parallel()
	attempt := uuid.MustParse("518fac97-2f9e-4f91-b729-6d2af6698b24")
	instance := uuid.MustParse("2466c03d-3d41-4f58-b083-22541a63ce8e")
	want := LaunchReserved{
		AttemptID:   attempt,
		Incarnation: Incarnation{ExecutorID: "executor-1", Incarnation: instance},
		Generation:  3, LaunchKind: "call", CallID: "call-1", CgroupID: 42,
	}
	ev, err := New(KindLaunchReserved, AuthorDriver, want)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Decode[LaunchReserved](ev.Body)
	if err != nil || got != want {
		t.Fatalf("reservation = %+v, %v; want %+v", got, err, want)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(ev.Body, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"attempt_id", "executor_id", "incarnation", "generation", "launch_kind", "call_id", "cgroup_id"} {
		if _, ok := fields[key]; !ok {
			t.Errorf("missing %q in %s", key, ev.Body)
		}
	}
}

func TestToolStartedAttemptIDRoundTrip(t *testing.T) {
	t.Parallel()
	zero := uuid.Nil
	valid := uuid.MustParse("518fac97-2f9e-4f91-b729-6d2af6698b24")
	for _, tc := range []struct {
		name string
		id   *uuid.UUID
	}{
		{"absent", nil},
		{"explicit zero", &zero},
		{"valid", &valid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := Encode(ToolStarted{AttemptID: tc.id})
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(body, &fields); err != nil {
				t.Fatal(err)
			}
			if _, exists := fields["attempt_id"]; exists != (tc.id != nil) {
				t.Fatalf("attempt_id presence in %s", body)
			}
			got, err := Decode[ToolStarted](body)
			if err != nil || (got.AttemptID == nil) != (tc.id == nil) || (tc.id != nil && *got.AttemptID != *tc.id) {
				t.Fatalf("attempt_id = %v, %v; want %v", got.AttemptID, err, tc.id)
			}
		})
	}
}

func TestModelChargeCarriesUsageOnly(t *testing.T) {
	t.Parallel()
	want := ModelCharge{Turn: 2, Step: 3, AttemptID: "attempt-1", Usage: Usage{Input: 11, Output: 4, CostUSD: 0.25, Metered: true}}
	ev, err := New(KindModelCharge, AuthorDriver, want)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Decode[ModelCharge](ev.Body)
	if err != nil || got != want {
		t.Fatalf("charge = %+v, %v; want %+v", got, err, want)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(ev.Body, &fields); err != nil {
		t.Fatal(err)
	}
	if len(fields) != 4 || string(fields["attempt_id"]) != `"attempt-1"` {
		t.Fatalf("charge has unexpected fields: %s", ev.Body)
	}
	reply, err := Encode(ModelReply{Turn: want.Turn, Step: want.Step, AttemptID: want.AttemptID})
	if err != nil {
		t.Fatal(err)
	}
	var replyFields map[string]json.RawMessage
	if err := json.Unmarshal(reply, &replyFields); err != nil || string(replyFields["attempt_id"]) != `"attempt-1"` {
		t.Fatalf("reply attempt identity missing: %s (%v)", reply, err)
	}
}

func TestCompactionRequestSeqRoundTrip(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		value any
	}{
		{"checkpoint", Checkpoint{RequestSeq: 41}},
		{"failure", CompactionFailed{RequestSeq: 41}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := json.Marshal(tc.value)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(body, &fields); err != nil {
				t.Fatal(err)
			}
			if string(fields["request_seq"]) != "41" {
				t.Fatalf("request_seq = %s, want 41", fields["request_seq"])
			}
			switch tc.name {
			case "checkpoint":
				var decoded Checkpoint
				if err := json.Unmarshal(body, &decoded); err != nil || decoded.RequestSeq != 41 {
					t.Fatalf("decoded checkpoint request = %d, %v", decoded.RequestSeq, err)
				}
			case "failure":
				var decoded CompactionFailed
				if err := json.Unmarshal(body, &decoded); err != nil || decoded.RequestSeq != 41 {
					t.Fatalf("decoded failure request = %d, %v", decoded.RequestSeq, err)
				}
			}
		})
	}
}

func TestStopKinds(t *testing.T) {
	t.Parallel()
	for _, kind := range []Kind{
		KindStopRequested, KindStopChildren, KindStopComplete, KindChildStopped,
		KindHoldSet, KindHoldReleased, KindProcessesEnded, KindProcessesLost,
		KindEvidenceAsked, KindCallsFenced, KindCgroupRetired, KindMigrated, KindEvidenceSettled,
	} {
		if !kind.Valid() {
			t.Errorf("new kind %q is not valid", kind)
		}
	}
	for _, kind := range []Kind{"close_requested", "session_ended", "child_end_published"} {
		if kind.Valid() {
			t.Errorf("removed kind %q is valid", kind)
		}
	}
	if TurnCode("closed").Valid() {
		t.Error("closed is not a valid turn code")
	}
}

func TestEvidenceSettledRoundTrip(t *testing.T) {
	t.Parallel()
	inc := Incarnation{ExecutorID: "executor-1", Incarnation: uuid.MustParse("ad9c02f8-a43b-498d-a35c-7099065e3cad")}
	for _, basis := range []EvidenceBasis{BasisGenerations, BasisSessionCgroup} {
		want := EvidenceSettled{Incarnation: inc, CoveredThrough: 20, Basis: basis}
		body, err := Encode(want)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(body, &fields); err != nil {
			t.Fatal(err)
		}
		if len(fields) != 4 || string(fields["executor_id"]) != `"executor-1"` || string(fields["covered_through"]) != "20" || string(fields["basis"]) != `"`+string(basis)+`"` {
			t.Fatalf("evidence_settled = %s", body)
		}
		got, err := Decode[EvidenceSettled](body)
		if err != nil || got != want {
			t.Fatalf("evidence_settled = %+v, %v; want %+v", got, err, want)
		}
	}
	if !BasisGenerations.Valid() || !BasisSessionCgroup.Valid() {
		t.Fatal("a basis the log writes is not valid")
	}
	for _, basis := range []EvidenceBasis{"", "no_fork", "reports", "fence"} {
		if basis.Valid() {
			t.Errorf("basis %q is valid; only the two aggregate scopes are", basis)
		}
	}
}

func TestInputReceivedAfterRoundTrip(t *testing.T) {
	t.Parallel()
	zero, positive := int64(0), int64(41)
	for _, tc := range []struct {
		name    string
		value   *int64
		present bool
	}{
		{"absent", nil, false},
		{"zero", &zero, true},
		{"positive", &positive, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := Encode(Input{ReceivedAfter: tc.value})
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(body, &fields); err != nil {
				t.Fatal(err)
			}
			if _, ok := fields["received_after"]; ok != tc.present {
				t.Fatalf("received_after present = %v, want %v: %s", ok, tc.present, body)
			}
			got, err := Decode[Input](body)
			if err != nil {
				t.Fatal(err)
			}
			if (got.ReceivedAfter == nil) != (tc.value == nil) ||
				(tc.value != nil && *got.ReceivedAfter != *tc.value) {
				t.Fatalf("ReceivedAfter = %v, want %v", got.ReceivedAfter, tc.value)
			}
		})
	}
}

func TestCgroupEvidenceRoundTrip(t *testing.T) {
	t.Parallel()
	inc := Incarnation{ExecutorID: "executor-1", Incarnation: uuid.MustParse("ad9c02f8-a43b-498d-a35c-7099065e3cad")}
	want := ProcessesEnded{Incarnation: inc, Generation: 2, Cutoff: 5, Scope: "session_cgroup", CgroupID: 99, RequestSeq: 7}
	body, err := Encode(want)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Decode[ProcessesEnded](body)
	if err != nil || got != want {
		t.Fatalf("process evidence = %+v, %v; want %+v", got, err, want)
	}
	retired := CgroupRetired{Incarnation: inc, CgroupID: 99, RequestSeq: 7, Cutoff: 5}
	body, err = Encode(retired)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Decode[CgroupRetired](body); err != nil || got != retired {
		t.Fatalf("retirement = %+v, %v; want %+v", got, err, retired)
	}
	start := ToolStarted{ExecutorIncarnation: inc.Incarnation.String(), Generation: 2, CgroupID: 99}
	body, err = Encode(start)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Decode[ToolStarted](body); err != nil || got.ExecutorIncarnation != start.ExecutorIncarnation || got.Generation != start.Generation || got.CgroupID != start.CgroupID {
		t.Fatalf("tool start = %+v, %v; want %+v", got, err, start)
	}
}

func TestProcessesEndedDrainIDRoundTrip(t *testing.T) {
	t.Parallel()
	zero := uuid.Nil
	valid := uuid.MustParse("518fac97-2f9e-4f91-b729-6d2af6698b24")
	for _, tc := range []struct {
		name string
		id   *uuid.UUID
	}{
		{"legacy absent", nil},
		{"explicit zero", &zero},
		{"new drain", &valid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := Encode(ProcessesEnded{DrainID: tc.id})
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(body, &fields); err != nil {
				t.Fatal(err)
			}
			if _, exists := fields["drain_id"]; exists != (tc.id != nil) {
				t.Fatalf("drain_id presence in %s", body)
			}
			got, err := Decode[ProcessesEnded](body)
			if err != nil || (got.DrainID == nil) != (tc.id == nil) || (tc.id != nil && *got.DrainID != *tc.id) {
				t.Fatalf("drain_id = %v, %v; want %v", got.DrainID, err, tc.id)
			}
		})
	}
}

func TestInterruptedCompactionIsItsOwnReason(t *testing.T) {
	t.Parallel()
	if ReasonInterrupted == ReasonStopping || ReasonInterrupted == ReasonNothingToCompact {
		t.Fatalf("interrupted shares a reason with another outcome: %q", ReasonInterrupted)
	}
	body, err := Encode(CompactionFailed{Reason: ReasonInterrupted})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	if _, present := fields["request_seq"]; present {
		t.Fatalf("an automatic retirement wrote a request: %s", body)
	}
	got, err := Decode[CompactionFailed](body)
	if err != nil || got.Reason != ReasonInterrupted || got.RequestSeq != 0 {
		t.Fatalf("interrupted retirement = %+v, %v", got, err)
	}
}
