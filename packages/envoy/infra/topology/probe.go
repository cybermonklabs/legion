package topology

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

const probeSubject = "$JS.API.STREAM.CREATE." + topology.CIEventsStream

var probeBody = []byte("{")

var probeWait = 5 * time.Second

func probeRefusal(err error) bool {
	subject, ok := bus.RefusedPublishSubject(err)
	return ok && subject == probeSubject && errors.Is(err, nats.ErrPermissionViolation)
}

func probe(ctx context.Context, conn reconcile.Requester, refused <-chan error) (grant, string, error) {
	ctx, cancel := context.WithTimeout(ctx, probeWait)
	defer cancel()
	type answer struct {
		msg *nats.Msg
		err error
	}
	answered := make(chan answer, 1)
	go func() {
		msg, err := conn.RequestWithContext(ctx, probeSubject, probeBody)
		answered <- answer{msg, err}
	}()
	select {
	case violation := <-refused:
		cancel()
		<-answered
		return postCut, violation.Error(), nil
	case got := <-answered:
		select {
		case violation := <-refused:
			return postCut, violation.Error(), nil
		default:
		}
		if errors.Is(got.err, context.DeadlineExceeded) && ctx.Err() != nil {
			return 0, "", fmt.Errorf("the probe on %s had neither a JetStream answer nor the server's refusal within %s", probeSubject, probeWait)
		}
		if got.err != nil {
			return 0, "", fmt.Errorf("the probe on %s ended: %w", probeSubject, got.err)
		}
		var reply struct {
			Error *reconcile.APIError `json:"error"`
		}
		if err := json.Unmarshal(got.msg.Data, &reply); err != nil || reply.Error == nil {
			return 0, "", fmt.Errorf("the probe on %s was answered %q, which is no JetStream API error", probeSubject, got.msg.Data)
		}
		return preCut, "JetStream answered " + reply.Error.Error(), nil
	}
}
