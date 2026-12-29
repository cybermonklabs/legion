package api

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// introspectionBatchBody is the shared batch request, named here for the generated reference.
type introspectionBatchBody = oauthwire.IntrospectionBatchRequest

// introspectionBatchResponse is the shared batch response, named here for the generated reference.
type introspectionBatchResponse = oauthwire.IntrospectionBatch

// introspectBatch reads token state in one primary statement and then asks the existing hold gate
// once per distinct person. Authentication and the once-per-request address bucket are scalar
// introspection's, and so is each token's binding: a token whose entry
// BROKER_EXCHANGE_INTROSPECTORS binds to other accounts than reader, the listed account the
// caller's token proved, is answered not live at its position. The request runs under
// wire.RequestDeadline, as scalar introspection does.
// A configured listener that asks envoy_projects=current in the URL query receives the same
// effective-project answer as the scalar opt-in. Duplicate positions share project lookups;
// those lookups share one second and preserve kept verdicts and their original asking times
// when Dispatch does not answer. The JSON request body remains the tokens array.
func (s *server) introspectBatch(w http.ResponseWriter, r *http.Request, reader identity.Account) {
	var body introspectionBatchBody
	if !readIntrospectionBatchBody(w, r, &body) {
		return
	}
	if s.deps.APIAccounts[reader].Name == "listener" && r.URL.Query().Get(oauthwire.FormMailProjects) == oauthwire.FormMailProjectsCurrent {
		r = r.WithContext(oauth.WithMailProjects(r.Context()))
	}
	read, err := s.deps.OAuth.IntrospectBatch(r.Context(), body.Tokens, reader)
	if err != nil {
		writeUnavailable(w, "DATABASE_UNAVAILABLE", "introspect token", err)
		return
	}
	writeIntrospectionBatchResults(w, read)
}

// writeIntrospectionBatchResults writes the batch response items and logs the first cause per
// failure code so a single dependency outage affecting 50,000 positions does not log 50,000 copies.
// For HOLD_UNCHECKABLE, it logs the person and Verdict.Err (as the scalar handler does) rather
// than the wrapper's safe public words.
func writeIntrospectionBatchResults(w http.ResponseWriter, read []oauth.IntrospectionResult) {
	out := introspectionBatchResponse{Results: make([]oauthwire.IntrospectionBatchItem, len(read))}
	logged := make(map[string]bool)
	for i := range read {
		if read[i].Err == nil {
			out.Results[i].Answer = &read[i].Answer
			continue
		}
		failure := introspectionBatchFailure(read[i].Err)
		out.Results[i].Error = &failure
		if !logged[failure.Code] {
			logged[failure.Code] = true
			var uncheckable *oauth.HoldUncheckableError
			if errors.As(read[i].Err, &uncheckable) {
				slog.Error("broker: introspect token failed: whether Dispatch holds its person cannot be read",
					"code", failure.Code, "person", uncheckable.Verdict.Person, "error", uncheckable.Verdict.Err)
			} else {
				slog.Error("broker: introspect token failed", "code", failure.Code, "error", read[i].Err)
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// introspectionBatchFailure maps a position's error to the scalar handler's refusal. Neither a
// stored row that failed to decode nor an uncheckable hold is an inactive answer.
func introspectionBatchFailure(err error) oauthwire.IntrospectionBatchError {
	var uncheckable *oauth.HoldUncheckableError
	switch {
	case errors.Is(err, oauth.ErrStoredClaimMalformed):
		return oauthwire.IntrospectionBatchError{Status: http.StatusInternalServerError, Code: "STORED_CLAIM_MALFORMED", Message: err.Error()}
	case errors.As(err, &uncheckable):
		return oauthwire.IntrospectionBatchError{Status: http.StatusServiceUnavailable, Code: "HOLD_UNCHECKABLE", Message: uncheckable.Error()}
	default:
		return oauthwire.IntrospectionBatchError{Status: http.StatusServiceUnavailable, Code: "DATABASE_UNAVAILABLE", Message: "introspect token failed: a dependency the broker needs is unavailable"}
	}
}

// readIntrospectionBatchBody streams the array under its own 32 MiB bound, not the form or generic
// JSON cap. Every body failure is 400 INVALID_REQUEST. The fixed refusal never quotes input.
func readIntrospectionBatchBody(w http.ResponseWriter, r *http.Request, body *introspectionBatchBody) bool {
	r.Body = http.MaxBytesReader(w, r.Body, oauthwire.MaxIntrospectionBatchBytes)
	read, err := decodeIntrospectionBatchBody(json.NewDecoder(r.Body))
	if err != nil {
		w.Header().Set("Connection", "close")
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "body must be one JSON object with a tokens array of at most 50000 strings and at most 33554432 bytes")
		return false
	}
	*body = read
	return true
}

// decodeIntrospectionBatchBody refuses the first excess array entry before decoding it. Token
// reads, rather than Decode into string, also reject null (which encoding/json accepts as "").
func decodeIntrospectionBatchBody(d *json.Decoder) (introspectionBatchBody, error) {
	invalid := errors.New("invalid introspection batch body")
	var body introspectionBatchBody
	if err := wantDelim(d, '{'); err != nil {
		return body, err
	}
	for d.More() {
		key, err := d.Token()
		if err != nil || key != "tokens" || body.Tokens != nil {
			return introspectionBatchBody{}, invalid
		}
		if err := wantDelim(d, '['); err != nil {
			return introspectionBatchBody{}, err
		}
		body.Tokens = make([]string, 0)
		for d.More() {
			if len(body.Tokens) == oauthwire.MaxIntrospectionBatchTokens {
				return introspectionBatchBody{}, invalid
			}
			token, err := d.Token()
			text, ok := token.(string)
			if err != nil || !ok {
				return introspectionBatchBody{}, invalid
			}
			body.Tokens = append(body.Tokens, text)
		}
		if err := wantDelim(d, ']'); err != nil {
			return introspectionBatchBody{}, err
		}
	}
	if err := wantDelim(d, '}'); err != nil {
		return introspectionBatchBody{}, err
	}
	if body.Tokens == nil {
		return introspectionBatchBody{}, invalid
	}
	if _, err := d.Token(); err != io.EOF {
		return introspectionBatchBody{}, invalid
	}
	return body, nil
}
