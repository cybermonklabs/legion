package callerkit

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func AdmitsDelegation(p routing.Policy, method string) bool {
	return p.CallerIntrospection || p.Delegation != "" || p.DelegationRead ||
		(method == http.MethodGet && p.Read.Writes == routing.ReadWritesNothing)
}
