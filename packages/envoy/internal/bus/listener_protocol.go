package bus

import (
	"errors"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// ListenerProtocolPrefix starts a listener protocol marker in a NATS connection name.
	ListenerProtocolPrefix = "listener-protocol@"

	// ListenerProtocolFloor is the oldest listener protocol the callout admits.
	ListenerProtocolFloor = 1

	// ListenerProtocolBelowFloor is a version a floor probe can name to require refusal.
	ListenerProtocolBelowFloor = 0
)

var errListenerProtocol = errors.New("bus: connection name has an unreadable listener protocol marker")

// ListenerProtocolMarker names version, including a version below the admission floor.
func ListenerProtocolMarker(version int) string {
	return ListenerProtocolPrefix + strconv.Itoa(version)
}

// WithListenerProtocol adds a marker before the build and any privacy-required suffix.
func WithListenerProtocol(version int) DialOption {
	marker := ListenerProtocolMarker(version)
	return func(o *connectOpts) { o.listenerProtocol = marker }
}

// ParseListenerProtocol reads one marker from name. An absent marker returns found false.
// An unreadable name or malformed or repeated marker returns an error.
func ParseListenerProtocol(name string) (version int, found bool, err error) {
	if !readableName(name) {
		return 0, false, errListenerProtocol
	}
	for word := range strings.SplitSeq(name, " ") {
		text, marked := strings.CutPrefix(word, ListenerProtocolPrefix)
		if !marked {
			continue
		}
		if found || text == "" || (len(text) > 1 && text[0] == '0') {
			return 0, false, errListenerProtocol
		}
		for i := range len(text) {
			if text[i] < '0' || text[i] > '9' {
				return 0, false, errListenerProtocol
			}
		}
		version, err = strconv.Atoi(text)
		if err != nil {
			return 0, false, errListenerProtocol
		}
		found = true
	}
	return version, found, nil
}

// AtListenerProtocolFloor reports whether name carries one readable marker at or above
// ListenerProtocolFloor. The auth callout admits a listener by it and the floor census counts one by
// it, so the two cannot disagree on a connection.
func AtListenerProtocolFloor(name string) bool {
	version, found, err := ParseListenerProtocol(name)
	return err == nil && found && version >= ListenerProtocolFloor
}

func readableName(name string) bool {
	return !strings.ContainsFunc(name, func(r rune) bool { return r == utf8.RuneError || unicode.IsControl(r) })
}
