//go:build natslive

package contextstate_test

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// clock is the service's clock in every case, read after the head subject's scan ends; the record at
// the stream's first sequence was stored an hour before it unless a case says otherwise.
var clock = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

// storedBefore is the server-stored time age before clock.
func storedBefore(age time.Duration) *time.Time {
	at := clock.Add(-age)
	return &at
}

func stream(t testing.TB, id string) string {
	t.Helper()
	v, err := native.RegistrationStream(id)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func headValue() listenerwire.CatchupContextHead {
	identity := listenerwire.CatchupHeadIdentity{Origin: "context-records-1", Revision: new(uint64(12))}
	return listenerwire.CatchupContextHead{
		Status: listenerwire.CatchupStatusRegistered, StatusBefore: listenerwire.CatchupStatusUnknown,
		Registration: listenerwire.CatchupHeadRegistration{ID: strings.Repeat("a", 32), Identity: identity, Accepted: []string{}, Watermark: listenerwire.CatchupHeadWatermark{MailboxStreamID: "mailboxes-1", ContextWatermark: native.ContextWatermark{Seq: 8, At: time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)}}},
		Follows:      []string{}, Change: listenerwire.CatchupHeadChange{ID: strings.Repeat("a", 32), Identity: identity, Kind: listenerwire.CatchupChangeRegistration, Topics: []listenerwire.CatchupHeadTouch{}}, Parts: 1,
	}
}

func evidence(h listenerwire.CatchupContextHead) contextstate.Evidence {
	return contextstate.Evidence{Head: &h, HeadRevision: 14, Generation: "context-records-1", Landed: true,
		History:     listenerwire.CatchupResolutionHistory{Identity: "new", Restores: []listenerwire.CatchupRecoveryRecord{{RecoveryID: "test-written-restore", PreviousStreamID: "old", StreamID: "new", RestoredThrough: 33}}},
		HistoryRead: true, RecordsRead: true, FirstSeq: 34, FirstRecordTime: storedBefore(time.Hour), Clock: clock,
		SkewMs: uint64(contracts.ClockSkewBound.Milliseconds()),
		Again:  listenerwire.CatchupResolutionAgain{HeadRevision: 14, Notifications: "new", Generation: "context-records-1"}}
}

func TestResolveRegistrationAnswersEverySharedVector(t *testing.T) {
	data, err := os.ReadFile("../../listenerwire/testdata/catchup/CatchupResolutionVector.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Valid []struct {
			Name  string
			Value string
		}
	}
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	var rows [7]bool
	var ways [4]bool
	for _, entry := range file.Valid {
		t.Run(entry.Name, func(t *testing.T) {
			v, err := listenerwire.DecodeCatchup[listenerwire.CatchupResolutionVector]([]byte(entry.Value))
			if err != nil {
				t.Fatal(err)
			}
			if v.Want.Row > 6 {
				t.Fatalf("unlisted row %d", v.Want.Row)
			}
			rows[v.Want.Row] = true
			for i, prefix := range []string{"row 5 way 1:", "row 5 way 2:", "row 5 way 3:", "row 5 way 4:"} {
				if strings.HasPrefix(v.Name, prefix) {
					ways[i] = true
				}
			}
			assertResolution(t, contextstate.ResolveRegistration(v.Descriptor, v.Identity, v.Evidence), v.Want)
		})
	}
	for row, present := range rows {
		if !present {
			t.Errorf("resolver row %d has no shared vector", row)
		}
	}
	for way, present := range ways {
		if !present {
			t.Errorf("resolver row 5 way %d has no shared vector", way+1)
		}
	}
	t.Logf("decoded and resolved %d shared vectors", len(file.Valid))
}

func assertResolution(t testing.TB, got contextstate.Resolution, want listenerwire.CatchupResolutionResult) {
	t.Helper()
	if !reflect.DeepEqual(got.CatchupResolutionResult, want) {
		gotRaw, _ := json.Marshal(got.CatchupResolutionResult)
		wantRaw, _ := json.Marshal(want)
		t.Fatalf("resolution = %s (%s), want %s", gotRaw, got.Cause, wantRaw)
	}
	if got.WritesWitness() != (want.Outcome == listenerwire.CatchupResolutionPair && (want.Row == 3 || want.Row == 4)) {
		t.Errorf("WritesWitness = %v for row %d", got.WritesWitness(), want.Row)
	}
}

func TestResolveRegistrationDecidesEachRow(t *testing.T) {
	old, current := stream(t, "old"), stream(t, "new")
	type testCase struct {
		name    string
		edit    func(*listenerwire.CatchupHeadRegistration, *listenerwire.CatchupHeadIdentity, *contextstate.Evidence)
		row     uint64
		outcome listenerwire.CatchupResolutionOutcome
		seq     uint64
		stream  string
	}
	witness := func(r *listenerwire.CatchupHeadRegistration, seq uint64, s string) {
		r.Witness = &listenerwire.CatchupHeadWitness{Identity: r.Identity, ContextRetirementPair: native.ContextRetirementPair{Seq: seq, Stream: s}}
	}
	own := func(ev *contextstate.Evidence, seq uint64) {
		h := headValue()
		h.Registration.Identity.Revision, h.Change.Identity.Revision = nil, nil
		ev.Records = append(ev.Records, listenerwire.CatchupResolutionRecord{Seq: seq, Revision: 12, Head: &h})
	}
	later := func(ev *contextstate.Evidence, seq uint64) {
		h := headValue()
		ev.Records = append(ev.Records, listenerwire.CatchupResolutionRecord{Seq: seq, Revision: 14, Head: &h})
	}
	cases := []testCase{
		{"row 0: missing identity", func(_ *listenerwire.CatchupHeadRegistration, i *listenerwire.CatchupHeadIdentity, _ *contextstate.Evidence) {
			*i = listenerwire.CatchupHeadIdentity{}
		}, 0, listenerwire.CatchupResolutionUnavailable, 0, ""},
		{"row 0: origin no stream identity", func(_ *listenerwire.CatchupHeadRegistration, i *listenerwire.CatchupHeadIdentity, _ *contextstate.Evidence) {
			i.Origin = "not an identity"
		}, 0, listenerwire.CatchupResolutionUnavailable, 0, ""},
		{"row 0: null revision under a later change", func(r *listenerwire.CatchupHeadRegistration, i *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			r.Identity.Revision, i.Revision = nil, nil
			e.Head.Change.Kind = listenerwire.CatchupChangeFollow
		}, 0, listenerwire.CatchupResolutionUnavailable, 0, ""},
		{"row 0: witness of another identity", func(r *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, _ *contextstate.Evidence) {
			witness(r, 35, old)
			r.Witness.Identity.Revision = new(uint64(13))
		}, 0, listenerwire.CatchupResolutionUnavailable, 0, ""},
		{"row 0: included witness and birth pair differ", func(r *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, _ *contextstate.Evidence) {
			r.ContextRetirementPair = &native.ContextRetirementPair{Seq: 30, Stream: old}
			witness(r, 31, old)
		}, 0, listenerwire.CatchupResolutionUnavailable, 0, ""},
		{"row 0: corrupt record", func(_ *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			e.Records = []listenerwire.CatchupResolutionRecord{{Seq: 40, Revision: 14, Corrupt: true}}
		}, 0, listenerwire.CatchupResolutionUnavailable, 0, ""},
		{"row 0: history not read", func(_ *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			e.HistoryRead = false
		}, 0, listenerwire.CatchupResolutionUnavailable, 0, ""},
		{"row 0: records not read", func(_ *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			e.RecordsRead = false
		}, 0, listenerwire.CatchupResolutionUnavailable, 0, ""},
		{"row 1: included witness, every record expired (24a)", func(r *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			r.ContextRetirementPair = &native.ContextRetirementPair{Seq: 30, Stream: old}
			witness(r, 30, old)
			e.FirstSeq = 50
		}, 1, listenerwire.CatchupResolutionPair, 30, old},
		{"row 1: witness after expiry (24d)", func(r *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			r.ContextRetirementPair = &native.ContextRetirementPair{Seq: 35, Stream: old}
			witness(r, 40, current)
			e.FirstSeq = 50
		}, 1, listenerwire.CatchupResolutionPair, 40, current},
		{"row 1: witness kept by rt36 (24e2)", func(r *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			witness(r, 35, old)
			e.History.Restores[0].RestoredThrough = 36
		}, 1, listenerwire.CatchupResolutionPair, 35, old},
		{"row 2: included birth pair", func(r *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, _ *contextstate.Evidence) {
			r.ContextRetirementPair = &native.ContextRetirementPair{Seq: 30, Stream: old}
		}, 2, listenerwire.CatchupResolutionPair, 30, old},
		{"row 3: own record kept by rt33 (24c second run)", func(_ *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			e.FirstSeq = 30
			own(e, 30)
		}, 3, listenerwire.CatchupResolutionPair, 30, old},
		{"row 3: re-landed own record at new40 (24d second run)", func(_ *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			own(e, 40)
		}, 3, listenerwire.CatchupResolutionPair, 40, current},
		{"row 3: a follow record of the same change id is not the own record", func(_ *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			h := headValue()
			h.Change.Kind = listenerwire.CatchupChangeFollow
			h.Change.Identity.Revision = nil
			e.Records = []listenerwire.CatchupResolutionRecord{{Seq: 39, Revision: 11, Head: &h}}
			own(e, 40)
		}, 3, listenerwire.CatchupResolutionPair, 40, current},
		{"row 3: (24b) a registration under a follow of its change id, replayed at 40, stays bound to its own record at 10", func(r *listenerwire.CatchupHeadRegistration, i *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			accepted := listenerwire.CatchupHeadIdentity{Origin: i.Origin, Revision: new(uint64(10))}
			r.Identity, *i = accepted, accepted
			registration := headValue()
			registration.Registration.Identity, registration.Change.Identity = listenerwire.CatchupHeadIdentity{Origin: i.Origin}, listenerwire.CatchupHeadIdentity{Origin: i.Origin}
			follow := headValue()
			follow.Registration.Identity = accepted
			follow.Change.Kind, follow.Change.Identity = listenerwire.CatchupChangeFollow, listenerwire.CatchupHeadIdentity{Origin: i.Origin}
			replay := follow
			replay.Change.Identity.Revision = new(uint64(20))
			e.Head, e.HeadRevision, e.Again.HeadRevision = &replay, 40, 40
			e.FirstSeq = 10
			e.Records = []listenerwire.CatchupResolutionRecord{{Seq: 10, Revision: 10, Head: &registration}, {Seq: 20, Revision: 20, Head: &follow}, {Seq: 40, Revision: 40, Head: &replay}}
		}, 3, listenerwire.CatchupResolutionPair, 10, old},
		{"row 4: excluded birth pair old35 (24d)", func(r *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			r.ContextRetirementPair = &native.ContextRetirementPair{Seq: 35, Stream: old}
			witness(r, 35, stream(t, "unreached"))
			later(e, 40)
		}, 4, listenerwire.CatchupResolutionPair, 40, current},
		{"row 4: excluded witness (24e1)", func(r *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			witness(r, 35, old)
			later(e, 40)
		}, 4, listenerwire.CatchupResolutionPair, 40, current},
		{"row 4: rt33 (24e2)", func(r *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			witness(r, 35, old)
			later(e, 40)
		}, 4, listenerwire.CatchupResolutionPair, 40, current},
		{"row 5 way 1: expired above 33", func(r *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			witness(r, 35, old)
			e.FirstSeq = 35
		}, 5, listenerwire.CatchupResolutionUnknown, 0, ""},
		{"row 5 way 2: an excluded birth pair with no witness", func(r *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, _ *contextstate.Evidence) {
			r.ContextRetirementPair = &native.ContextRetirementPair{Seq: 35, Stream: old}
		}, 5, listenerwire.CatchupResolutionUnknown, 0, ""},
		{"row 5 way 2: an unreached birth pair with no witness", func(r *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, _ *contextstate.Evidence) {
			r.ContextRetirementPair = &native.ContextRetirementPair{Seq: 35, Stream: stream(t, "archive")}
		}, 5, listenerwire.CatchupResolutionUnknown, 0, ""},
		{"row 5 way 3: archive of an earlier identity", func(r *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, _ *contextstate.Evidence) {
			r.ContextRetirementPair = &native.ContextRetirementPair{Seq: 35, Stream: stream(t, "archive")}
			witness(r, 35, r.Stream)
		}, 5, listenerwire.CatchupResolutionUnknown, 0, ""},
		{"row 5 way 1: the first sequence 35 over a carrying record above B (28)", func(r *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			witness(r, 35, old)
			later(e, 40)
			e.FirstSeq = 35
		}, 5, listenerwire.CatchupResolutionUnknown, 0, ""},
		{"row 5 refused: retained later record above B", func(r *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			r.ContextRetirementPair = &native.ContextRetirementPair{Seq: 35, Stream: old}
			own(e, 40)
		}, 3, listenerwire.CatchupResolutionPair, 40, current},
		{"row 4: a record at the first sequence stored 72h - S - 1s before the clock (28)", func(r *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			witness(r, 35, old)
			later(e, 40)
			e.FirstRecordTime = storedBefore(72*time.Hour - contracts.ClockSkewBound - time.Second)
		}, 4, listenerwire.CatchupResolutionPair, 40, current},
		{"row 6: a record at the first sequence stored 72h - S + 1s before the clock (28)", func(r *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			witness(r, 35, old)
			later(e, 40)
			e.FirstRecordTime = storedBefore(72*time.Hour - contracts.ClockSkewBound + time.Second)
		}, 6, listenerwire.CatchupResolutionUnavailable, 0, ""},
		{"row 6: no record at the first sequence (28)", func(r *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			witness(r, 35, old)
			later(e, 40)
			e.FirstRecordTime = nil
		}, 6, listenerwire.CatchupResolutionUnavailable, 0, ""},
		{"row 5 way 4: the source's first current record above the own revision (12, 28)", func(_ *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			e.FirstSeq, e.SourceFirstRevision = 50, 13
		}, 5, listenerwire.CatchupResolutionUnknown, 0, ""},
		{"row 6: a source with no current record (28)", func(_ *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			e.FirstSeq, e.SourceFirstRevision = 50, 0
		}, 6, listenerwire.CatchupResolutionUnavailable, 0, ""},
		{"row 6: the source's first current record at the own revision", func(_ *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			e.FirstSeq, e.SourceFirstRevision = 50, 12
		}, 6, listenerwire.CatchupResolutionUnavailable, 0, ""},
		{"row 6: an earlier-epoch first record of the source above the own revision (36)", func(_ *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			first, err := contextstate.SourceFirst(&countingRecords{records: []contextstate.Record{otherRecord(50, 14, false)}}, 50)
			if err != nil {
				t.Fatal(err)
			}
			e.FirstSeq, e.SourceFirstRevision = 50, first
		}, 6, listenerwire.CatchupResolutionUnavailable, 0, ""},
		{"row 5 way 4: the source's first current record after an earlier-epoch one (36)", func(_ *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			first, err := contextstate.SourceFirst(&countingRecords{records: []contextstate.Record{otherRecord(50, 14, false), otherRecord(51, 13, true)}}, 50)
			if err != nil {
				t.Fatal(err)
			}
			e.FirstSeq, e.SourceFirstRevision = 50, first
		}, 5, listenerwire.CatchupResolutionUnknown, 0, ""},
		{"row 6: a head that carries lost, with neither a witness nor a birth pair", func(_ *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			e.Head.Lost = listenerwire.CatchupLostKept
			e.FirstSeq, e.SourceFirstRevision = 50, 13
		}, 6, listenerwire.CatchupResolutionUnavailable, 0, ""},
		{"row 6: a retained retirement record carries the registration (12, fourth run)", func(_ *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			e.Head.Status, e.Head.StatusBefore = listenerwire.CatchupStatusRetired, listenerwire.CatchupStatusRegistered
			e.Head.Change = listenerwire.CatchupHeadChange{ID: strings.Repeat("b", 32), Identity: listenerwire.CatchupHeadIdentity{Origin: "context-records-1"}, Kind: listenerwire.CatchupChangeRetirement, Topics: []listenerwire.CatchupHeadTouch{}}
			retirement := *e.Head
			e.Records = []listenerwire.CatchupResolutionRecord{{Seq: 52, Revision: 14, Head: &retirement}}
			e.FirstSeq = 50
		}, 6, listenerwire.CatchupResolutionUnavailable, 0, ""},
		{"row 6: not landed, with no current record in the source (24d before the re-landed record)", func(_ *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			e.Landed = false
		}, 6, listenerwire.CatchupResolutionUnavailable, 0, ""},
		{"row 6: head revision read again differs", func(_ *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			e.Again.HeadRevision++
		}, 6, listenerwire.CatchupResolutionUnavailable, 0, ""},
		{"row 6: identity read again differs", func(_ *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			e.Again.Notifications = "later"
		}, 6, listenerwire.CatchupResolutionUnavailable, 0, ""},
		{"row 6: generation read again differs", func(_ *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			e.Again.Generation = "later"
		}, 6, listenerwire.CatchupResolutionUnavailable, 0, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := headValue()
			e := evidence(h)
			r, i := h.Registration, h.Registration.Identity
			c.edit(&r, &i, &e)
			want := listenerwire.CatchupResolutionResult{Outcome: c.outcome, Row: c.row}
			if c.seq != 0 {
				want.Pair = &native.ContextRetirementPair{Seq: c.seq, Stream: c.stream}
			}
			assertResolution(t, contextstate.ResolveRegistration(r, i, e), want)
		})
	}
}

type countingRecords struct {
	records    []contextstate.Record
	calls      int
	read       []uint64
	first      *time.Time
	firstErr   error
	firstCalls int
}

func (c *countingRecords) Next(from uint64) (contextstate.Record, bool, error) {
	c.calls++
	for _, r := range c.records {
		if r.Seq >= from {
			if !slices.Contains(c.read, r.Seq) {
				c.read = append(c.read, r.Seq)
			}
			return r, true, nil
		}
	}
	return contextstate.Record{}, false, nil
}

func (c *countingRecords) FirstRecordTime() (*time.Time, error) {
	c.firstCalls++
	return c.first, c.firstErr
}

func current(r listenerwire.CatchupResolutionRecord) contextstate.Record {
	return contextstate.Record{CatchupResolutionRecord: r, Current: true}
}

// corruptRecord is a record whose body does not decode: every read of it gives unavailable, so a
// case that answers otherwise never read it.
func corruptRecord(seq uint64) contextstate.Record {
	return current(listenerwire.CatchupResolutionRecord{Seq: seq, Revision: 15, Corrupt: true})
}

// otherRecord is a record of a registration whose identity names another bucket generation, stored
// through a current epoch or, where current is false, before the bucket's latest restore.
func otherRecord(seq, revision uint64, isCurrent bool) contextstate.Record {
	h := headValue()
	h.Registration.Identity = listenerwire.CatchupHeadIdentity{Origin: "context-records-0", Revision: new(revision)}
	h.Change.Identity = h.Registration.Identity
	return contextstate.Record{CatchupResolutionRecord: listenerwire.CatchupResolutionRecord{Seq: seq, Revision: revision, Head: &h}, Current: isCurrent}
}

func TestResolveRegistrationReadsOnlyTheRecordsItsRowsReach(t *testing.T) {
	old, now := stream(t, "old"), stream(t, "new")
	own := func(seq uint64) contextstate.Record {
		h := headValue()
		h.Registration.Identity.Revision, h.Change.Identity.Revision = nil, nil
		return current(listenerwire.CatchupResolutionRecord{Seq: seq, Revision: 12, Head: &h})
	}
	carrying := func(seq, revision uint64) contextstate.Record {
		h := headValue()
		return current(listenerwire.CatchupResolutionRecord{Seq: seq, Revision: revision, Head: &h})
	}
	birth := func(r *listenerwire.CatchupHeadRegistration, seq uint64, s string) {
		r.ContextRetirementPair = &native.ContextRetirementPair{Seq: seq, Stream: s}
	}
	witness := func(r *listenerwire.CatchupHeadRegistration, seq uint64, s string) {
		r.Witness = &listenerwire.CatchupHeadWitness{Identity: r.Identity, ContextRetirementPair: native.ContextRetirementPair{Seq: seq, Stream: s}}
	}
	pairAt := func(row, seq uint64, s string) listenerwire.CatchupResolutionResult {
		return listenerwire.CatchupResolutionResult{Outcome: listenerwire.CatchupResolutionPair, Row: row, Pair: &native.ContextRetirementPair{Seq: seq, Stream: s}}
	}
	unknown := listenerwire.CatchupResolutionResult{Outcome: listenerwire.CatchupResolutionUnknown, Row: 5}
	cases := []struct {
		name    string
		edit    func(*listenerwire.CatchupHeadRegistration)
		records []contextstate.Record
		want    listenerwire.CatchupResolutionResult
		read    []uint64
	}{
		{"row 1: a confirmed registration reads no record", func(r *listenerwire.CatchupHeadRegistration) {
			birth(r, 30, old)
			witness(r, 30, old)
		}, []contextstate.Record{carrying(40, 14), corruptRecord(41)}, pairAt(1, 30, old), nil},
		{"row 2: an included birth pair reads no record", func(r *listenerwire.CatchupHeadRegistration) {
			birth(r, 30, old)
		}, []contextstate.Record{carrying(40, 14), corruptRecord(41)}, pairAt(2, 30, old), nil},
		{"row 3's scan ends at the own record", func(*listenerwire.CatchupHeadRegistration) {},
			[]contextstate.Record{own(40), carrying(41, 14), corruptRecord(42)}, pairAt(3, 40, now), []uint64{40}},
		{"row 3's scan ends at the first current record above the own revision", func(r *listenerwire.CatchupHeadRegistration) {
			birth(r, 35, old)
		}, []contextstate.Record{carrying(40, 14), corruptRecord(41)}, unknown, []uint64{40}},
		{"row 4's scan ends at the first carrying record above B", func(r *listenerwire.CatchupHeadRegistration) {
			witness(r, 35, old)
		}, []contextstate.Record{otherRecord(36, 13, true), carrying(40, 14), corruptRecord(41)}, pairAt(4, 40, now), []uint64{36, 40}},
		{"row 3's scan reads past a record from before the bucket's restore", func(*listenerwire.CatchupHeadRegistration) {},
			[]contextstate.Record{otherRecord(36, 14, false), own(40), corruptRecord(41)}, pairAt(3, 40, now), []uint64{36, 40}},
		{"row 5 takes no record from before the bucket's restore as the own record's departure", func(r *listenerwire.CatchupHeadRegistration) {
			birth(r, 35, old)
		}, []contextstate.Record{otherRecord(36, 14, false), own(40), corruptRecord(41)}, pairAt(3, 40, now), []uint64{36, 40}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := headValue()
			r := h.Registration
			c.edit(&r)
			ev := evidence(h)
			records := &countingRecords{records: c.records, first: ev.FirstRecordTime}
			assertResolution(t, contextstate.ResolveRegistrationFrom(r, r.Identity, ev, records), c.want)
			if c.read == nil && records.calls != 0 {
				t.Fatalf("read the head subject %d times, want no read", records.calls)
			}
			if !slices.Equal(records.read, c.read) {
				t.Fatalf("read the records %v, want %v", records.read, c.read)
			}
			wantFirst := 0
			if c.want.Row == 4 {
				wantFirst = 1
			}
			if records.firstCalls != wantFirst {
				t.Fatalf("read the stream's first-record time %d times, want %d", records.firstCalls, wantFirst)
			}
		})
	}
}

func TestResolveRegistrationRequiresTheRow4FirstRecordTime(t *testing.T) {
	h := headValue()
	h.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: h.Registration.Identity, ContextRetirementPair: native.ContextRetirementPair{Seq: 35, Stream: stream(t, "old")}}
	ev := evidence(h)
	carrying := current(listenerwire.CatchupResolutionRecord{Seq: 40, Revision: 14, Head: &h})
	for _, c := range []struct {
		name  string
		first *time.Time
		err   error
		row   uint64
	}{
		{"missing", nil, nil, 6},
		{"expired", storedBefore(72 * time.Hour), nil, 6},
		{"failed", nil, errors.New("first-record get unavailable"), 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			records := &countingRecords{records: []contextstate.Record{carrying}, first: c.first, firstErr: c.err}
			want := listenerwire.CatchupResolutionResult{Outcome: listenerwire.CatchupResolutionUnavailable, Row: c.row}
			assertResolution(t, contextstate.ResolveRegistrationFrom(h.Registration, h.Registration.Identity, ev, records), want)
			if records.firstCalls != 1 {
				t.Fatalf("read the row-4 first-record time %d times, want once", records.firstCalls)
			}
		})
	}
	t.Run("the first sequence above the excluded pair", func(t *testing.T) {
		ev.FirstSeq = 35
		records := &countingRecords{records: []contextstate.Record{carrying}, firstErr: errors.New("first-record get unavailable")}
		assertResolution(t, contextstate.ResolveRegistrationFrom(h.Registration, h.Registration.Identity, ev, records), listenerwire.CatchupResolutionResult{Outcome: listenerwire.CatchupResolutionUnknown, Row: 5})
		if records.firstCalls != 0 {
			t.Fatalf("read the first-record time %d times after the first sequence proved unknown, want no read", records.firstCalls)
		}
	})
}

func TestChangePairReadsToTheChangesOwnRecord(t *testing.T) {
	retired := headValue()
	retired.Status, retired.StatusBefore = listenerwire.CatchupStatusRetired, listenerwire.CatchupStatusRegistered
	retired.Change = listenerwire.CatchupHeadChange{ID: strings.Repeat("b", 32), Identity: listenerwire.CatchupHeadIdentity{Origin: "context-records-1", Revision: new(uint64(15))}, Kind: listenerwire.CatchupChangeRetirement, Topics: []listenerwire.CatchupHeadTouch{}}
	ev := evidence(retired)
	ev.HeadRevision, ev.Again.HeadRevision = 16, 16
	record := func(seq, revision uint64, own bool) contextstate.Record {
		h := retired
		if own {
			h.Change.Identity.Revision = nil
		}
		return current(listenerwire.CatchupResolutionRecord{Seq: seq, Revision: revision, Head: &h})
	}
	registration := headValue()
	cases := []struct {
		name     string
		records  []contextstate.Record
		retained bool
		failed   bool
		read     []uint64
	}{
		{"the own record", []contextstate.Record{current(listenerwire.CatchupResolutionRecord{Seq: 40, Revision: 14, Head: &registration}), record(44, 15, true), corruptRecord(45)}, true, false, []uint64{40, 44}},
		{"a current record above its revision", []contextstate.Record{record(46, 16, false), corruptRecord(47)}, false, false, []uint64{46}},
		{"a record from before the bucket's restore", []contextstate.Record{otherRecord(44, 17, false), record(45, 15, true), corruptRecord(46)}, true, false, []uint64{44, 45}},
		{"a corrupt record before it", []contextstate.Record{corruptRecord(43), record(44, 15, true)}, false, true, []uint64{43}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			records := &countingRecords{records: c.records}
			got, retained, err := contextstate.ChangePair(ev, records)
			if (err != nil) != c.failed || retained != c.retained {
				t.Fatalf("ChangePair = %+v, retained %v, %v; want retained %v, failed %v", got, retained, err, c.retained, c.failed)
			}
			if c.retained && got != (native.ContextRetirementPair{Seq: c.read[len(c.read)-1], Stream: stream(t, "new")}) {
				t.Fatalf("ChangePair = %+v, want the own record %d under the identity now", got, c.read[len(c.read)-1])
			}
			if !slices.Equal(records.read, c.read) {
				t.Fatalf("read the records %v, want %v", records.read, c.read)
			}
		})
	}
}
