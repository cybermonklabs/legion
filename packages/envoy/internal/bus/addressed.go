package bus

import (
	"cmp"
	"errors"
	"fmt"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/natsconn"
)

const (
	acknowledgementPrefix = "$JS.ACK."
	flowControlPrefix     = "$JS.FC."
	flowControlSubjectMax = 1024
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
	eventline.APIError("deliveryAddress", "CONSUMER.INFO", err)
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

// OwnMessages is handler for a subscription on conn to the address that consumer delivers to: it is
// handed every message that consumer delivered, whatever headers it has, and no other. consumer is
// the name on the server.
func (c *Client) OwnMessages(conn *nats.Conn, stream, consumer string, handler nats.MsgHandler) nats.MsgHandler {
	return ownMessages(c.ownDeliveries(stream, consumer), conn, handler)
}

func ownMessages(own *natsconn.OwnDeliveries, conn *nats.Conn, handler nats.MsgHandler) nats.MsgHandler {
	return func(msg *nats.Msg) {
		if asked, control := serverControl(msg); control {
			stream, consumer := own.Reader()
			if namesFlowControl(asked, cmp.Or(conn.ConnectedDomain(), "_"), stream, consumer) {
				_ = conn.Publish(asked, nil)
			}
			return
		}
		if _, ok := own.Of(msg); ok {
			handler(msg)
		}
	}
}

func namesFlowControl(subject, domain, stream, consumer string) bool {
	rest, control := strings.CutPrefix(subject, flowControlPrefix)
	if !control || len(subject) > flowControlSubjectMax {
		return false
	}
	tokens := strings.Split(rest, ".")
	if len(tokens) == 5 && tokens[0] == domain {
		tokens = tokens[2:]
	}
	return len(tokens) == 3 && tokens[0] == stream && tokens[1] == consumer
}

func serverControl(msg *nats.Msg) (asked string, control bool) {
	if len(msg.Data) > 0 || msg.Header.Get("Status") != "100" || strings.HasPrefix(msg.Reply, acknowledgementPrefix) {
		return "", false
	}
	switch description := msg.Header.Get("Description"); {
	case description == "FlowControl Request" && msg.Reply != "":
		return msg.Reply, true
	case description == "Idle Heartbeat" && msg.Reply == "":
		return msg.Header.Get("Nats-Consumer-Stalled"), true
	}
	return "", false
}
