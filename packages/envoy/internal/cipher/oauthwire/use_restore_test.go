package oauthwire_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func TestSessionUseRestoreRequiresExactNonnegativeBrokerBound(t *testing.T) {
	t.Parallel()
	const whole = `{"restore":"after-the-outage","id":"restore-page","sessions":[],"projects":[],"rules_were_off":false,"all":false,"row_rules_since":"on","broker_newest":7200000001}`
	var restore oauthwire.SessionUseRestore
	if err := json.Unmarshal([]byte(whole), &restore); err != nil || restore.BrokerNewest != 7200000001 {
		t.Fatalf("valid restore bound=%d err=%v", restore.BrokerNewest, err)
	}
	for _, invalid := range []string{
		strings.Replace(whole, `,"broker_newest":7200000001`, "", 1),
		strings.Replace(whole, `7200000001`, "null", 1),
		strings.Replace(whole, `7200000001`, "-1", 1),
		strings.Replace(whole, `7200000001`, `"7200000001"`, 1),
		strings.Replace(whole, `7200000001`, "1.5", 1),
		strings.Replace(whole, `"restore":"after-the-outage",`, "", 1),
	} {
		if err := json.Unmarshal([]byte(invalid), &restore); err == nil {
			t.Fatalf("accepted invalid restore bound: %s", invalid)
		}
	}
	if err := json.Unmarshal([]byte(strings.Replace(whole, "7200000001", "0", 1)), &restore); err != nil {
		t.Fatalf("zero is a valid exact empty broker bound: %v", err)
	}
}
