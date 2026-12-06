package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

func TestTheClosingConfirmersSettingRefusesABadPair(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, value string }{
		{"daemon reserved", "daemon=subject"}, {"broker reserved", "broker=subject"},
		{"malformed name", "Bad_Name=subject"}, {"empty subject", "writer="},
		{"duplicate name", "writer=one,writer=two"}, {"no separator", "writer"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := api.ParseClosingConfirmers(row.value); err == nil {
				t.Fatalf("DISPATCH_CLOSING_CONFIRMERS accepted %q", row.value)
			}
		})
	}
	parsed, err := api.ParseClosingConfirmers("session-watch=system:serviceaccount:example:watch,extra-writer=system:serviceaccount:example:writer")
	if err != nil || len(parsed) != 2 {
		t.Fatalf("valid declaration = %v, %v", parsed, err)
	}
	if _, err := api.ParseRepositoryStoppers("extra-writer", parsed); err != nil {
		t.Fatalf("declared repository stopper: %v", err)
	}
	for _, value := range []string{"undeclared", "extra-writer,extra-writer", "ci-exchange", "Bad_Name"} {
		if _, err := api.ParseRepositoryStoppers(value, parsed); err == nil {
			t.Fatalf("repository stopper accepted %q", value)
		}
	}
}
