//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/record"
)

func (rig *ContractRig) UnreadMachineLogin(t *testing.T) string {
	t.Helper()
	key := ContractSigningKey(t)
	compact, err := record.Sign(key, rig.BrokerURL,
		[]record.AuthorizationDetail{{Type: "launcher_credential", Identifier: "keyed-create-proof-host"}},
		"", ContractApprover, nil, time.Now())
	if err != nil {
		t.Fatalf("sign the machine-login request: %v", err)
	}
	status, body := rig.DeviceAuthorize(t, key, compact)
	var created struct {
		Code string `json:"user_code"`
	}
	if err := json.Unmarshal(body, &created); err != nil || status != http.StatusOK || created.Code == "" {
		t.Fatalf("open a machine login: %d %s (%v), want a user code", status, body, err)
	}
	return created.Code
}

func (rig *ContractRig) PendingMachineLogin(t *testing.T) (code, id string) {
	t.Helper()
	code = rig.UnreadMachineLogin(t)
	return code, rig.LookupMachineLogin(t, code, ContractApprover).RecordID
}
