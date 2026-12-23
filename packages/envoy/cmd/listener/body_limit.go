package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/sjawhar/envoy/internal/bodybudget"
)

const apiBodyLimit = 4 << 20

var apiBodyTooLarge = bodybudget.BodyTooLarge(apiBodyLimit)

func readAPIBody(w http.ResponseWriter, r *http.Request, into any) (status int, message string) {
	if r.ContentLength > apiBodyLimit {
		return http.StatusRequestEntityTooLarge, apiBodyTooLarge
	}
	body := http.MaxBytesReader(w, r.Body, apiBodyLimit)
	decodeErr := json.NewDecoder(body).Decode(into)
	_, drainErr := io.Copy(io.Discard, body)
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(decodeErr, &tooLarge), errors.As(drainErr, &tooLarge):
		return http.StatusRequestEntityTooLarge, apiBodyTooLarge
	case decodeErr != nil, drainErr != nil:
		return http.StatusBadRequest, "invalid json"
	}
	return 0, ""
}

func decodeAPIBody(w http.ResponseWriter, r *http.Request, into any) bool {
	status, message := readAPIBody(w, r, into)
	if status != 0 {
		writeJSONError(w, status, message)
		return false
	}
	return true
}

// decodeRegistrationBody is decodeAPIBody for the registration route, whose refusals of its body
// are counted by cause (registrationRefusals): body_too_large for a body past apiBodyLimit, and
// invalid_json for one that is not JSON.
func decodeRegistrationBody(w http.ResponseWriter, r *http.Request, refusals *registrationRefusals, into any) bool {
	status, message := readAPIBody(w, r, into)
	switch status {
	case 0:
		return true
	case http.StatusRequestEntityTooLarge:
		refusals.writeError(w, r, refusedBodyTooLarge, status, message)
	default:
		refusals.writeError(w, r, refusedInvalidJSON, status, message)
	}
	return false
}
