//go:build !legion_stagefault

package intake

import "github.com/nats-io/nats.go/jetstream"

func OwnerFaultsFileFromEnv() string { return "" }

type wakeHolds struct{}

func newWakeHolds(ConsumerSpec, jetstream.JetStream) *wakeHolds { return nil }
func (*wakeHolds) close()                                       {}
func (*wakeHolds) holds(*jetstream.MsgMetadata) bool            { return false }
func (*wakeHolds) acknowledge(_ jetstream.Msg, _ *jetstream.MsgMetadata, ack, _ func() bool, _ func()) bool {
	return ack()
}
