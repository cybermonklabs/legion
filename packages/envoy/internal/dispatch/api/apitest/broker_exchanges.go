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

	"github.com/cybermonklabs/legion/packages/envoy/testcheckout"
)

// BrokerExchange is one read that the secrets broker makes of Dispatch, and Dispatch's answer.
// Caller names the credential that asks. Body holds the members that the broker reads and no other,
// so a member that the broker ignores does not change the sample.
type BrokerExchange struct {
	Caller  string `json:"caller"`
	Request string `json:"request"`
	Status  int    `json:"status"`
	Body    any    `json:"body"`
}

// Members names the members of an answer that its reader reads. A nil Members is the whole value,
// and the Members of a list are those of each of its elements.
type Members map[string]Members

func (m Members) of(value any) any {
	if m == nil {
		return value
	}
	switch value := value.(type) {
	case map[string]any:
		read := map[string]any{}
		for name, members := range m {
			if member, answered := value[name]; answered {
				read[name] = members.of(member)
			}
		}
		return read
	case []any:
		read := make([]any, len(value))
		for i, element := range value {
			read[i] = m.of(element)
		}
		return read
	}
	return value
}

// BrokerExchangeOf is the exchange of caller's GET of path, which response answers. Of a refusal the
// broker reads the code alone, whatever it reads of an answer.
func BrokerExchangeOf(t *testing.T, caller, path string, response *httptest.ResponseRecorder, reads Members) BrokerExchange {
	t.Helper()
	if response.Code != http.StatusOK {
		reads = Members{"code": nil}
	}
	return BrokerExchange{Caller: caller, Request: http.MethodGet + " " + path, Status: response.Code, Body: reads.of(DecodeBody[any](t, response))}
}

// HoldBrokerExchanges requires file, a path from the repository's root, to hold exchanges, with each
// time replaced by one fixed time and each UUID by its number in order of appearance. The broker's
// test of the same name runs the broker's own client on file.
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
	answered := KeywordUUID.ReplaceAllStringFunc(KeywordTime.ReplaceAllLiteralString(encoded.String(), "2000-01-01T00:00:00Z"), func(id string) string {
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
