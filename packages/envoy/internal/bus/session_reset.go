package bus

import (
	"context"
	"fmt"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/natsversion"
)

func serverResetsConsumers(version string) bool {
	major, minor, _, _, ok := natsversion.Parse(version)
	return ok && (major > 2 || major == 2 && minor >= 14)
}

func (s *SessionConsumers) reset(ctx context.Context, name string, seq uint64) error {
	request := struct {
		Seq uint64 `json:"seq"`
	}{seq}
	var response struct {
		Error *jetstream.APIError `json:"error"`
	}
	err := s.client.consumerRequest(ctx, consumerAPI("RESET", name), request, &response)
	if err == nil && response.Error != nil {
		err = response.Error
	}
	if err != nil {
		return fmt.Errorf("bus: reset session consumer %s to %d: %w", name, seq, err)
	}
	return nil
}
