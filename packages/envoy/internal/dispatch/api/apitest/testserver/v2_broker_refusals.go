//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
)

var V2BrokerCalls = map[string][]access.BrokerCallForTest{
	"GET /api/v2/credential-grants":              {access.BrokerGrantsCallForTest},
	"DELETE /api/v2/credential-grants/{id}":      {access.BrokerRevokeGrantCallForTest},
	"GET /api/v2/credential-requests":            {access.BrokerPendingCallForTest},
	"PUT /api/v2/credential-requests/{id}/state": {access.BrokerDecisionCallForTest, access.BrokerDismissalCallForTest, access.BrokerLookupCallForTest},
	"POST /api/v2/machine-login-lookups":         {access.BrokerLookupCallForTest},
	"GET /api/v2/machine-logins":                 {access.BrokerMachineLoginsCallForTest},
	"DELETE /api/v2/machine-logins/{id}":         {access.BrokerRevokeMachineLoginCallForTest},
	"GET /api/v2/me/credential-requests":         {access.BrokerPendingCallForTest, access.BrokerPendingCountCallForTest},
	"GET /api/v2/me/signins":                     {access.BrokerSignInsCallForTest},
	"DELETE /api/v2/me/signins/{id}":             {access.BrokerRevokeSignInCallForTest},
}
