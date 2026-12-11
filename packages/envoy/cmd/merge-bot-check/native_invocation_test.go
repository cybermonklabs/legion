package main

import (
	"strings"
	"testing"
)

func TestNativeCacheReadsCanonicalInvocationOptions(t *testing.T) {
	t.Parallel()
	stream := `{"started":{"uuid":"invocation-1","command":"test"}}
{"structuredCommandLine":{"commandLineLabel":"original","sections":[{"sectionLabel":"command options","optionList":{"option":[{"optionName":"remote_upload_local_results","optionValue":"true"}]}}]}}
{"structuredCommandLine":{"commandLineLabel":"canonical","sections":[{"sectionLabel":"command options","optionList":{"option":[{"optionName":"remote_cache","optionValue":"grpc://127.0.0.1:19092"},{"optionName":"remote_upload_local_results","optionValue":"false"},{"optionName":"remote_header","optionValue":"not-for-the-record"}]}}]}}`
	got, err := decodeCacheInvocation(strings.NewReader(stream))
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "invocation-1" || got.Command != "test" || got.Options["remote_upload_local_results"] != "false" || got.Options["remote_cache"] != "grpc://127.0.0.1:19092" {
		t.Fatalf("wrong canonical facts: %+v", got)
	}
	if _, kept := got.Options["remote_header"]; kept {
		t.Fatal("record retained an unrelated credential option")
	}
}

func TestNativeCacheRefusesUnreadableInvocationEvidence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, stream string }{
		{"empty", ""},
		{"cut", `{"started":`},
		{"no canonical", `{"started":{"uuid":"id","command":"test"}}`},
		{"no identity", `{"structuredCommandLine":{"commandLineLabel":"canonical"}}`},
		{"duplicate canonical", `{"started":{"uuid":"id","command":"test"}}
{"structuredCommandLine":{"commandLineLabel":"canonical"}}
{"structuredCommandLine":{"commandLineLabel":"canonical"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decodeCacheInvocation(strings.NewReader(tc.stream)); err == nil {
				t.Fatal("unreadable invocation was accepted")
			}
		})
	}
}
