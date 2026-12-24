package config

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
)

func TestLegionActorRegistrarHasExactlyOneOwner(t *testing.T) {
	const one = "system:serviceaccount:legion:daemon-one"
	const two = "system:serviceaccount:legion:daemon-two"
	cfg := Config{ServiceLogins: map[string]enroll.ServiceLogin{one: {}, two: {}}}
	for _, row := range []struct{ raw, wantError string }{
		{one + "=legion-test=TEST " + two + "=legion-demo=DEMO", ""},
		{one + "=legion-test=TEST " + one + "=legion-demo=DEMO", "registered twice"},
		{one + "=legion-test=TEST " + two + "=legion-test=TEST", "more than one registrar"},
		{one + "=legion-other=TEST", "does not match"},
		{"system:serviceaccount:foreign:daemon=legion-test=TEST", "service login"},
	} {
		got, err := loadActorRegistrars(row.raw, cfg)
		if row.wantError != "" {
			if err == nil || !strings.Contains(err.Error(), row.wantError) {
				t.Fatalf("load %q: error = %v, want %q", row.raw, err, row.wantError)
			}
		} else if err != nil || got[one].Project != "TEST" || got[two].Owner != "legion-demo" {
			t.Fatalf("load %q: got %v, %v", row.raw, got, err)
		}
	}
}
