package bus

import "testing"

func TestExactSequenceSnapshotAcceptsZeroOmissionsAndInitialBounds(t *testing.T) {
	t.Parallel()
	for _, state := range []string{
		`{"messages":0,"first_seq":0,"last_seq":0}`,
		`{"messages":0,"first_seq":1,"last_seq":0}`,
		`{"messages":0,"first_seq":10,"last_seq":9}`,
		`{"messages":9,"first_seq":1,"last_seq":9}`,
	} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			data := []byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response","config":{"name":"ENVOY_NOTIFICATIONS","metadata":{"envoy_stream_id":"expected"}},"cluster":{"leader":"leader"},"state":` + state + `}`)
			snapshot, err := decodeSequenceSnapshot(data, Stream, SequenceBinding{StreamID: "expected"})
			if err != nil {
				t.Fatalf("valid zero-hole snapshot rejected: %v", err)
			}
			if snapshot.state.LastSeq == 0 && snapshot.absence(SequenceTarget{Sequence: 4}) == nil {
				t.Error("accepted initial snapshot proved an owed above-tail target absent")
			}
		})
	}
}

func TestExactSequenceSnapshotRequiresOneBinding(t *testing.T) {
	t.Parallel()
	data := []byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response","created":"2026-01-01T00:00:00Z","config":{"name":"ENVOY_NOTIFICATIONS","metadata":{"envoy_stream_id":"expected"}},"cluster":{"leader":"leader"},"state":{"messages":2,"first_seq":1,"last_seq":3,"num_deleted":1,"deleted":[2]}}`)
	for _, binding := range []SequenceBinding{{}, {Epoch: -1}, {StreamID: "expected", Epoch: 1}} {
		if _, err := decodeSequenceSnapshot(data, Stream, binding); err == nil {
			t.Errorf("invalid binding %+v supplied an absence snapshot", binding)
		}
	}
}

func TestExactSequenceSnapshotRequiresTheRequestedStream(t *testing.T) {
	t.Parallel()
	data := []byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response","created":"2026-01-01T00:00:00Z","config":{"name":"ENVOY_CI_COPIES"},"cluster":{"leader":"leader"},"state":{"messages":2,"first_seq":1,"last_seq":3,"num_deleted":1,"deleted":[2]}}`)
	binding := SequenceBinding{Epoch: 1767225600000000}
	for _, row := range []struct {
		stream string
		absent bool
	}{
		{stream: "ENVOY_CI_COPIES", absent: true},
		{stream: "ENVOY_NOTIFICATIONS"},
	} {
		t.Run(row.stream, func(t *testing.T) {
			snapshot, err := decodeSequenceSnapshot(data, row.stream, binding)
			if (err == nil) != row.absent {
				t.Fatalf("snapshot for %s returned %v, want absent proof=%t", row.stream, err, row.absent)
			}
			if row.absent && snapshot.absence(SequenceTarget{Sequence: 2}) != nil {
				t.Error("the requested copy stream did not prove its deleted sequence absent")
			}
		})
	}
}
