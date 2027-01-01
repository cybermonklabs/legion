package conversationkit

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

func MessageIndexRefusal(body string, origins text.Origins) error {
	_, err := refs.PlanItemIndex(refs.ItemIndex{}, refs.ItemMessage, "", body, origins, time.Time{}, nil, nil)
	return err
}
