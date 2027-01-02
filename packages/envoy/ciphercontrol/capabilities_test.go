package ciphercontrol_test

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/ciphercontrol"
	"github.com/sjawhar/envoy/roundtrip"
)

func TestCapabilitiesAreReadOnceEveryFiveSecondsAndOutliveAnOutage(t *testing.T) {
	const deviceOnly = `{"grant_types_supported":["urn:ietf:params:oauth:grant-type:device_code"],"scopes_supported":["agent-secrets"]}`
	const signInOnly = `{"grant_types_supported":["refresh_token"],"scopes_supported":["dispatch"]}`
	synctest.Test(t, func(t *testing.T) {
		var reads atomic.Int32
		status, body := http.StatusOK, deviceOnly
		noToken := func() (string, error) { return "", errors.New("the token file is empty") }
		// Answered in memory: a synctest bubble's clock stands still while a goroutine waits on a socket.
		approver := ciphercontrol.NewApprover("http://broker.example", noToken, &http.Client{Transport: roundtrip.Func(func(r *http.Request) (*http.Response, error) {
			reads.Add(1)
			if r.URL.Path != "/.well-known/oauth-authorization-server" {
				t.Errorf("Capabilities read %s", r.URL.Path)
			}
			if got := r.Header.Get("Authorization"); got != "" {
				t.Errorf("the public metadata page was asked for with Authorization %q, want none", got)
			}
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
		})})
		expect := func(what string, want ciphercontrol.Capabilities, wantReads int32) {
			t.Helper()
			got, err := approver.Capabilities(t.Context())
			if err != nil || got != want || reads.Load() != wantReads {
				t.Errorf("%s: %+v, %v after %d reads; want %+v after %d", what, got, err, reads.Load(), want, wantReads)
			}
		}
		device, signIn := ciphercontrol.Capabilities{DeviceGrant: true}, ciphercontrol.Capabilities{DispatchSignIn: true}
		expect("the first read", device, 1)
		body = signInOnly
		time.Sleep(5*time.Second - 1)
		expect("within five seconds", device, 1)
		time.Sleep(1)
		expect("after five seconds", signIn, 2)
		time.Sleep(5 * time.Second)
		status, body = http.StatusBadGateway, "bad gateway"
		expect("while the broker is out", signIn, 3)
		status, body = http.StatusOK, deviceOnly
		expect("once it is back", device, 4)
	})
}

func TestAPanicInTheSharedReadFailsThatReadAlone(t *testing.T) {
	broken := true
	noToken := func() (string, error) { return "", errors.New("the token file is empty") }
	approver := ciphercontrol.NewApprover("http://broker.example", noToken, &http.Client{Transport: roundtrip.Func(func(*http.Request) (*http.Response, error) {
		if broken {
			panic("the transport broke")
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"scopes_supported":["dispatch"]}`)), Header: http.Header{}}, nil
	})})
	got, err := approver.Capabilities(t.Context())
	if err == nil || !strings.Contains(err.Error(), "the transport broke") || got != (ciphercontrol.Capabilities{DeviceGrant: true}) {
		t.Errorf("during the panic: %+v, %v; want the device grant alone and the panic as the read's error", got, err)
	}
	broken = false
	if got, err := approver.Capabilities(t.Context()); err != nil || got != (ciphercontrol.Capabilities{DispatchSignIn: true}) {
		t.Errorf("after the panic: %+v, %v; want what the broker serves", got, err)
	}
}

func TestABrokerNeverReadIsTakenToServeTheDeviceGrantAlone(t *testing.T) {
	for name, answer := range map[string]http.HandlerFunc{
		"a refusal":            answering(http.StatusServiceUnavailable, `{"code":"STARTING"}`),
		"no metadata document": answering(http.StatusOK, `<html>`),
	} {
		t.Run(name, func(t *testing.T) {
			approver, _ := broker(t, answer)
			got, err := approver.Capabilities(t.Context())
			if err == nil || got != (ciphercontrol.Capabilities{DeviceGrant: true}) {
				t.Fatalf("Capabilities = %+v, %v; want the device grant alone and the read's error", got, err)
			}
		})
	}
}
