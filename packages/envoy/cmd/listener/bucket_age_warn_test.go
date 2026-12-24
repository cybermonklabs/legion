package main

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/topology"
)

// A listener whose session bucket keeps a record no longer than the gone horizon says so at its
// start. Such a bucket drops a stalled session's record before the session reads gone. One WARN
// line names the bucket's age and the horizon, and /healthz names both. A provisioning step that
// applied the table at a 5-minute session age (topology apply --session-max-age 5m) is this case.
// The control is a listener on a server provisioned at the table's own age (startListenerProcess):
// that bucket keeps a record past the horizon, and the listener logs no such line.
func TestAListenerWarnsWhenTheBucketAgeIsShort(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-listener")

	t.Run("a bucket made at 5 minutes", func(t *testing.T) {
		uri := testnats.URL(t)
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		conn := testnats.Connect(t, uri)
		t.Cleanup(conn.Close)
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("jetstream: %v", err)
		}
		if _, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.SessionBucket, TTL: 5 * time.Minute, Replicas: 1, Storage: natsgo.FileStorage}); err != nil {
			t.Fatalf("create the session bucket at 5 minutes: %v", err)
		}
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		conn := testnats.Connect(t, uri)
		t.Cleanup(conn.Close)
		js, err := conn.JetStream()
		if err != nil {
			t.Fatalf("jetstream: %v", err)
		}
		if _, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.SessionBucket, TTL: 5 * time.Minute, Replicas: 1, Storage: natsgo.FileStorage}); err != nil {
			t.Fatalf("create the session bucket at 5 minutes: %v", err)
		}
=======
		provisionListenerServer(t, uri, nil, testnats.WithInputs(topology.Inputs{SessionMaxAge: 5 * time.Minute}))
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551

		listener := startBucketAgeListener(t, binary, uri, "short-session-bucket")
		if warnings := sessionAgeWarnings(listener); len(warnings) != 1 {
			t.Errorf("the listener logged %d WARN lines about the session bucket's age, want 1 that names 5m0s and the 1h0m0s gone horizon:\n%s", len(warnings), listener.Output.String())
		} else {
			for _, value := range []string{`"5m0s"`, `"1h0m0s"`, "ENVOY_SESSION_MAX_AGE"} {
				if !strings.Contains(warnings[0], value) {
					t.Errorf("the WARN line does not name %s: %s", value, warnings[0])
				}
			}
		}
		health := bucketAgeHealth(t, listener)
		if got := health["session_max_age"]; got != "5m0s" {
			t.Errorf("/healthz session_max_age = %v, want \"5m0s\", the age of the bucket the listener found", got)
		}
		if got := health["session_gone_horizon"]; got != "1h0m0s" {
			t.Errorf("/healthz session_gone_horizon = %v, want \"1h0m0s\", the gone horizon the listener judges a record by", got)
		}
	})

	t.Run("a bucket envoy-infra buckets creates", func(t *testing.T) {
		listener := startBucketAgeListener(t, binary, testnats.URL(t), "new-session-bucket")
		if warnings := sessionAgeWarnings(listener); len(warnings) != 0 {
			t.Errorf("a listener on a session bucket created as envoy-infra buckets creates it logged %d WARN lines about the bucket's age, want none: %v", len(warnings), warnings)
		}
		health := bucketAgeHealth(t, listener)
		if got := health["session_max_age"]; got != "2h0m0s" {
			t.Errorf("/healthz session_max_age = %v, want \"2h0m0s\", an hour past the gone horizon", got)
		}
		if got := health["session_gone_horizon"]; got != "1h0m0s" {
			t.Errorf("/healthz session_gone_horizon = %v, want \"1h0m0s\"", got)
		}
	})
}

// A host's listener refuses ENVOY_SESSION_MAX_AGE (config.Load), so its warning about a short
// bucket age names a listener with a NATS user of its own to set it, and every other listener's
// tells it to raise the variable itself.
func TestTheBucketAgeAdviceNamesWhoMayRaiseTheAge(t *testing.T) {
	t.Parallel()
	if got := bucketAgeAdvice(false); got != "raise ENVOY_SESSION_MAX_AGE" {
		t.Fatalf("a listener's advice = %q, want it to raise ENVOY_SESSION_MAX_AGE itself", got)
	}
	if got := bucketAgeAdvice(true); strings.HasPrefix(got, "raise") || !strings.Contains(got, "a listener with a NATS user of its own") {
		t.Fatalf("a host's listener's advice = %q, want it to name a listener with a NATS user of its own", got)
	}
}

// startBucketAgeListener starts a listener as machineID on the NATS at uri and returns once it is
// healthy and has logged its ready line. That line comes after the start's session bucket check
// in the same goroutine, so the output read after it holds every line that check wrote.
func startBucketAgeListener(t *testing.T, binary, uri, machineID string) *listenerProcess {
	t.Helper()
	listener := startListenerProcess(t, binary, uri, machineID)
	listener.waitHealthy(t)
	listener.WaitForOutput(t, "envoy-listener ready (NATS connected)")
	return listener
}

// sessionAgeWarnings is every WARN line of the listener's output that is about the session
// bucket's age: a JSON record at WARN that names ENVOY_SESSION_MAX_AGE or session_max_age.
func sessionAgeWarnings(p *listenerProcess) []string {
	var warnings []string
	for line := range strings.SplitSeq(p.Output.String(), "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil || record["level"] != "WARN" {
			continue
		}
		if strings.Contains(line, "ENVOY_SESSION_MAX_AGE") || strings.Contains(line, "session_max_age") {
			warnings = append(warnings, line)
		}
	}
	return warnings
}

// bucketAgeHealth is the listener's healthy /healthz answer, decoded.
func bucketAgeHealth(t *testing.T, p *listenerProcess) map[string]any {
	t.Helper()
	status, body := do(t, mustRequest(t, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(p.port)+"/healthz"))
	var health map[string]any
	if err := json.Unmarshal([]byte(body), &health); err != nil {
		t.Fatalf("decode /healthz %d %s: %v", status, body, err)
	}
	if status != http.StatusOK || health["status"] != "healthy" {
		t.Fatalf("/healthz = %d %s, want 200 healthy", status, body)
	}
	return health
}
