package ciphercontrol_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/ciphercontrol"
	"github.com/cybermonklabs/legion/packages/envoy/cipherwire"
	"github.com/cybermonklabs/legion/packages/envoy/roundtrip"
)

func TestOnlyTheLossesOutlastTheCallTimeout(t *testing.T) {
	t.Parallel()
	const callTimeout = 5 * time.Second
	synctest.Test(t, func(t *testing.T) {
		var takes time.Duration
		approver := ciphercontrol.NewApprover("http://broker.example", token("account-token"), &http.Client{Timeout: callTimeout, Transport: roundtrip.Func(func(r *http.Request) (*http.Response, error) {
			select {
			case <-time.After(takes):
				return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Body: http.NoBody}, nil
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		})})
		tell := func() error { return approver.TellLosses(t.Context(), cipherwire.AccessLosses{}) }
		pending := func() error {
			_, err := approver.Pending(t.Context(), "sjawhar")
			return err
		}
		for _, tc := range []struct {
			what        string
			call        func() error
			takes, ends time.Duration
			answered    bool
		}{
			{"the losses, answered in time", tell, ciphercontrol.LossesTimeout - time.Second, ciphercontrol.LossesTimeout - time.Second, true},
			{"the losses, answered too late", tell, ciphercontrol.LossesTimeout + time.Second, ciphercontrol.LossesTimeout, false},
			{"another call", pending, callTimeout + time.Second, callTimeout, false},
		} {
			takes = tc.takes
			began := time.Now()
			err := tc.call()
			if ended := time.Since(began); ended != tc.ends || (err == nil) != tc.answered {
				t.Errorf("%s: ended after %s with the error %v, want an end after %s, answered %t", tc.what, ended, err, tc.ends, tc.answered)
			}
		}
	})
}

func TestOnlyA204OfTheBrokerItselfIsAYesToTheLosses(t *testing.T) {
	t.Parallel()
	var reached received
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = received{Method: r.Method, Authorization: r.Header.Get("Authorization")}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer elsewhere.Close()
	for _, status := range []int{
		http.StatusNoContent, http.StatusOK, http.StatusAccepted, http.StatusPartialContent, http.StatusMovedPermanently,
		http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect,
	} {
		reached = received{}
		approver, _ := broker(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", elsewhere.URL)
			w.WriteHeader(status)
		})
		err := approver.TellLosses(t.Context(), cipherwire.AccessLosses{})
		yes := status == http.StatusNoContent
		if (err == nil) != yes {
			t.Errorf("an empty %d: TellLosses answers %v, want a yes: %t", status, err, yes)
		}
		if refused, ok := errors.AsType[*ciphercontrol.RefusedError](err); !yes && (!ok || refused.Status != status) {
			t.Errorf("an empty %d: TellLosses answers %v, want a refusal with that status", status, err)
		}
		if reached.Method != "" {
			t.Errorf("a %d took %s with %q to another address, want no request there", status, reached.Method, reached.Authorization)
		}
	}
}

func TestLossesTimeoutOutlastsTheBrokersBound(t *testing.T) {
	if left := ciphercontrol.LossesTimeout - cipherwire.LossesDeadline; left < cipherwire.CallerMargin {
		t.Fatalf("LossesTimeout %s ends %s after the broker's bound %s, want at least %s: a note that waits for a lock would end as Dispatch's leaving, with no failure line",
			ciphercontrol.LossesTimeout, left, cipherwire.LossesDeadline, cipherwire.CallerMargin)
	}
}
