// Package consumernamestest is the contract every consumernames.Store keeps, one suite a test runs
// over each store: KVStore over a real NATS bucket and the Postgres store (consumernames/pgstore)
// over a real Postgres, and the store in memory that the protocol's own rows run on, which must
// answer as the real stores do for those rows to prove anything of them.
package consumernamestest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/consumernames"
)

// Store is a store under the contract: a consumernames.Store with the sentinel write every store
// has, which the operator's create-bucket and convert call.
type Store interface {
	consumernames.Store
	WriteSentinel(ctx context.Context, state consumernames.StoreState, revision uint64) (uint64, error)
}

// Subject is one store as StoreContract's open makes it for a row: empty, with no sentinel and no
// record.
type Subject struct {
	Store Store
	// Family is the family the store keeps, which its sentinel must name.
	Family string
	// SentinelKey is the key the store keeps its sentinel under (StoreState.Key).
	SentinelKey string
	// PutSentinel puts data under the sentinel's key as it is, past the store's own encoding, as a
	// principal with a write of the store's bucket or table can.
	PutSentinel func(t *testing.T, data []byte)
}

// StoreContract runs each row of the contract over a store of its own that open makes:
//
//   - a record is written only at its revision: a write at revision 0 is refused once the key is
//     written, and a write at a stale revision is refused as ErrConflict with nothing written;
//   - a record no reader would read (consumernames.EncodeRecord) is refused as ErrMalformedRecord
//     with nothing written;
//   - WriteSentinel writes the store's own family, and refuses a state naming another;
//   - the store reads only a sentinel that names its own family;
//   - a sentinel key holding anything but the store's own exact sentinel is ErrMalformedSentinel,
//     never the missing sentinel (ErrNoSentinel) a fixed-mode creator reads as no marker.
func StoreContract(t *testing.T, open func(t *testing.T) Subject) {
	t.Run("a record is written only at its revision", func(t *testing.T) { compareAndSet(t, open(t)) })
	t.Run("a record no reader would read is not written", func(t *testing.T) { unreadableRecord(t, open(t)) })
	t.Run("WriteSentinel writes the store's own family", func(t *testing.T) { ownFamilyWritten(t, open(t)) })
	t.Run("the store reads only the sentinel of its own family", func(t *testing.T) { ownFamilyRead(t, open(t)) })
	t.Run("a malformed sentinel is never no marker", func(t *testing.T) { malformedSentinel(t, open(t)) })
}

func compareAndSet(t *testing.T, s Subject) {
	ctx := context.Background()
	const logical = "ses-1"
	if _, _, err := s.Store.Read(ctx, logical); !errors.Is(err, consumernames.ErrNoRecord) {
		t.Fatalf("Read of a key never written = %v, want ErrNoRecord", err)
	}
	first := consumernames.Record{Current: "session~AAAAAAAAAAAAAAAAAAAAAA", Start: 1}
	r1, err := s.Store.Write(ctx, logical, first, 0)
	if err != nil {
		t.Fatalf("the first Write at revision 0 = %v", err)
	}
	if got, revision, err := s.Store.Read(ctx, logical); err != nil || revision != r1 || got.Current != first.Current || got.Start != first.Start {
		t.Fatalf("Read after the first write = %+v at revision %d, %v; want %+v at %d", got, revision, err, first, r1)
	}
	if _, err := s.Store.Write(ctx, logical, first, 0); !errors.Is(err, consumernames.ErrConflict) {
		t.Fatalf("a second Write at revision 0, the key written at %d = %v, want ErrConflict", r1, err)
	}
	second := consumernames.Record{Current: "session~BBBBBBBBBBBBBBBBBBBBBB", Start: 2}
	r2, err := s.Store.Write(ctx, logical, second, r1)
	if err != nil || r2 == r1 {
		t.Fatalf("Write at the record's revision %d = %d, %v; want a new revision", r1, r2, err)
	}
	stale := consumernames.Record{Current: "session~CCCCCCCCCCCCCCCCCCCCCC", Start: 3}
	if _, err := s.Store.Write(ctx, logical, stale, r1); !errors.Is(err, consumernames.ErrConflict) {
		t.Fatalf("Write at the stale revision %d, the record at %d = %v; want ErrConflict", r1, r2, err)
	}
	if got, revision, err := s.Store.Read(ctx, logical); err != nil || revision != r2 || got.Current != second.Current || got.Start != second.Start {
		t.Fatalf("Read after the refused stale write = %+v at revision %d, %v; want %+v at %d, nothing of the stale write", got, revision, err, second, r2)
	}
}

func unreadableRecord(t *testing.T, s Subject) {
	ctx := context.Background()
	until := time.Unix(1_700_000_000, 0)
	a, x := "session~AAAAAAAAAAAAAAAAAAAAAA", "session~XXXXXXXXXXXXXXXXXXXXXX"
	for i, c := range []struct {
		name   string
		record consumernames.Record
	}{
		{name: "an abandoned name that is not retired", record: consumernames.Record{Start: 1, Retired: []string{a}, Abandoned: []consumernames.Abandoned{{Name: x, Until: until}}}},
		{name: "an abandoned name with no time", record: consumernames.Record{Start: 1, Retired: []string{a, x}, Abandoned: []consumernames.Abandoned{{Name: x}}}},
		{name: "an operation reserved at no time", record: consumernames.Record{Start: 1, Op: &consumernames.Op{Kind: consumernames.OpCreate, Candidate: x}}},
	} {
		logical := fmt.Sprintf("ses-1-%d", i)
		_, err := s.Store.Write(ctx, logical, c.record, 0)
		_, _, read := s.Store.Read(ctx, logical)
		if !errors.Is(err, consumernames.ErrMalformedRecord) || !errors.Is(read, consumernames.ErrNoRecord) {
			t.Fatalf("Write of %s, %+v = %v, and the key then reads %v; want ErrMalformedRecord, nothing written (ErrNoRecord)", c.name, c.record, err, read)
		}
	}
	sound := consumernames.Record{Start: 1, Retired: []string{a, x}, Abandoned: []consumernames.Abandoned{{Name: x, Until: until}}}
	if _, err := s.Store.Write(ctx, "ses-1", sound, 0); err != nil {
		t.Fatalf("control: Write of %+v, the abandoned name retired too = %v", sound, err)
	}
	if record, _, err := s.Store.Read(ctx, "ses-1"); err != nil || len(record.Abandoned) != 1 || len(record.Retired) != 2 {
		t.Fatalf("control: Read of the written record = %+v, %v; want it as written", record, err)
	}
}

func ownFamilyWritten(t *testing.T, s Subject) {
	ctx := context.Background()
	revision, err := s.Store.WriteSentinel(ctx, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}, 0)
	if err != nil {
		t.Fatalf("WriteSentinel of a state naming no family = %v", err)
	}
	if state, err := s.Store.State(ctx); err != nil || state.Family != s.Family || state.Cutover != consumernames.CutoverDone {
		t.Errorf("the sentinel written with no family read back as %+v, %v; want the store's family %s, done", state, err, s.Family)
	}
	other := anotherFamily(s.Family)
	_, err = s.Store.WriteSentinel(ctx, consumernames.StoreState{Family: other, Cutover: consumernames.CutoverRolledBack}, revision)
	if !errors.Is(err, consumernames.ErrSentinelFamily) || !strings.Contains(err.Error(), `"`+other+`"`) || !strings.Contains(err.Error(), `"`+s.Family+`"`) {
		t.Errorf("WriteSentinel of another family's state = %v; want ErrSentinelFamily naming both families", err)
	}
	if state, err := s.Store.State(ctx); err != nil || state.Cutover == consumernames.CutoverRolledBack {
		t.Errorf("after the refused write the sentinel reads %+v, %v; want the one written before", state, err)
	}
	s.PutSentinel(t, marshal(t, consumernames.StoreState{Key: s.SentinelKey, Cutover: consumernames.CutoverDone}))
	if state, err := s.Store.State(ctx); !errors.Is(err, consumernames.ErrMalformedSentinel) {
		t.Errorf("control: a sentinel under the key that names no family read as %+v, %v; want ErrMalformedSentinel", state, err)
	}
}

func ownFamilyRead(t *testing.T, s Subject) {
	ctx := context.Background()
	families := []string{consumernames.SessionFamily, consumernames.DispatchFamily, "daemon/legion-go", "daemon/legion-other"}
	others := append(slices.DeleteFunc(families, func(family string) bool { return family == s.Family }), "")
	for _, other := range others {
		s.PutSentinel(t, marshal(t, consumernames.StoreState{Key: s.SentinelKey, Family: other, Cutover: consumernames.CutoverDone, Boundary: 1}))
		state, err := s.Store.State(ctx)
		if !errors.Is(err, consumernames.ErrMalformedSentinel) || errors.Is(err, consumernames.ErrNoSentinel) {
			t.Fatalf("the store of %s reading a sentinel of the family %q = %+v, %v; want ErrMalformedSentinel, never a missing sentinel", s.Family, other, state, err)
		}
		if other != "" && (!errors.Is(err, consumernames.ErrSentinelFamily) || !strings.Contains(err.Error(), other)) {
			t.Fatalf("the store of %s reading a sentinel of the family %q = %v; want ErrSentinelFamily naming it", s.Family, other, err)
		}
	}
	s.PutSentinel(t, marshal(t, consumernames.StoreState{Key: s.SentinelKey, Family: s.Family, Cutover: consumernames.CutoverDone, Boundary: 1}))
	if state, err := s.Store.State(ctx); err != nil || state.Family != s.Family || state.Cutover != consumernames.CutoverDone {
		t.Fatalf("control: the store of %s reading its own family's sentinel = %+v, %v", s.Family, state, err)
	}
}

func malformedSentinel(t *testing.T, s Subject) {
	ctx := context.Background()
	if _, err := s.Store.State(ctx); !errors.Is(err, consumernames.ErrNoSentinel) {
		t.Fatalf("control: State with nothing under the sentinel's key = %v, want ErrNoSentinel", err)
	}
	other := anotherFamily(s.Family)
	for row, data := range map[string]string{
		"another family's sentinel":        fmt.Sprintf(`{"key":%q,"family":%q,"cutover":"done"}`, s.SentinelKey, other),
		"a sentinel under another key":     fmt.Sprintf(`{"key":%q,"family":%q,"cutover":"done"}`, consumernames.PGSentinelKey(other), s.Family),
		"a field this build does not know": fmt.Sprintf(`{"key":%q,"family":%q,"cutover":"done","epoch":2}`, s.SentinelKey, s.Family),
		"a STREAM.INFO answer":             `{"type":"io.nats.jetstream.api.v1.stream_info_response","total":0}`,
	} {
		s.PutSentinel(t, []byte(data))
		_, err := s.Store.State(ctx)
		if errors.Is(err, consumernames.ErrNoSentinel) || !errors.Is(err, consumernames.ErrMalformedSentinel) || !consumernames.IsSelectionStateLost(err) {
			t.Fatalf("State over %s = %v; want ErrMalformedSentinel, which is no missing sentinel and refuses every call", row, err)
		}
	}
}

// anotherFamily is a family a store of family does not keep.
func anotherFamily(family string) string {
	if family == consumernames.DispatchFamily {
		return consumernames.SessionFamily
	}
	return consumernames.DispatchFamily
}

func marshal(t *testing.T, state consumernames.StoreState) []byte {
	t.Helper()
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
