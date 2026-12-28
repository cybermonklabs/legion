package main

import "fmt"

// privateProjectsHoldEnv names the callers a listener that reads the private projects holds to
// the private projects they name (privateProjects.holdOf). broker-tokens, the default, holds a
// broker token alone, as every earlier build did. every-caller also holds each caller that presents
// no broker token - the shared bearer, an identity token, a Google identity and no credential - as a
// token that names no project, except an identity that proves ENVOY_DISPATCH_PRINCIPAL: Dispatch
// writes the list and acts for every project. An edge listener holds its own projects and reads no
// list, so the setting changes nothing there.
const privateProjectsHoldEnv = "ENVOY_PRIVATE_PROJECTS_HOLD"

const (
	privateProjectsHoldBrokerTokens = "broker-tokens"
	privateProjectsHoldEveryCaller  = "every-caller"
)

func privateProjectsHoldFrom(getenv func(string) string) (everyCaller bool, err error) {
	switch value := getenv(privateProjectsHoldEnv); value {
	case "", privateProjectsHoldBrokerTokens:
		return false, nil
	case privateProjectsHoldEveryCaller:
		return true, nil
	default:
		return false, fmt.Errorf("%s is %q; set %s or %s, or leave it empty for %s",
			privateProjectsHoldEnv, value, privateProjectsHoldBrokerTokens, privateProjectsHoldEveryCaller, privateProjectsHoldBrokerTokens)
	}
}
