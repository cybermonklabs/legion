package main

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/listener/callers"
	"github.com/sjawhar/envoy/internal/programcalls"
)

func programCaller(r *http.Request) programcalls.Caller {
	admission, project := callers.AdmissionOf(r), callers.DaemonProject(r)
	caller := programcalls.Caller{
		Broker: admission.Broker != nil, Daemon: project != "", DaemonProject: project,
		Principal: admission.Principal, SharedToken: admission.Credential == callers.CredentialSharedToken,
		Peer: callers.Peer(r), Credential: admission.Credential,
	}
	if caller.Broker {
		caller.Token = *admission.Broker
	}
	return caller
}
