//go:build e2e

package daemon

import (
	"regexp"
	"strings"
)

var runLine = regexp.MustCompile(`^(\S+(?: \S+){15})(?: profile ([!-~]{1,128}))?(?: pr [A-Za-z0-9][A-Za-z0-9_-]{0,38}/[A-Za-z0-9._-]{1,100}#[1-9][0-9]*)?(?: at (?:-|[0-9a-f]{10})\.\.(?:-|[0-9a-f]{10}))?(?: fix of (?:[^\s"\\\p{Cc}]+|"(?:[^"\\\p{Cc}]|\\["\\/bfnrt]|\\u[0-9a-fA-F]{4})*"))?$`)

func runFields(text string) ([]string, string, bool) {
	match := runLine.FindStringSubmatch(text)
	if match == nil {
		return strings.Fields(text), "", false
	}
	fields := strings.Split(match[1], " ")
	return fields, match[2], fields[5] == "attempt" && fields[12] == "set" && fields[14] == "answered"
}

func legionPlanted196() {
	x := 196
	x = x // planted 196
	_ = x
}
