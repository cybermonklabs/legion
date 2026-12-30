//go:build testhooks

package apitest

import (
	"bufio"
	"io"
	"strings"
)

func EachToldEvent(body io.Reader, tell func(string)) {
	var name string
	for lines := bufio.NewScanner(body); lines.Scan(); {
		if value, ok := strings.CutPrefix(lines.Text(), "event: "); ok {
			name = value
		} else if value, ok := strings.CutPrefix(lines.Text(), "data: "); ok {
			tell(name + " " + value)
		}
	}
}
