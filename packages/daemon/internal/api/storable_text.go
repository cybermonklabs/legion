package api

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchbody"
)

func unstorableJSON(body []byte) error {
	place, value, found := dispatchbody.NulInJSON(body)
	if !found {
		return nil
	}
	return unstorableText(place, value)
}

func unstorableText(place, value string) error {
	at := strings.IndexByte(value, 0)
	if at < 0 {
		return nil
	}
	return fmt.Errorf("%s holds a NUL character (U+0000) at character %d, which the daemon API refuses rather than store it as U+FFFD", place, utf8.RuneCountInString(value[:at])+1)
}
