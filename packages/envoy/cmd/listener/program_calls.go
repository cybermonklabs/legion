package main

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/programcalls"
)

func programCaller(r *http.Request) programcalls.Caller {
	token, broker := brokerCaller(r)
	principal, _ := r.Context().Value(verifiedPrincipalKey{}).(string)
	credential, _ := r.Context().Value(admittedCredentialKey{}).(string)
	project := provedDaemonProject(r)
	return programcalls.Caller{
		Token: token, Broker: broker, Daemon: project != "", DaemonProject: project,
		Principal: principal, SharedToken: credential == credentialSharedToken, Peer: callerPeer(r), Credential: credential,
	}
}
