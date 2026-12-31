package main

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
)

func parseIntakeHoldToken(token string) (subject string, start uint64, err error) {
	subject, saved, found := strings.Cut(token, " start=")
	if !found {
		return subject, 0, nil
	}
	if start, err = strconv.ParseUint(saved, 10, 64); err != nil {
		return "", 0, fmt.Errorf("parse the saved start of the intake hold token %q: %w", token, err)
	}
	return subject, start, nil
}

func TestAnIntakeHoldTokenWhoseSavedStartIsNoNumberIsAnError(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		token   string
		subject string
		start   uint64
		refused bool
	}{
		{token: "_INBOX.held", subject: "_INBOX.held"},
		{token: "_INBOX.held start=20", subject: "_INBOX.held", start: 20},
		{token: "_INBOX.held start=2x", refused: true},
		{token: "_INBOX.held start=", refused: true},
	} {
		t.Run(row.token, func(t *testing.T) {
			t.Parallel()
			subject, start, err := parseIntakeHoldToken(row.token)
			if subject != row.subject || start != row.start || (err != nil) != row.refused {
				t.Errorf("parsed subject %q, start %d, error %v; want %q, %d, an error %t", subject, start, err, row.subject, row.start, row.refused)
			}
		})
	}
}
