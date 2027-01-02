package resultkit

import (
	"regexp"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var CheckResultRequest = regexp.MustCompile(`^(step|delivery)/[A-Za-z0-9._:-]{1,128}$`)

func SessionOf(actor model.Actor) string {
	if actor.Kind == "session" {
		return actor.ID
	}
	return ""
}
