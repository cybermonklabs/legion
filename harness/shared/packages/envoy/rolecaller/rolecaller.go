// Package rolecaller is what a service that calls the role service needs: the subject and the header of its question who
// holds a role, and the summary that the listener gives a message.
// It is not in listenerwire, which about half of Envoy's packages import, so that a change here reaches the callers alone.
package rolecaller

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// QuestionSubject is the subject on which a service, a daemon or Dispatch, signed in as identity, asks who holds a role.
// A session asks on native.RoleCallSubject.
func QuestionSubject(kind, identity string) (string, error) {
	if kind != native.RoleCallerDaemon && kind != native.RoleCallerDispatch {
		return "", fmt.Errorf("rolecaller: a %q caller does not ask who holds a role as a service", kind)
	}
	return native.RoleServiceSubject(native.RoleCallVerbRead, kind, identity, "")
}

// OneLineSummary is the summary that the listener gives message. It is contracts.OneLineSummary, which another module
// cannot import.
func OneLineSummary(message string) string { return contracts.OneLineSummary(message) }
