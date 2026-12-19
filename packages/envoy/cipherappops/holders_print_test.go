package cipherappops

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/redact/redacttest"
)

// The box print test of this package's holders: each holds the probe in every box field, and its
// twins have the same shape with the probe as a string there (redacttest.PrintTest).

type refusedErrorTwin struct {
	Status        int
	code, message string
	RetryAfter    string
}

func (e *refusedErrorTwin) Error() string {
	return fmt.Sprintf("the broker refused the GitHub App operation: %d %s: %s", e.Status, e.code, e.message)
}

type refusedErrorExported struct {
	Status        int
	Code, Message string
	RetryAfter    string
}

func TestEachHolderPrintsNoSecretByAnyPrinterAtAnyPlacement(t *testing.T) {
	code, words := redact.NewRemoteText(redacttest.Code), redact.NewRemoteText(redacttest.Words)
	type doTwin = struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	for _, h := range []redacttest.Holder{
		{
			Name:     "cipherappops.RefusedError",
			Kind:     "error",
			Boxed:    &RefusedError{Status: 503, code: code, message: words, RetryAfter: "5"},
			Same:     &refusedErrorTwin{503, redacttest.Code, redacttest.Words, "5"},
			Exported: &refusedErrorExported{503, redacttest.Code, redacttest.Words, "5"},
		},
		{
			Name: "cipherappops.Client.do.envelope",
			Kind: "fields",
			Boxed: struct {
				Code  redact.RemoteText `json:"code"`
				Error redact.RemoteText `json:"error"`
			}{code, words},
			Same:     doTwin{redacttest.Code, redacttest.Words},
			Exported: doTwin{redacttest.Code, redacttest.Words},
		},
	} {
		t.Run(h.Name, func(t *testing.T) { redacttest.PrintTest(t, h) })
	}
}
