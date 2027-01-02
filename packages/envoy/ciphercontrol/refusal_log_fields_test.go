package ciphercontrol_test

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/ciphercontrol"
	"github.com/cybermonklabs/legion/packages/envoy/cipherwire"
)

func TestARefusalsLogFieldsHoldACodeOnlyInACodesShape(t *testing.T) {
	longest := strings.Repeat("Z", 64)
	for code, named := range map[string]bool{
		"VALID_CODE_2": true, longest: true,
		"": false, "invalid-code": false, "1INVALID": false, "_INVALID": false, "CODE WITH SPACE": false, longest + "Z": false,
	} {
		refused := &ciphercontrol.RefusedError{Status: http.StatusConflict, Refusal: cipherwire.Refusal{Code: code, Error: "told by the broker"}, Body: []byte(`{"error":"told by the broker"}`)}
		want := []any{"upstream_status", http.StatusConflict}
		if named {
			want = append(want, "upstream_code", code)
		}
		if got := refused.RefusalLogFields(); !reflect.DeepEqual(got, want) {
			t.Errorf("code %q: fields = %v, want %v", code, got, want)
		}
	}
}
