//go:build testhooks

package apitest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// BrokerExchange is one read that the secrets broker makes of Dispatch, and Dispatch's answer.
// Caller names the credential that asks. Body holds the members that the broker reads and no other,
// so an id or a time that the broker ignores does not change the sample.
type BrokerExchange struct {
	Caller  string `json:"caller"`
	Request string `json:"request"`
	Status  int    `json:"status"`
	Body    any    `json:"body"`
}

// BrokerExchangeOf is the exchange of caller's GET of path, which response answers. reads points to
// the members that the broker reads; nil holds the whole body.
func BrokerExchangeOf(t *testing.T, caller, path string, response *httptest.ResponseRecorder, reads any) BrokerExchange {
	t.Helper()
	if reads == nil {
		reads = new(any)
	}
	if err := json.Unmarshal(response.Body.Bytes(), reads); err != nil {
		t.Fatalf("GET %s as %s answered %d %s: %v", path, caller, response.Code, response.Body.String(), err)
	}
	return BrokerExchange{Caller: caller, Request: http.MethodGet + " " + path, Status: response.Code, Body: reads}
}

// HoldBrokerExchanges requires file, a path from the repository's root, to hold exchanges, each
// UUID replaced by its number in order of appearance. The broker's test of the same name runs the
// broker's own client on file.
func HoldBrokerExchanges(t *testing.T, file string, exchanges ...BrokerExchange) {
	t.Helper()
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(exchanges); err != nil {
		t.Fatalf("encode the broker's exchanges: %v", err)
	}
	numbered := map[string]string{}
	answered := KeywordUUID.ReplaceAllStringFunc(encoded.String(), func(id string) string {
		if numbered[id] == "" {
			numbered[id] = fmt.Sprintf("00000000-0000-4000-8000-%012d", len(numbered)+1)
		}
		return numbered[id]
	})

	path := filepath.Join(testcheckout.RepositoryRoot(t), filepath.FromSlash(file))
	if *UpdateFixtures {
		if err := os.WriteFile(path, []byte(answered), 0o644); err != nil {
			t.Fatalf("write %s: %v", file, err)
		}
		return
	}
	held, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v; Dispatch answers:\n%s", file, err, answered)
	}
	var want, got any
	if err := json.Unmarshal(held, &want); err != nil {
		t.Fatalf("decode %s: %v", file, err)
	}
	if err := json.Unmarshal([]byte(answered), &got); err != nil {
		t.Fatalf("decode the broker's exchanges: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Dispatch does not answer the broker as %s holds; run this test with -update, then the broker's test of the same name. Dispatch answers:\n%s", file, answered)
	}
}
