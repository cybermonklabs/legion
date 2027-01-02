package dispatchsettings

import (
	"errors"
	"os"
	"regexp"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

var readErrorCodePattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,31}$`)

func readErrorCode(err error) string {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		if code := unix.ErrnoName(errno); readErrorCodePattern.MatchString(code) {
			return code
		}
	}
	return "an error"
}

func readSecretFile(name, path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", errors.New(name + " names a file that could not be read (" + readErrorCode(err) + ")")
	}
	value := hookkit.TrimJS(decodeUTF8(raw))
	if value == "" {
		return "", errors.New(name + " names a file that is empty")
	}
	if !hookkit.Sendable(value) {
		return "", errors.New(name + " names a file that holds whitespace or a control character")
	}
	return value, nil
}
