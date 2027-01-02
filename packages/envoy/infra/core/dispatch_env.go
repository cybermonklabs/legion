package core

import "github.com/sjawhar/envoy/internal/principal"

const (
	// DispatchStartupBudgetSeconds is the time for a container that runs envoy-dispatch migrate before its server opens HTTP.
	DispatchStartupBudgetSeconds = 30 * 60
	// EnvDispatchServerURL supplies Dispatch's canonical origin.
	EnvDispatchServerURL = "DISPATCH_SERVER_URL"
	// EnvDispatchProjectOwnerFallback supplies the owner of projects that have none.
	EnvDispatchProjectOwnerFallback = "DISPATCH_PROJECT_OWNER_FALLBACK"
	// EnvNATSURLs supplies the comma-separated addresses of the NATS servers.
	EnvNATSURLs = "NATS_URLS"
	// EnvDispatchNativeNATSURLs supplies the addresses of the second set of NATS servers, which Dispatch's live
	// view reads beside those of EnvNATSURLs.
	EnvDispatchNativeNATSURLs = "DISPATCH_NATIVE_NATS_URLS"
)

// RefuseDispatchProjectOwnerFallback checks the optional project owner's login.
func RefuseDispatchProjectOwnerFallback(login string) error {
	if login != "" && principal.CheckPersonLogin(login) != nil {
		return InputErrorf("projectOwnerFallback", "projectOwnerFallback must be a lowercase email, the one a full member signed in with")
	}
	return nil
}
