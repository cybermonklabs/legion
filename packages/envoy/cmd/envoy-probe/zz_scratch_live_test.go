//go:build testhooks

package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/cmd/envoy-probe/probe"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/testport"
)

func TestScratchThirdAloneRefusedOnce(t *testing.T) {
	const third = "ses_scratch_third"
	broker := ciphertokentest.NewTradeBroker(t, clock.Real())
	s := startBrokerStack(t, "scratch-third", broker, admitsOn(broker, third, func() sessionpath.Path { return sessionpath.Legacy }))
	target, err := url.Parse(s.listener.URL)
	if err != nil {
		t.Fatal(err)
	}
	var registrations atomic.Int32
	forward := httputil.NewSingleHostReverseProxy(target)
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/interests/subscribe" && registrations.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":"service starting"}`)
			return
		}
		forward.ServeHTTP(w, r)
	}), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	p := startProbe(t, probeOptions{
		binary: probeBinary(t, true), listenerURL: "http://" + listener.Addr().String(), natsURL: s.natsURL, observed: true,
		env: append(tradesWith(t, brokerBeside(t, broker, third, func(w http.ResponseWriter, traded map[string]any) {
			traded["envoy_path"], traded["authority"] = "legacy", json.RawMessage(nativeAuthority)
			_ = json.NewEncoder(w).Encode(traded)
		})), probe.NativeSessionSetting+"="+third),
	})
	status, raw := p.controlCall(t, http.MethodPost, "/test/role", map[string]bool{"claim": false})
	t.Logf("POST /test/role: %d %s", status, strings.TrimSpace(string(raw)))
	start := p.clock(t).Now
	retries := p.armedBetween(t, "the retry", start.Add(19*time.Second), start.Add(41*time.Second), 1)
	t.Logf("armed between 19 and 41 s: %v after the start", func() (all []time.Duration) {
		for _, at := range retries {
			all = append(all, at.Sub(start))
		}
		return all
	}())
	for _, at := range retries {
		p.step(t, at)
	}
	l := p.await(t, "its receipt", received(probe.PathNativeSession, 1))
	t.Logf("registrations %d, receipt %+v", registrations.Load(), l)
}
