//go:build !legion_stagefault

package intake

import (
	"github.com/nats-io/nats.go/jetstream"
)

func stagedBacklogDelivery(ConsumerSpec, IssueHint, jetstream.Msg, *jetstream.MsgMetadata) {}
