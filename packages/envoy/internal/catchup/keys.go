package catchup

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
)

func probeKeys(ctx context.Context) error {
	kv, err := bus.OpenKeyValue(ctx, nil, nil, "probe")
	if err != nil {
		return err
	}
	_, err = kv.Put("key", nil)
	return err
}
