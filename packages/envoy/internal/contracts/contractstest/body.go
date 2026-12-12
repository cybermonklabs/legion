// Package contractstest decodes test scenario bodies through the receiver's typed contracts API.
package contractstest

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// Github encodes a test's scenario (or reads raw bytes) and decodes it as the HTTP receiver does.
// Scenario maps may express malformed optional fields; no production path takes such maps.
func Github(t testing.TB, event string, scenario any) contracts.GithubEvent {
	t.Helper()
	raw, ok := scenario.([]byte)
	if !ok {
		var err error
		raw, err = json.Marshal(scenario)
		if err != nil {
			t.Fatal(err)
		}
	}
	body, err := contracts.DecodeGithubEvent(event, raw)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// Status decodes a REST status scenario through the same typed fields as a real listing.
func Status(t testing.TB, scenario any) contracts.GithubCommitStatus {
	t.Helper()
	raw, err := json.Marshal(scenario)
	if err != nil {
		t.Fatal(err)
	}
	var body contracts.GithubCommitStatus
	if err := contracts.DecodeGithubObject(raw, &body); err != nil {
		t.Fatal(err)
	}
	return body
}
