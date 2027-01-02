package requestkit

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
)

func AuthorizeKeyedBeforeRun(authorize func(http.ResponseWriter, *http.Request) bool, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, present, _ := core.RequestKeyHeader(r); present && !authorize(w, r) {
			return
		}
		handler(w, r)
	}
}

// WithinGoingRun admits it and writeRequestFields digests it: the parsed uuid's own spelling, where
func GoingRunNamed(named []string) (string, bool) {
	if len(named) != 1 {
		return "", false
	}
	parsed, err := uuid.Parse(named[0])
	if err != nil {
		return "", false
	}
	return parsed.String(), true
}

// GoingRunRefused is a request whose run WithinGoingRun refused and left to its Idempotency-Key,
// key, which login's key row or the route (KeepsDecision) held an answer for when WithinGoingRun
// looked: the key layer answers
type GoingRunRefused struct {
	Login, Key string `json:"-" dispatch:"private"`
}

type GoingRunRefusedKey struct{}
