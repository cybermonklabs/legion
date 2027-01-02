package answerkit

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
)

type faultEntry struct {
	Name string `json:"name"`
}

type faultRange struct{ From int }

func (span *faultRange) UnmarshalJSON(raw []byte) error {
	if err := json.Unmarshal(raw, &span.From); err != nil {
		return fmt.Errorf("the range: %w", err)
	}
	return nil
}

type faultBody struct {
	Title   string             `json:"title"`
	Done    bool               `json:"done"`
	Count   int                `json:"count"`
	Size    uint8              `json:"size"`
	Share   float64            `json:"share"`
	Tags    []string           `json:"tags"`
	Entry   faultEntry         `json:"entry"`
	Entries []faultEntry       `json:"entries"`
	Counts  map[string]int     `json:"counts"`
	Policy  map[string]any     `json:"policy"`
	Limit   *int               `json:"limit"`
	Links   *map[string]string `json:"links"`
	At      time.Time          `json:"at"`
	ID      uuid.UUID          `json:"id"`
	File    []byte             `json:"file"`
	Range   faultRange         `json:"range"`
}

func TestARefusedBodyIsToldInJSONWords(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ body, want string }{
		{`{"title":7}`, "title takes a string, not a number"},
		{`{"title":-12.5e3}`, "title takes a string, not a number"},
		{`{"title":true}`, "title takes a string, not true or false"},
		{`{"title":["a"]}`, "title takes a string, not a list"},
		{`{"title":{"a":1}}`, "title takes a string, not an object"},
		{`{"done":"yes"}`, "done takes true or false, not a string"},
		{`{"count":"secret words"}`, "count takes a whole number, not a string"},
		{`{"count":1.5}`, "count takes a whole number in its range, with no fraction and no exponent"},
		{`{"size":70000}`, "size takes a whole number in its range, with no fraction and no exponent"},
		{`{"share":"half"}`, "share takes a number, not a string"},
		{`{"share":1e999}`, "share takes a number in its range"},
		{`{"tags":"red"}`, "tags takes a list, not a string"},
		{`{"tags":["red",7]}`, "tags.1 takes a string, not a number"},
		{`{"entry":[]}`, "entry takes an object, not a list"},
		{`{"entry":{"name":7}}`, "entry.name takes a string, not a number"},
		{`{"entries":[{"name":"a"},"b"]}`, "entries.1 takes an object, not a string"},
		{`{"entries":[{"name":"a"},{"name":false}]}`, "entries.1.name takes a string, not true or false"},
		{`{"counts":[]}`, "counts takes an object, not a list"},
		{`{"counts":{"red":"two"}}`, "counts.red takes a whole number, not a string"},
		{`{"policy":"open"}`, "policy takes an object, not a string"},
		{`{"limit":"ten"}`, "limit takes a whole number, not a string"},
		{`{"links":7}`, "links takes an object, not a number"},
		{`{"at":7}`, "at takes a string, not a number"},
		{`{"id":7}`, "id takes a string, not a number"},
		{`{"file":7}`, "file takes base64 text, not a number"},
		{`{"file":"aGVsbG8!"}`, "file takes base64 text: illegal base64 data at input byte 7"},
		{`{"range":"wide"}`, "the range: the value takes a whole number, not a string"},
		{`[]`, "the value takes an object, not a list"},
		{`"text"`, "the value takes an object, not a string"},
	} {
		refuseFaultBody(t, row.body, "invalid JSON body: "+row.want)
	}
}

func TestARefusalOfMalformedJSONKeepsItsText(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ body, want string }{
		{``, "invalid JSON body: EOF"},
		{`{"title":"a"`, "invalid JSON body: unexpected EOF"},
		{`{"title":}`, "invalid JSON body: invalid character '}' looking for beginning of value"},
		{`{"title":"a"} {}`, "request body must contain one JSON value"},
		{`{"id":"short"}`, "invalid JSON body: invalid UUID length: 5"},
	} {
		refuseFaultBody(t, row.body, row.want)
	}
}

func refuseFaultBody(t *testing.T, body, want string) {
	t.Helper()
	_, err := DecodeJSONValue(strings.NewReader(body), &faultBody{}, wirekit.ErrJSONTooLarge)
	refused, ok := err.(*apicode.Refused)
	if !ok || refused.Code != apicode.InvalidJSON || refused.Message != want {
		t.Errorf("%s: refusal = %v, want %s %q", body, err, "INVALID_JSON", want)
	}
}
