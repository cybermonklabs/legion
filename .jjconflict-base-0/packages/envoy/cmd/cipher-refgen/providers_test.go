package main

import (
	"strings"
	"testing"
)

// providerTree is a tree of one identity provider, example, whose package builds the
// NoAccountError literals given, and an API package whose handlers write a refusal from a
// declared *identity.NoAccountError's Reason (none) and from another type's Reason (other).
func providerTree(literals string) map[string]string {
	return map[string]string{
		identityRegistryDir + "/boot.go":    "package boot\n",
		identityRegistryDir + "/example.go": "package boot\n",
		identityDir + "example/example.go": `package example

import "github.com/sjawhar/envoy/internal/cipher/identity"

const noVerifiedAccount = "the example token names no verified account"

func refusals() []error {
	return []error{` + literals + `}
}
`,
		apiDir + "/handlers.go": `package api

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/identity"
)

type server struct{}

type otherError struct{ Reason string }

func (e *otherError) Error() string { return e.Reason }

func writeError(w http.ResponseWriter, status int, code, message string) {}

func (s *server) none(w http.ResponseWriter, r *http.Request, err error) {
	var none *identity.NoAccountError
	if errors.As(err, &none) {
		writeError(w, http.StatusUnauthorized, "ACCOUNT_TOKEN_INVALID", none.Reason)
	}
}

func (s *server) other(w http.ResponseWriter, r *http.Request, err error) {
	var other *otherError
	if errors.As(err, &other) {
		writeError(w, http.StatusUnauthorized, "OTHER", other.Reason)
	}
}
`,
	}
}

// TestANoAccountRefusalReadsEveryProvidersReason: a refusal whose message is a declared
// *identity.NoAccountError's Reason reads as every reason the registered providers build, a
// literal and a constant alike, and a refusal whose message is another type's Reason field stays
// a message refgen cannot spell out: the rule matches the error's type, not the field's name.
func TestANoAccountRefusalReadsEveryProvidersReason(t *testing.T) {
	g, err := newGraph(writeTree(t, providerTree(`
		&identity.NoAccountError{Reason: noVerifiedAccount, Brief: "no verified account"},
		&identity.NoAccountError{Reason: "the example token names no workflow", Brief: "no workflow"},`)))
	if err != nil {
		t.Fatal(err)
	}
	outs, err := g.handlerOutcomes(route{Handler: "none", Dir: apiDir, At: "the route row of none"})
	if err != nil || len(outs) != 1 {
		t.Fatalf("none is read as %+v, %v; want its one refusal", outs, err)
	}
	if got, want := strings.Join(outs[0].Messages, " | "), "the example token names no verified account | the example token names no workflow"; got != want {
		t.Errorf("none's refusal reads %q, want every provider's reason, %q", got, want)
	}
	outs, err = g.handlerOutcomes(route{Handler: "other", Dir: apiDir, At: "the route row of other"})
	if err != nil || len(outs) != 1 || strings.Join(outs[0].Messages, "") != varies {
		t.Errorf("other, whose message is another type's Reason, is read as %+v, %v; want %q", outs, err, varies)
	}
}

// TestANoAccountLiteralRefgenCannotReadIsRefused: a NoAccountError literal whose fields are not
// named is refused, naming where it is, rather than read by position or crashing refgen.
func TestANoAccountLiteralRefgenCannotReadIsRefused(t *testing.T) {
	tree := providerTree(`
		&identity.NoAccountError{"the example token names no account", "no account"},`)
	g, err := newGraph(writeTree(t, tree))
	if err != nil {
		t.Fatal(err)
	}
	_, err = g.handlerOutcomes(route{Handler: "none", Dir: apiDir, At: "the route row of none"})
	if err == nil || !strings.Contains(err.Error(), "fields are not named") || !strings.Contains(err.Error(), "example.go") {
		t.Errorf("a NoAccountError literal with unnamed fields is read as %v; want it refused, naming where", err)
	}
}
