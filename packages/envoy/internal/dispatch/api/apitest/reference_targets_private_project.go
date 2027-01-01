//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

func CarriedBeyondGone(t *testing.T, member displaymodel.ReferenceTarget) string {
	t.Helper()
	got, err := json.Marshal(member)
	if err != nil {
		t.Fatalf("encode %+v: %v", member, err)
	}
	want, err := json.Marshal(displaymodel.ReferenceTarget{Ref: member.Ref, Kind: member.Kind, Gone: true})
	if err != nil {
		t.Fatalf("encode the gone member of %s: %v", member.Ref, err)
	}
	if string(got) == string(want) {
		return ""
	}
	return string(got)
}

func ReferenceTargetMembers(t *testing.T, response *httptest.ResponseRecorder) []displaymodel.ReferenceTarget {
	t.Helper()
	answer := DecodeBody[struct {
		Targets []displaymodel.ReferenceTarget `json:"targets"`
		Items   []displaymodel.ReferenceTarget `json:"items"`
	}](t, response)
	return append(answer.Targets, answer.Items...)
}
