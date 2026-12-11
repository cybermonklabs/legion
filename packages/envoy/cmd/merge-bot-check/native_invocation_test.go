package main

import (
	"encoding/json"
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

func TestNativeCacheRecordsOnlyTheEndpointAuthority(t *testing.T) {
	t.Parallel()
	for _, endpoint := range []string{
		"grpcs://ci:not_a_secret@cache.example",
		"grpcs://ci:not_a_secret@cache.example/private-path?key=query-token#private-fragment",
	} {
		t.Run(endpoint, func(t *testing.T) {
			stream := `{"started":{"uuid":"invocation-1","command":"test"}}
{"structuredCommandLine":{"commandLineLabel":"canonical","sections":[{"sectionLabel":"command options","optionList":{"option":[{"optionName":"remote_cache","optionValue":"` + endpoint + `"}]}}]}}`
			invocation, err := decodeCacheInvocation(strings.NewReader(stream))
			if err != nil {
				t.Fatal("cannot decode valid cache endpoint")
			}
			record, err := json.Marshal(invocation)
			if err != nil {
				t.Fatal("cannot encode cache record")
			}
			if invocation.Options["remote_cache"] != "grpcs://cache.example" {
				t.Error("record retained more than cache scheme and host")
			}
			for _, forbidden := range []string{"ci:", "not_a_secret", "private-path", "query-token", "private-fragment"} {
				if strings.Contains(string(record), forbidden) {
					t.Error("cache record contains discarded URL information")
				}
			}
		})
	}
}

func TestNativeCacheRerecordingDropsEndpointCredentials(t *testing.T) {
	t.Parallel()
	var invocation cacheInvocation
	if err := json.Unmarshal([]byte(`{"id":"invocation-1","command":"test","options":{"remote_cache":"grpcs://ci:not_a_secret@cache.example/private-path?key=query-token"}}`), &invocation); err != nil {
		t.Fatal("cannot decode cache record")
	}
	record, err := json.Marshal(invocation)
	if err != nil {
		t.Fatal("cannot encode cache record")
	}
	if invocation.Options["remote_cache"] != "grpcs://cache.example" || strings.Contains(string(record), "not_a_secret") || strings.Contains(string(record), "query-token") {
		t.Error("rerecorded cache endpoint contains discarded information")
	}
}
