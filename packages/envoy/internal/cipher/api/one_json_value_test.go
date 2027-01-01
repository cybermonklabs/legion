package api

import (
	"cmp"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestABodyIsOneJSONValue: json.Decoder.More answers no before a "]" or a "}", which ends no list or
// object here, so a reader that asks it takes the text after the value for the end of the body.
func TestABodyIsOneJSONValue(t *testing.T) {
	t.Parallel()
	const value = `{"name":"one"}`
	type named struct {
		Name string `json:"name"`
	}
	read := func(body string, into func(http.ResponseWriter, *http.Request, any) bool) (int, string) {
		response := httptest.NewRecorder()
		var got named
		if into(response, httptest.NewRequest(http.MethodPost, "/v1/widgets", strings.NewReader(body)), &got) {
			if got.Name != "one" {
				t.Errorf("the body %q read as %+v", body, got)
			}
			return http.StatusOK, ""
		}
		var refusal struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &refusal); err != nil {
			t.Errorf("the refusal of %q is %s: %v", body, response.Body.String(), err)
		}
		return response.Code, cmp.Or(refusal.Code, refusal.Error)
	}
	for _, reader := range []struct {
		name               string
		into               func(http.ResponseWriter, *http.Request, any) bool
		malformed, tooLong string
	}{
		{"readJSON", func(w http.ResponseWriter, r *http.Request, v any) bool { return readJSON(w, r, v, "WIDGET_BODY") }, "WIDGET_BODY", "REQUEST_TOO_LARGE"},
		{"readHoldBody", readHoldBody, "bad_request", "too_large"},
	} {
		for _, blank := range []string{"", " ", "\r\n\t "} {
			if status, code := read(value+blank, reader.into); status != http.StatusOK {
				t.Errorf("%s of a value and the blank tail %q = %d %s, want it read", reader.name, blank, status, code)
			}
		}
		for _, tail := range []string{"]", "}", "} garbage", `] {"name":"two"}`, " \n]", "{}", "x"} {
			if status, code := read(value+tail, reader.into); status != http.StatusBadRequest || code != reader.malformed {
				t.Errorf("%s of a value and the tail %q = %d %s, want 400 %s", reader.name, tail, status, code, reader.malformed)
			}
		}
		if status, code := read(value+strings.Repeat(" ", maxJSONBodyBytes), reader.into); status != http.StatusRequestEntityTooLarge || code != reader.tooLong {
			t.Errorf("%s of a value and a blank tail past the limit = %d %s, want 413 %s", reader.name, status, code, reader.tooLong)
		}
	}
}
