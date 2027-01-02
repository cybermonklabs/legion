package hook

import (
	"errors"
	"strings"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

func answeredByOlderBuild(err error) bool {
	var older interface{ AnsweredByOlderBuild() bool }
	if errors.As(err, &older) {
		return older.AnsweredByOlderBuild()
	}
	var failure hookkit.DispatchFailure
	if !errors.As(err, &failure) {
		return false
	}
	status := 0
	var withStatus interface{ Status() int }
	var withStatusCode interface{ StatusCode() int }
	switch {
	case errors.As(err, &withStatusCode):
		status = withStatusCode.StatusCode()
	case errors.As(err, &withStatus):
		status = withStatus.Status()
	}
	if status != 404 {
		return false
	}
	code := failure.DispatchCode()
	return (code == "NOT_FOUND" || code == "NO_ROUTE") && strings.HasPrefix(failure.Error(), "no route for ")
}
