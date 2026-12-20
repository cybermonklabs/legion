//go:build natslive

package contextstate_test

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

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
		Registration: listenerwire.CatchupHeadRegistration{ID: strings.Repeat("a", 32), Identity: identity, Accepted: []string{}, Watermark: listenerwire.CatchupHeadWatermark{MailboxStreamID: "mailboxes-1", Seq: 8, At: time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)}},
		Follows:      []string{}, Change: listenerwire.CatchupHeadChange{ID: strings.Repeat("a", 32), Identity: identity, Kind: listenerwire.CatchupChangeRegistration, Topics: []listenerwire.CatchupHeadTouch{}}, Parts: 1,
	}
}

func evidence(h listenerwire.CatchupContextHead) contextstate.Evidence {
	return contextstate.Evidence{Head: &h, HeadRevision: 14, Generation: "context-records-1", Landed: true,
		History:     listenerwire.CatchupResolutionHistory{Identity: "new", Restores: []listenerwire.CatchupRecoveryRecord{{RecoveryID: "test-written-restore", PreviousStreamID: "old", StreamID: "new", RestoredThrough: 33}}},
		HistoryRead: true, RecordsRead: true, FirstSeq: 34, FirstSeqAgain: 34,
		Again: listenerwire.CatchupResolutionAgain{HeadRevision: 14, Notifications: "new", Generation: "context-records-1"}}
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
	var rows [8]bool
	var ways [3]bool
	for _, entry := range file.Valid {
		t.Run(entry.Name, func(t *testing.T) {
			v, err := listenerwire.DecodeCatchup[listenerwire.CatchupResolutionVector]([]byte(entry.Value))
			if err != nil {
				t.Fatal(err)
			}
			if v.Want.Row > 7 {
				t.Fatalf("unlisted row %d", v.Want.Row)
			}
			rows[v.Want.Row] = true
			for i, prefix := range []string{"row 5 way 1:", "row 5 way 2:", "row 5 way 3:"} {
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
		t.Fatalf("resolution = %+v (%s), want %+v", got.CatchupResolutionResult, got.Cause, want)
	}
	if got.WritesWitness() != (want.Outcome == listenerwire.CatchupResolutionPair && (want.Row == 3 || want.Row == 4)) {
		t.Errorf("WritesWitness = %v for row %d", got.WritesWitness(), want.Row)
	}
	if got.Fallback() != (want.Outcome == listenerwire.CatchupResolutionPair && want.Row == 6) {
		t.Errorf("Fallback = %v for row %d", got.Fallback(), want.Row)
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
		r.Witness = &listenerwire.CatchupHeadWitness{Identity: r.Identity, Seq: seq, Stream: s}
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
			r.Seq, r.Stream = new(uint64(30)), old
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
			r.Seq, r.Stream = new(uint64(30)), old
			witness(r, 30, old)
			e.FirstSeq, e.FirstSeqAgain = 50, 50
		}, 1, listenerwire.CatchupResolutionPair, 30, old},
		{"row 1: witness after expiry (24d)", func(r *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			r.Seq, r.Stream = new(uint64(35)), old
			witness(r, 40, current)
			e.FirstSeq, e.FirstSeqAgain = 50, 50
		}, 1, listenerwire.CatchupResolutionPair, 40, current},
		{"row 1: witness kept by rt36 (24e2)", func(r *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			witness(r, 35, old)
			e.History.Restores[0].RestoredThrough = 36
		}, 1, listenerwire.CatchupResolutionPair, 35, old},
		{"row 2: included birth pair", func(r *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, _ *contextstate.Evidence) {
			r.Seq, r.Stream = new(uint64(30)), old
		}, 2, listenerwire.CatchupResolutionPair, 30, old},
		{"row 3: own record kept by rt33 (24c second run)", func(_ *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			e.FirstSeq, e.FirstSeqAgain = 30, 30
			own(e, 30)
		}, 3, listenerwire.CatchupResolutionPair, 30, old},
		{"row 3: re-landed own record at new40 (24d second run)", func(_ *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			own(e, 40)
		}, 3, listenerwire.CatchupResolutionPair, 40, current},
		{"row 3: a follow record of the same change id is not the own record", func(_ *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			h := headValue()
			h.Change.Kind = listenerwire.CatchupChangeFollow
			h.Change.Identity.Revision = nil
			e.Records = []listenerwire.CatchupResolutionRecord{{Seq: 39, Revision: 20, Head: &h}}
			own(e, 40)
		}, 3, listenerwire.CatchupResolutionPair, 40, current},
		{"row 4: excluded birth pair old35 (24d)", func(r *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			r.Seq, r.Stream = new(uint64(35)), old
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
			e.FirstSeq, e.FirstSeqAgain = 35, 35
		}, 5, listenerwire.CatchupResolutionUnknown, 0, ""},
		{"row 5 way 2: excluded fallback", func(r *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, _ *contextstate.Evidence) {
			r.Seq, r.Stream = new(uint64(35)), old
		}, 5, listenerwire.CatchupResolutionUnknown, 0, ""},
		{"row 5 way 2: unreached fallback", func(r *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, _ *contextstate.Evidence) {
			r.Seq, r.Stream = new(uint64(35)), stream(t, "archive")
		}, 5, listenerwire.CatchupResolutionUnknown, 0, ""},
		{"row 5 way 3: archive of an earlier identity", func(r *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, _ *contextstate.Evidence) {
			r.Seq, r.Stream = new(uint64(35)), stream(t, "archive")
			witness(r, 35, r.Stream)
		}, 5, listenerwire.CatchupResolutionUnknown, 0, ""},
		{"row 5 way 1: first sequence passes B + 1 during the scan", func(r *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			witness(r, 35, old)
			later(e, 40)
			e.FirstSeqAgain = 35
		}, 5, listenerwire.CatchupResolutionUnknown, 0, ""},
		{"row 5 refused: retained later record above B", func(r *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			r.Seq, r.Stream = new(uint64(35)), old
			own(e, 40)
		}, 3, listenerwire.CatchupResolutionPair, 40, current},
		{"row 6: fallback (12)", func(_ *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			e.FirstSeq, e.FirstSeqAgain = 50, 52
		}, 6, listenerwire.CatchupResolutionPair, 52, current},
		{"row 7: not landed (24d before the re-landed record)", func(_ *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			e.Landed = false
		}, 7, listenerwire.CatchupResolutionUnavailable, 0, ""},
		{"row 7: head revision read again differs", func(_ *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			e.Again.HeadRevision++
		}, 7, listenerwire.CatchupResolutionUnavailable, 0, ""},
		{"row 7: identity read again differs", func(_ *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			e.Again.Notifications = "later"
		}, 7, listenerwire.CatchupResolutionUnavailable, 0, ""},
		{"row 7: generation read again differs", func(_ *listenerwire.CatchupHeadRegistration, _ *listenerwire.CatchupHeadIdentity, e *contextstate.Evidence) {
			e.Again.Generation = "later"
		}, 7, listenerwire.CatchupResolutionUnavailable, 0, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := headValue()
			e := evidence(h)
			r, i := h.Registration, h.Registration.Identity
			c.edit(&r, &i, &e)
			want := listenerwire.CatchupResolutionResult{Outcome: c.outcome, Row: c.row}
			if c.seq != 0 {
				want.Pair = &listenerwire.CatchupHeadPair{Seq: c.seq, Stream: c.stream}
			}
			assertResolution(t, contextstate.ResolveRegistration(r, i, e), want)
		})
	}
}
