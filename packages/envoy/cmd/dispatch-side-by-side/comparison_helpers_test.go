package main

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside/comparison"
)

var runStart = time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

func onePlainRequest() *comparer {
	run := newComparer()
	run.SetWindow(comparison.Base, 0, comparison.Window{Started: runStart, Finished: runStart.Add(time.Second)})
	run.SetWindow(comparison.Head, 0, comparison.Window{Started: runStart.Add(2 * time.Second), Finished: runStart.Add(3 * time.Second)})
	run.SetRequest("POST /asks", 0)
	return run
}

func jsonAnswer(status int, body string) comparison.Answer {
	return comparison.Answer{Status: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: []byte(body)}
}

func namedOnly(t *testing.T, got []comparison.Difference, want ...string) {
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
