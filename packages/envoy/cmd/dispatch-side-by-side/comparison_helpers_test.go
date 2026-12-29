package main

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

var runStart = time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

func onePlainRequest() *comparer {
	run := newComparer()
	run.SetWindow(sidebyside.ComparisonBase, 0, sidebyside.ComparisonWindow{Started: runStart, Finished: runStart.Add(time.Second)})
	run.SetWindow(sidebyside.ComparisonHead, 0, sidebyside.ComparisonWindow{Started: runStart.Add(2 * time.Second), Finished: runStart.Add(3 * time.Second)})
	return run
}

func jsonAnswer(status int, body string) answer {
	return answer{Status: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: []byte(body)}
}

func namedOnly(t *testing.T, got []sidebyside.ComparisonDifference, want ...string) {
	t.Helper()
	var where []string
	for _, found := range got {
		where = append(where, found.Where)
	}
	if !slices.Equal(where, want) {
		t.Errorf("differences %+v, want them at %q", got, want)
	}
}

func sealedMap(t *testing.T, key, aad []byte, state string) string {
	t.Helper()
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		t.Fatal(err)
	}
	return `"qm3.` + base64.RawURLEncoding.EncodeToString(aead.Seal(nil, nil, []byte(state), aad)) + `"`
}

func row(fields ...any) map[string]any {
	values := map[string]any{}
	for k := 0; k < len(fields); k += 2 {
		values[fields[k].(string)] = fields[k+1]
	}
	return values
}

func event(id int, owner, key string, seq int, kind, payload string) sidebyside.ComparisonChange {
	values := row("id", id, "seq", seq, "type", kind, "payload", payload, "issue_key", nil, "artifact_id", nil, "project_key", nil)
	values[owner] = key
	return sidebyside.ComparisonChange{Table: "events", Op: "INSERT", New: values}
}

func mustAnswers(t *testing.T, run *comparer, at int, left, right answer) []sidebyside.ComparisonDifference {
	t.Helper()
	got, err := run.answers(at, left, right)
	if err != nil {
		t.Fatal(err)
	}
	return got
}
