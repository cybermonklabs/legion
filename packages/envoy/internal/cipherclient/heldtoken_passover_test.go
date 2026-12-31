package cipherclient

import (
	"errors"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

// Not parallel: the credential uses the shared HTTP client transport.
func TestHeldTokenSkipsEnrollmentChecksUntilRefill(t *testing.T) {
	rig := newSignInRig(t, nil)
	record := rig.signIn(t, sessionTradePerson)
	record.EnrollmentID = "first-fixture-enrollment"
	if err := rig.store.Write(record); err != nil {
		t.Fatal("write the enrolled sign-in fixture")
	}
	var checks atomic.Int32
	var unavailable atomic.Bool
	broker, trades := cacheAuditBroker(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/enrollments/self" {
			http.NotFound(w, r)
			return
		}
		checks.Add(1)
		if unavailable.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"code":"ENROLLMENT_NOT_LIVE","error":"enrollment is not live"}`)
	}))
	env := sessionPodEnv(t, broker)
	env[SignInDirVar], env["HOME"] = rig.store.Dir, t.TempDir()
	env[SignInIssuerVar] = rig.flow.Issuer
	env[KeyDirVar] = t.TempDir()
	writeRoleKey(t, env[KeyDirVar], testKey(t))
	const origin = "https://example.test"
	credential, err := NewSessionCredential(SessionCredentialConfig{Origin: origin, Session: sessionTradeName, Getenv: getenvOf(env)})
	if err != nil {
		t.Fatal("construct session credential")
	}
	var sent []string
	transport := credential.Transport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		sent = append(sent, r.Header.Get("Authorization"))
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	}))
	request := func() (int, error) { return credentialCall(t.Context(), transport, origin+"/service") }
	for range 2 {
		if status, err := request(); err != nil || status != http.StatusOK {
			t.Fatalf("request with an ended enrollment returned status %d with error %t", status, err != nil)
		}
	}
	if got := checks.Load(); got != 1 {
		t.Errorf("broker received %d enrollment checks after two requests, want one", got)
	}
	unavailable.Store(true)
	if status, err := request(); err != nil || status != http.StatusOK {
		t.Errorf("request during broker outage returned status %d with error %t, want a signed 200", status, err != nil)
	}
	if len(sent) != 3 || sent[0] == "" || sent[1] != sent[0] || sent[2] != sent[0] || len(trades) != 1 {
		t.Errorf("the origin received %d requests and the broker received %d trades, want three requests with the same token from one trade", len(sent), len(trades))
	}

	for _, change := range []struct {
		name string
		edit func(*SignInRecord)
	}{
		{"enrollment ID", func(r *SignInRecord) { r.EnrollmentID = "second-fixture-enrollment" }},
		{"box key", func(r *SignInRecord) { r.BoxKey = signedIn(t, r.Person).BoxKey }},
	} {
		change.edit(&record)
		if err := rig.store.Write(record); err != nil {
			t.Fatalf("write the changed %s fixture", change.name)
		}
		beforeChecks, beforeSends := checks.Load(), len(sent)
		if status, err := request(); err != nil || status != http.StatusOK || checks.Load() != beforeChecks || len(sent) != beforeSends+1 {
			t.Errorf("fresh token after changing the %s made %d checks and %d sends, status %d with error %t, want no check and one successful send", change.name, checks.Load()-beforeChecks, len(sent)-beforeSends, status, err != nil)
		}
		credential.held.token.renewsAt = time.Time{}
		beforeChecks, beforeSends = checks.Load(), len(sent)
		if _, err := request(); err == nil || checks.Load() != beforeChecks+1 || len(sent) != beforeSends {
			t.Errorf("refill after changing the %s during an outage made %d checks and %d sends with error %t, want one check and a refusal", change.name, checks.Load()-beforeChecks, len(sent)-beforeSends, err != nil)
		}
		unavailable.Store(false)
		if status, err := request(); err != nil || status != http.StatusOK || checks.Load() != beforeChecks+2 {
			t.Errorf("changed %s after broker recovery made %d checks and returned status %d with error %t", change.name, checks.Load()-beforeChecks, status, err != nil)
		}
		unavailable.Store(true)
	}
}

// Not parallel: the credential uses the shared HTTP client transport.
func TestEnrollmentCheckRequiresTheBrokersExact401(t *testing.T) {
	for _, row := range []struct {
		name   string
		status int
		body   string
	}{
		{"unavailable", http.StatusServiceUnavailable, `{"code":"ENROLLMENT_NOT_LIVE","error":"enrollment is not live"}`},
		{"invalid error type", http.StatusUnauthorized, `{"code":"ENROLLMENT_NOT_LIVE","error":true}`},
		{"unrecognized error text", http.StatusUnauthorized, `{"code":"PROOF_INVALID","error":"another proof is not live"}`},
		{"trailing JSON", http.StatusUnauthorized, `{"code":"PROOF_INVALID","error":"proof invalid: not live"}{}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newSignInRig(t, nil)
			record := rig.signIn(t, sessionTradePerson)
			record.EnrollmentID = "fixture-enrollment"
			if err := rig.store.Write(record); err != nil {
				t.Fatal("write the enrolled sign-in fixture")
			}
			var checks atomic.Int32
			broker, trades := cacheAuditBroker(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/v1/enrollments/self" {
					http.NotFound(w, r)
					return
				}
				if checks.Add(1) == 1 {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(row.status)
					_, _ = io.WriteString(w, row.body)
					return
				}
				w.WriteHeader(http.StatusOK)
			}))
			env := sessionPodEnv(t, broker)
			env[SignInDirVar], env["HOME"] = rig.store.Dir, t.TempDir()
			const origin = "https://example.test"
			credential, err := NewSessionCredential(SessionCredentialConfig{Origin: origin, Session: sessionTradeName, Getenv: getenvOf(env)})
			if err != nil {
				t.Fatal("construct session credential")
			}
			sent := 0
			transport := credential.Transport(roundTripFunc(func(*http.Request) (*http.Response, error) {
				sent++
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
			}))
			if _, err := credentialCall(t.Context(), transport, origin+"/service"); err == nil {
				t.Error("the first enrollment reply allowed a machine trade")
			}
			if _, err := credentialCall(t.Context(), transport, origin+"/service"); !errors.As(err, new(*NoSignInClientError)) {
				t.Error("the second request did not see the recovered live enrollment")
			}
			if checks.Load() != 2 || len(trades) != 0 || sent != 0 {
				t.Errorf("broker made %d enrollment checks and %d trades, origin got %d requests, want 2, 0, 0", checks.Load(), len(trades), sent)
			}
		})
	}
}
