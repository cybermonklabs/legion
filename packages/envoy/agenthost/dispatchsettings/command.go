package dispatchsettings

import (
	"errors"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

// CommandTimeout is commandTimeoutMs(env), the bound on one token command.
func CommandTimeout(env Env) time.Duration {
	return 10 * time.Second
}

func fileValue(value, field, filePath string, env Env, commands func() CommandMode) (string, error) {
	if !strings.HasPrefix(value, "!") {
		if !hookkit.Sendable(value) {
			return "", errors.New(filePath + ": " + field + " holds whitespace or a control character")
		}
		return value, nil
	}
	return "", errors.New(filePath + ": " + field + "'s command has not run in this process yet, and this read does not run it")
}
