//go:build natslive

package catchup_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func classificationInput(t testing.TB) catchup.ClassInput {
	t.Helper()
	s, err := native.RegistrationStream("notifications")
	if err != nil {
		t.Fatal(err)
	}
	identity := listenerwire.CatchupHeadIdentity{Origin: "generation", Revision: new(uint64(10))}
	h := &listenerwire.CatchupContextHead{Status: listenerwire.CatchupStatusRegistered, StatusBefore: listenerwire.CatchupStatusUnknown,
		Registration: listenerwire.CatchupHeadRegistration{ID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Identity: identity, ContextRetirementPair: &native.ContextRetirementPair{Seq: 20, Stream: s}, Accepted: []string{}, Watermark: listenerwire.CatchupHeadWatermark{MailboxStreamID: "mailboxes", ContextWatermark: native.ContextWatermark{Seq: 8, At: time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)}}}, Follows: []string{},
		Change: listenerwire.CatchupHeadChange{ID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Identity: identity, Kind: listenerwire.CatchupChangeRegistration, Topics: []listenerwire.CatchupHeadTouch{}}, Parts: 1}
	h.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: identity, ContextRetirementPair: native.ContextRetirementPair{Seq: 20, Stream: s}}
	stored := time.Date(2026, 12, 22, 11, 0, 0, 0, time.UTC)
	return catchup.ClassInput{Evidence: contextstate.Evidence{Head: h, HeadRevision: 12, Generation: "generation", Landed: true, History: listenerwire.CatchupResolutionHistory{Identity: "notifications"}, HistoryRead: true, RecordsRead: true, FirstSeq: 1,
		FirstRecordTime: &stored, Clock: stored.Add(time.Hour), SkewMs: uint64(contracts.ClockSkewBound.Milliseconds()),
		Again: listenerwire.CatchupResolutionAgain{HeadRevision: 12, Generation: "generation", Notifications: "notifications"}}}
}

func retireClass(in *catchup.ClassInput, retained bool) {
	h := in.Evidence.Head
	h.Status, h.StatusBefore = listenerwire.CatchupStatusRetired, listenerwire.CatchupStatusRegistered
	h.Change.Kind, h.Change.ID, h.Change.Identity.Revision = listenerwire.CatchupChangeRetirement, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", new(uint64(11))
	if retained {
		v := *h
		v.Change.Identity.Revision = nil
		in.Evidence.Records = append(in.Evidence.Records, listenerwire.CatchupResolutionRecord{Seq: 30, Revision: 11, Head: &v})
	}
}

func TestClassifyDecidesEachRow(t *testing.T) {
	type row struct {
		name       string
		edit       func(*catchup.ClassInput)
		kind       catchup.ClassKind
		row        int
		confirms   bool
		resolution uint64
		pair       uint64
	}
	unknown := func(in *catchup.ClassInput) {
		in.Evidence.Head.Registration.Witness = nil
		in.Evidence.Head.Registration.ContextRetirementPair = &native.ContextRetirementPair{Seq: in.Evidence.Head.Registration.Seq, Stream: resolutionStream(t, "archive")}
	}
	unconfirmed := func(in *catchup.ClassInput) {
		in.Evidence.Head.Registration.Witness = nil
		in.Evidence.Head.Registration.ContextRetirementPair = nil
	}
	excluded := func(in *catchup.ClassInput) {
		in.Evidence.History.Identity, in.Evidence.Again.Notifications = "restored", "restored"
		in.Evidence.History.Restores = []listenerwire.CatchupRecoveryRecord{{RecoveryID: "test-written-classification", PreviousStreamID: "notifications", StreamID: "restored", RestoredThrough: 19}}
		v := *in.Evidence.Head
		in.Evidence.Records = []listenerwire.CatchupResolutionRecord{{Seq: 25, Revision: 12, Head: &v}}
	}
	rows := []row{
		{"row 1: a read failed", func(in *catchup.ClassInput) { in.Failed = true }, catchup.ClassUnavailable, 1, false, 0, 0},
		{"row 1: lost head, history not read (25i)", func(in *catchup.ClassInput) { in.Evidence.Head.Lost = "kept"; in.Evidence.HistoryRead = false }, catchup.ClassUnavailable, 1, false, 0, 0},
		{"row 1: generation read again differs", func(in *catchup.ClassInput) { in.Evidence.Again.Generation = "later" }, catchup.ClassUnavailable, 1, false, 0, 0},
		{"row 1: not landed", func(in *catchup.ClassInput) { in.Evidence.Landed = false }, catchup.ClassUnavailable, 1, false, 0, 0},
		{"row 1: resolver unavailable, registered", func(in *catchup.ClassInput) {
			in.Evidence.Head.Registration.Witness.Identity.Revision = new(uint64(99))
		}, catchup.ClassUnavailable, 1, false, 0, 0},
		{"row 1: resolver unavailable, retirement", func(in *catchup.ClassInput) {
			retireClass(in, true)
			in.Evidence.Head.Registration.Witness.Identity.Revision = new(uint64(99))
		}, catchup.ClassUnavailable, 1, false, 0, 0},
		{"row 1: the retirement's own record read failed", func(in *catchup.ClassInput) { retireClass(in, true); in.Evidence.RecordsRead = false }, catchup.ClassUnavailable, 1, false, 1, 0},
		{"row 2: lost registered head (17)", func(in *catchup.ClassInput) {
			in.Evidence.Head.Lost = "kept"
			in.Evidence.Head.Registration.Identity.Origin = "invalid identity"
		}, catchup.ClassUnknown, 2, false, 0, 0},
		{"row 2: lost retirement", func(in *catchup.ClassInput) { retireClass(in, true); in.Evidence.Head.Lost = "stale" }, catchup.ClassUnknown, 2, false, 0, 0},
		{"row 3: no value", func(in *catchup.ClassInput) { in.Evidence.Head = nil }, catchup.ClassUnknown, 3, false, 0, 0},
		{"row 3: delete marker", func(in *catchup.ClassInput) {
			in.Evidence.Head = nil
			in.Evidence.HeadRevision = 13
			in.Evidence.Again.HeadRevision = 13
		}, catchup.ClassUnknown, 3, false, 0, 0},
		{"row 3: creation record", func(in *catchup.ClassInput) {
			in.Evidence.Head = nil
			in.Creation = &listenerwire.CatchupContextCreation{Create: true}
		}, catchup.ClassUnknown, 3, false, 0, 0},
		{"row 3: creation record with collect", func(in *catchup.ClassInput) {
			in.Evidence.Head = nil
			in.Creation = &listenerwire.CatchupContextCreation{Create: true, Collect: &listenerwire.CatchupHeadCollect{Keys: 2}}
		}, catchup.ClassUnknown, 3, false, 0, 0},
		{"row 4: registered head, resolver unknown", unknown, catchup.ClassUnknown, 4, false, 5, 0},
		{"row 4: retirement, resolver unknown (25g)", func(in *catchup.ClassInput) { retireClass(in, true); unknown(in) }, catchup.ClassUnknown, 4, false, 5, 0},
		{"row 4: retirement over a registration that resolves unknown by the fourth way", func(in *catchup.ClassInput) {
			retireClass(in, false)
			unconfirmed(in)
			in.Evidence.SourceFirstRevision = 13
		}, catchup.ClassUnknown, 4, false, 5, 0},
		{"row 6: retirement whose own record left (25g)", func(in *catchup.ClassInput) { retireClass(in, false) }, catchup.ClassUnknown, 6, false, 1, 0},
		{"row 7: retirement, row-1 pair", func(in *catchup.ClassInput) { retireClass(in, true) }, catchup.ClassRetired, 7, false, 1, 30},
		{"row 7: retirement, row-4 pair", func(in *catchup.ClassInput) {
			excluded(in)
			in.Evidence.Records = nil
			retireClass(in, true)
		}, catchup.ClassRetired, 7, false, 4, 30},
		{"row 8: registration, row-1 pair", func(_ *catchup.ClassInput) {}, catchup.ClassRegistered, 8, false, 1, 20},
		{"row 8: follow, row-4 pair", func(in *catchup.ClassInput) {
			excluded(in)
			in.Evidence.Head.Change.Kind = listenerwire.CatchupChangeFollow
			in.Evidence.Head.Change.Identity.Revision = new(uint64(11))
		}, catchup.ClassRegistered, 8, true, 4, 25},
		{"row 4: registration with neither a witness nor a birth pair whose own record left", func(in *catchup.ClassInput) {
			unconfirmed(in)
			in.Evidence.SourceFirstRevision = 13
		}, catchup.ClassUnknown, 4, false, 5, 0},
		{"row 1: registration with neither a witness nor a birth pair, and a source with no current record", unconfirmed, catchup.ClassUnavailable, 1, false, 6, 0},
		{"row 8: registration own record", func(in *catchup.ClassInput) {
			unconfirmed(in)
			h := *in.Evidence.Head
			h.Registration.Identity.Revision, h.Change.Identity.Revision = nil, nil
			in.Evidence.Records = []listenerwire.CatchupResolutionRecord{{Seq: 20, Revision: 10, Head: &h}}
		}, catchup.ClassRegistered, 8, true, 3, 20},
	}
	for _, c := range rows {
		t.Run(c.name, func(t *testing.T) {
			in := classificationInput(t)
			c.edit(&in)
			records := &countedRecords{Records: contextstate.RecordsOf(in.Evidence)}
			in.Records = records
			got := catchup.Classify(in)
			if got.Kind != c.kind || got.Row != c.row || got.Confirms() != c.confirms {
				t.Fatalf("class = %+v, confirms %v; want kind %v row %d confirms %v", got, got.Confirms(), c.kind, c.row, c.confirms)
			}
			if got.Resolution.Row != c.resolution {
				t.Fatalf("resolution row = %d, want %d", got.Resolution.Row, c.resolution)
			}
			if c.row == 2 && !reflect.DeepEqual(got.Resolution, contextstate.Resolution{}) {
				t.Fatalf("lost head ran the resolver: %+v", got.Resolution)
			}
			if got.Pair.Seq != c.pair {
				t.Fatalf("class pair = %+v, want sequence %d", got.Pair, c.pair)
			}
			if got.Kind == catchup.ClassRegistered && (got.Change != in.Evidence.Head.Registration.ID || got.Watermark != in.Evidence.Head.Registration.Watermark) {
				t.Fatalf("class lost the registration's change or captured triple: %+v", got)
			}
			if (c.row == 2 || c.row == 3 || c.row == 8 && c.resolution == 1) && records.calls != 0 {
				t.Fatalf("read the head subject %d times, want no read", records.calls)
			}
		})
	}
}

// countedRecords counts the reads of the head subject a classification makes.
type countedRecords struct {
	contextstate.Records
	calls int
}

func (c *countedRecords) Next(from uint64) (contextstate.Record, bool, error) {
	c.calls++
	return c.Records.Next(from)
}

func resolutionStream(t testing.TB, identity string) string {
	t.Helper()
	s, err := native.RegistrationStream(identity)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
