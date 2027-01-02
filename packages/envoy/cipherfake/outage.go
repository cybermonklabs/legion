package cipherfake

import "net/http"

// Answer is one answer of the broker's, for a test that serves it in place of a Broker's own.
type Answer struct {
	Status      int
	ContentType string
	RetryAfter  string
	Body        string
}

func (a Answer) Write(w http.ResponseWriter) {
	w.Header().Set("Content-Type", a.ContentType)
	w.Header().Set("Retry-After", a.RetryAfter)
	w.WriteHeader(a.Status)
	_, _ = w.Write([]byte(a.Body))
}

// KeySetOutage is how a JSON route of the broker's answers a caller whose own token it could not
// check, because it could not read the key set of the token's issuer. retryAfter is the wait in
// seconds that it asks for. A Broker reads no key set, so it never answers this.
func KeySetOutage(retryAfter string) Answer {
	return Answer{
		Status: http.StatusServiceUnavailable, ContentType: "application/json", RetryAfter: retryAfter,
		Body: `{"code":"ISSUER_UNAVAILABLE","error":"the broker could not check the token, because its issuer's discovery ` +
			`document or key set could not be read: send it again after Retry-After"}`,
	}
}
