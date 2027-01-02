//go:build testhooks

package callerfixture

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/callerheadertest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/internal/contracts"
)

type CallerReply struct {
	Status                                    int
	Code, Challenge, Connection, CacheControl string
	NamesKey, NamesExpiry                     bool
	Caller                                    string
}

func CallerReplyOf(t *testing.T, sent string, status int, header http.Header, body io.Reader, key string) CallerReply {
	t.Helper()
	keys := header.Values(contracts.IdempotencyKeyHeader)
	named := key != "" && len(keys) == 1 && keys[0] == key
	if len(keys) > 0 && !named {
		t.Errorf("%s answered %d with the Idempotency-Key values %q to a request that sent %q: an answer names the request's own key back, once, or carries none",
			sent, status, keys, key)
	}
	callers := header.Values(callerheadertest.Header)
	if len(callers) > 1 {
		t.Errorf("%s answered %d with the %s values %q: an answer names one caller, or none", sent, status, callerheadertest.Header, callers)
	}
	reply := CallerReply{Status: status, Challenge: header.Get("WWW-Authenticate"), Connection: header.Get("Connection"),
		CacheControl: header.Get("Cache-Control"), NamesKey: named, NamesExpiry: header.Get(core.TokenExpiresHeaderForTest) != "",
		Caller: header.Get(callerheadertest.Header)}
	if status < http.StatusBadRequest {
		return reply
	}
	decoder := json.NewDecoder(body)
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		return reply
	}
	for decoder.More() {
		name, err := decoder.Token()
		if err != nil {
			return reply
		}
		if name == "code" {
			if code, err := decoder.Token(); err == nil {
				reply.Code, _ = code.(string)
			}
			return reply
		}
		var skipped json.RawMessage
		if err := decoder.Decode(&skipped); err != nil {
			return reply
		}
	}
	return reply
}

// String writes the form that the table's reader takes back.
func (reply CallerReply) String() string {
	text := strconv.Itoa(reply.Status)
	if reply.Code != "" {
		text += " " + reply.Code
	}
	if reply.Challenge != "" {
		text += ", WWW-Authenticate: " + reply.Challenge
	}
	if reply.Connection != "" {
		text += ", Connection: " + reply.Connection
	}
	if reply.NamesKey {
		text += CallerNamesKey
	}
	if reply.NamesExpiry {
		text += CallerNamesExpiry
	}
	if reply.CacheControl != "" {
		text += ", Cache-Control: " + reply.CacheControl
	}
	return text
}

const CallerNamesKey = ", Idempotency-Key: named back"

const CallerNamesExpiry = ", " + core.TokenExpiresHeaderForTest + ": named"
