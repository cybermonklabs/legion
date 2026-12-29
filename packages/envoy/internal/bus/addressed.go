package bus

import (
	"errors"
	"fmt"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natsconn"
)

const (
	acknowledgementPrefix = "$JS.ACK."
	flowControlPrefix     = "$JS.FC."
)

// PushConsumer names a consumer that delivers to an address of its own. Subscribe asks the server
// for the address where DeliverSubject is empty, and refuses a consumer that another subscription
// holds; with DeliverSubject given it asks nothing.
type PushConsumer struct {
	Stream, Name                  string
	FilterSubject, DeliverSubject string
}

func deliveryAddress(consumer PushConsumer, js nats.JetStreamContext) (string, error) {
	if consumer.DeliverSubject != "" {
		return consumer.DeliverSubject, nil
	}
	info, err := unwatchedJetStream(js).ConsumerInfo(consumer.Stream, consumer.Name)
	if err != nil {
		return "", err
	}
	switch config := info.Config; {
	case config.FilterSubject != "" && config.FilterSubject != consumer.FilterSubject:
		return "", nats.ErrSubjectMismatch
	case config.DeliverSubject == "":
		return "", nats.ErrPullSubscribeRequired
	case config.DeliverGroup != "":
		return "", fmt.Errorf("cannot create a subscription for a consumer with a deliver group %q", config.DeliverGroup)
	case info.PushBound:
		return "", errors.New("consumer is already bound to a subscription")
	default:
		return config.DeliverSubject, nil
	}
}

func storedMessages(own *natsconn.OwnDeliveries, conn *nats.Conn, handler nats.MsgHandler) nats.MsgHandler {
	return func(msg *nats.Msg) {
		if asked, control := serverControl(msg); control {
			if strings.HasPrefix(asked, flowControlPrefix) {
				_ = conn.Publish(asked, nil)
			}
			return
		}
		if _, ok := own.Of(msg); ok {
			handler(msg)
		}
	}
}

func serverControl(msg *nats.Msg) (asked string, control bool) {
	if len(msg.Data) > 0 || msg.Header.Get("Status") != "100" || strings.HasPrefix(msg.Reply, acknowledgementPrefix) {
		return "", false
	}
	if msg.Reply != "" {
		return msg.Reply, true
	}
	return msg.Header.Get("Nats-Consumer-Stalled"), true
}
