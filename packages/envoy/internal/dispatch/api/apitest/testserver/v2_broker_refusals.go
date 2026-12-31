//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var V2BrokerCalls = map[string][]core.BrokerCallForTest{
	"GET /api/v2/credential-grants":              {api.BrokerGrantsCallForTest},
	"DELETE /api/v2/credential-grants/{id}":      {api.BrokerRevokeGrantCallForTest},
	"GET /api/v2/credential-requests":            {api.BrokerPendingCallForTest},
	"PUT /api/v2/credential-requests/{id}/state": {api.BrokerDecisionCallForTest, api.BrokerDismissalCallForTest, core.BrokerLookupCallForTest},
	"POST /api/v2/machine-login-lookups":         {core.BrokerLookupCallForTest},
	"GET /api/v2/machine-logins":                 {api.BrokerMachineLoginsCallForTest},
	"DELETE /api/v2/machine-logins/{id}":         {api.BrokerRevokeMachineLoginCallForTest},
	"GET /api/v2/me/signins":                     {api.BrokerSignInsCallForTest},
	"DELETE /api/v2/me/signins/{id}":             {api.BrokerRevokeSignInCallForTest},
}
