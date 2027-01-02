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
	var status interface{ Status() int }
	if !errors.As(err, &status) || status.Status() != 404 {
		return false
	}
	code := failure.DispatchCode()
	return (code == "NOT_FOUND" || code == "NO_ROUTE") && strings.HasPrefix(failure.Error(), "no route for ")
}
