package dispatchsettings

import (
	"errors"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

func personIdentity(record *signInRecord, flow *signInFlow, held *hookkit.Held) (personSource, error) {
	return nil, errors.New("the person sign-in is not ported yet")
}
