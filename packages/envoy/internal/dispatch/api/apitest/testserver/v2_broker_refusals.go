//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/dispatchops/grants"
	"github.com/sjawhar/envoy/internal/dispatch/brokercall"
)

var V2BrokerCalls = map[string][]brokercall.Call{
	"GET /api/v2/credential-grants":              {brokercall.Grants},
	"DELETE /api/v2/credential-grants/{id}":      {brokercall.RevokeGrant},
	"GET /api/v2/credential-requests":            {brokercall.Pending},
	"PUT /api/v2/credential-requests/{id}/state": {brokercall.Decision, brokercall.Dismissal, brokercall.MachineLookup},
	"PATCH /api/v2/me/credential-requests/{id}":  {brokercall.Decision, brokercall.Dismissal, brokercall.MachineLookup},
	"POST /api/v2/machine-login-lookups":         {brokercall.MachineLookup},
	"GET /api/v2/machine-logins":                 {brokercall.MachineLogins},
	"DELETE /api/v2/machine-logins/{id}":         {brokercall.RevokeMachineLogin},
	"GET /api/v2/me/credential-requests":         {brokercall.PendingPage, brokercall.PendingCount},
	"GET /api/v2/me/grants":                      {grants.ListCredentials, grants.ListMachineLogins, grants.ListSignIns},
	"DELETE /api/v2/me/grants/{id}":              {grants.EndCredential, grants.EndMachineLogin, grants.EndSignIn},
	"GET /api/v2/me/signins":                     {brokercall.SignIns},
	"DELETE /api/v2/me/signins/{id}":             {brokercall.RevokeSignIn},
}
