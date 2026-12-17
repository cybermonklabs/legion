package proxy

import (
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/hold/holdtest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// TestCarryHoldLogsEveryKindThatDecidesNothing: carryHold leaves a carried call alone whenever the
// gate's verdict decides nothing, but it logs that read, as a failed read is logged. A served
// person logs nothing. Dispatch refusing the broker's own account (hold.BrokerRefused), which a
// verdict now reports apart from hold.Uncheckable, leaves the call alone and is logged.
//
// The fault: logging only hold.DeadlinePassed and hold.Uncheckable; the broker-refused carried
// call passes with no line, and the test fails naming the missing record.
func TestCarryHoldLogsEveryKindThatDecidesNothing(t *testing.T) {
	const operator = "ada@example.com"
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{operator: projectaccess.MemberFull})
	for _, row := range []struct {
		name    string
		account projectaccesstest.StaticAccount
		logged  bool
	}{
		{"a served person", dispatch.Account, false},
		{"Dispatch refusing the broker's own account", projectaccesstest.StaticAccount("not-the-broker"), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			client := projectaccess.New(dispatch.URL, row.account, nil)
			gate := hold.New(hold.Config{Access: client, Now: time.Now})
			var records logtest.Recorder
			s := &Server{hold: gate, log: slog.New(&records)}
			if cut := s.carryHold(t.Context(), operator); cut != nil {
				t.Fatalf("carryHold(%s) = %+v; want nil, the call left alone", operator, cut)
			}
			lines := 0
			for _, r := range records.Records() {
				if r.Message == holdUnreadable {
					lines++
				}
			}
			switch {
			case row.logged && lines != 1:
				t.Fatalf("carryHold(%s) logged %q %d times; want 1", operator, holdUnreadable, lines)
			case !row.logged && lines != 0:
				t.Fatalf("carryHold(%s) logged %q %d times; want none, the person is served", operator, holdUnreadable, lines)
			}
		})
	}
}

// The words the gate gives a person the entitlement view refuses, and one it cannot tell of, for
// the view's reason unreadReason.
const (
	unreadReason       = "the roster groups have not been read yet"
	adaNotEntitled     = "ada@example.com is not entitled: no roster group of this deployment lists them, or their membership has ended"
	adaEntitlementRead = "whether ada@example.com is entitled cannot be read: " + unreadReason
)

// linesOf counts the records of records under message.
func linesOf(records *logtest.Recorder, message string) int {
	n := 0
	for _, r := range records.Records() {
		if r.Message == message {
			n++
		}
	}
	return n
}

// TestCarryHoldEndsANotEntitledPersonsCallAndLeavesAnUndecidedOne: the airlock's watch of a
// carried call, on a gate over the entitlement view alone, cuts the call of a person the view does
// not entitle 403 NOT_ENTITLED in the gate's words, logging nothing, since the view decided; and
// leaves the call of a person the view cannot tell of to the reads after it, with one ERROR line
// that the view could not say, as a read that failed is left and logged. A person the view
// entitles is left with no line.
//
// The faults: carryHold leaving a NotEntitled call alone (the first row is nil); cutting an
// EntitlementUnknown call as DeadlinePassed's is cut (the second row is a cut).
func TestCarryHoldEndsANotEntitledPersonsCallAndLeavesAnUndecidedOne(t *testing.T) {
	const operator = "ada@example.com"
	for _, row := range []struct {
		name   string
		set    func(*holdtest.View)
		cut    *cutCall
		logged int
	}{
		{"a person the view entitles", func(*holdtest.View) {}, nil, 0},
		{"a person the view does not entitle", func(v *holdtest.View) { v.NotEntitled(operator) }, &cutCall{http.StatusForbidden, hold.CodeNotEntitled, adaNotEntitled}, 0},
		{"a person the view cannot tell of", func(v *holdtest.View) { v.Unknown(operator, unreadReason) }, nil, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			view := &holdtest.View{}
			row.set(view)
			var records logtest.Recorder
			s := &Server{hold: hold.New(hold.Config{Entitlement: view}), log: slog.New(&records)}
			cut := s.carryHold(t.Context(), operator)
			switch {
			case row.cut == nil && cut != nil:
				t.Fatalf("carryHold(%s) = %+v; want nil, the call left alone", operator, cut)
			case row.cut != nil && (cut == nil || *cut != *row.cut):
				t.Fatalf("carryHold(%s) = %+v; want the cut %+v", operator, cut, row.cut)
			}
			if got := linesOf(&records, entitlementUnreadable); got != row.logged {
				t.Fatalf("carryHold(%s) logged %q %d times; want %d", operator, entitlementUnreadable, got, row.logged)
			}
			if got := linesOf(&records, holdUnreadable); got != 0 {
				t.Fatalf("carryHold(%s) logged %q %d times; want none: Dispatch was not asked", operator, holdUnreadable, got)
			}
		})
	}
}

// TestHoldRefusalOfANewRequestAnswersTheEntitlementView: a new request of a person the view does not
// entitle is refused 403 NOT_ENTITLED in the gate's words and logs nothing, since the view decided;
// one of a person the view cannot tell of is refused 503 ENTITLEMENT_UNCHECKABLE carrying the
// view's reason, with one ERROR line; a person the view entitles is served with no line.
//
// The fault: holdRefusal logging every kind but Served and Held (the first row logs a line).
func TestHoldRefusalOfANewRequestAnswersTheEntitlementView(t *testing.T) {
	const operator = "ada@example.com"
	for _, row := range []struct {
		name   string
		set    func(*holdtest.View)
		status int
		code   string
		words  string
		logged int
	}{
		{"a person the view entitles", func(*holdtest.View) {}, 0, "", "", 0},
		{"a person the view does not entitle", func(v *holdtest.View) { v.NotEntitled(operator) }, http.StatusForbidden, "NOT_ENTITLED", adaNotEntitled, 0},
		{"a person the view cannot tell of", func(v *holdtest.View) { v.Unknown(operator, unreadReason) }, http.StatusServiceUnavailable, "ENTITLEMENT_UNCHECKABLE", adaEntitlementRead, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			view := &holdtest.View{}
			row.set(view)
			var records logtest.Recorder
			s := &Server{hold: hold.New(hold.Config{Entitlement: view}), log: slog.New(&records)}
			if status, code, words := s.holdRefusal(t.Context(), operator); status != row.status || code != row.code || words != row.words {
				t.Fatalf("holdRefusal(%s) = %d %q %q; want %d %q %q", operator, status, code, words, row.status, row.code, row.words)
			}
			if got := len(records.Records()); got != row.logged {
				t.Fatalf("holdRefusal(%s) logged %d lines; want %d", operator, got, row.logged)
			}
			if row.logged > 0 && linesOf(&records, entitlementUnreadable) != row.logged {
				t.Fatalf("holdRefusal(%s) logged no %q line", operator, entitlementUnreadable)
			}
		})
	}
}
