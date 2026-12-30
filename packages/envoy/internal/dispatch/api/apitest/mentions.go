//go:build testhooks

package apitest

import (
	"net/http/httptest"
	"slices"
	"testing"
)

const (
	MentionBob   = "bob@example.com"
	MentionCarol = "carol@example.com"

	BobLink   = "[@Bob](dispatch://person/bob@example.com)"
	CarolLink = "[@Carol](dispatch://person/carol@example.com)"
)

func RequireMentionPeople(t *testing.T, response *httptest.ResponseRecorder, want ...string) {
	t.Helper()
	got := DecodeBody[struct {
		People []string `json:"people"`
	}](t, response).People
	if !slices.Equal(got, want) {
		t.Errorf("people = %q, want %q; body = %s", got, want, response.Body.String())
	}
}
