//go:build envoyharnessrefusal

package main

// The load harness's answer_unrecorded fault (fault_refusal.go): a registration that names
// answer_unrecorded has its known-session record's write answered as lost to a record written
// since its admission, a race of writers the harness cannot time from outside the listener. The
// write itself ran, so the registration's session stands, as after a real loss.

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/session"
)

func init() {
	faultRefusalAnswerUnrecorded = func(r *http.Request, err error) error {
		if !faultRefusalNamed(r, refusedAnswerUnrecorded) {
			return err
		}
		return fmt.Errorf("the load harness's fault build planted it: %w: %w", session.ErrPrincipalUnrecorded, session.ErrRecordWrittenSince)
	}
}
