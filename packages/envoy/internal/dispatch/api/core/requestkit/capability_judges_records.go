package requestkit

import (
	"errors"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func MissingNodeUnreadable(err error) error {
	var refusal *apicode.Refused
	if errors.As(err, &refusal) && refusal.Code.Status() == http.StatusNotFound {
		return core.ErrStepTargetUnreadable
	}
	return err
}
