package controller

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/notify/rolestandin"
)

func TestProbeReadsWhoHoldsTheControllersRole(t *testing.T) {
	for _, tc := range []struct {
		name   string
		holder notify.Holder
		err    error
		want   Liveness
	}{
		{name: "the session holds the role", holder: notify.Holder{Session: "ses_ctl", State: notify.StateLive}, want: Live},
		{name: "the session holds the role and is unresponsive", holder: notify.Holder{Session: "ses_ctl", State: notify.StateUnresponsive}, want: Unknown},
		{name: "the session is given up", holder: notify.Holder{Session: "ses_ctl", State: "gone", Gone: true}, want: Gone},
		{name: "another session holds the role", holder: notify.Holder{Session: "ses_other", State: notify.StateLive}, want: Gone},
		{name: "nobody holds the role", want: Gone},
		{name: "no answer", err: errors.New("no answer"), want: Unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var asked string
			prober := NewProber(ProberOptions{Project: "demo", Log: slog.New(slog.DiscardHandler),
				RoleHolder: func(_ context.Context, role string) (notify.Holder, error) {
					asked = role
					return tc.holder, tc.err
				}})
			if got := prober.Probe(context.Background(), "ses_ctl"); got != tc.want {
				t.Errorf("Probe = %s, want %s", got, tc.want)
			}
			if asked != "legion-demo-controller" {
				t.Errorf("the probe asked for %q, want the controller's role", asked)
			}
		})
	}
}

func TestARoleServiceThatDecidesNothingNeverSaysThatTheControllerIsGone(t *testing.T) {
	service := rolestandin.New(t, "demo", rolestandin.Delivers("ses_ctl", 7))
	prober := NewProber(ProberOptions{Project: "demo", Log: slog.New(slog.DiscardHandler), RoleHolder: service.Client().RoleHolder})
	want := func(when string, state Liveness) {
		t.Helper()
		if got := prober.Probe(t.Context(), "ses_ctl"); got != state {
			t.Errorf("Probe = %s %s, want %s", got, when, state)
		}
	}
	want("while nobody holds the role", Gone)
	service.Holds("legion-demo-controller", "ses_ctl", notify.StateLive, 7)
	want("while it holds the role", Live)
	for _, lease := range []native.RoleLeaseRead{{Result: native.LeaseResultUnavailable, RetryAfterMs: 1000}, {Result: native.LeaseResultNotAllowed}} {
		service.AnswersEachQuestion(&lease)
		want("after the answer "+string(lease.Result), Unknown)
	}
	for _, broken := range []rolestandin.Reply{{Unheard: true}, {Code: http.StatusInternalServerError}, {Code: http.StatusBadRequest}} {
		service.BreaksEachQuestion(broken)
		want(fmt.Sprintf("after the broken answer %+v", broken), Unknown)
	}
	service.Mute(true)
	want("without an answer", Unknown)
}
