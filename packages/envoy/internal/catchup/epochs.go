package catchup

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

const sourceHashDigits = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

type headEpoch struct {
	hash            string
	restored        bool
	restoredThrough uint64
	// origin is the bucket stream's identity read with the epoch, the bucket's logical generation,
	// which a commit written on this read names as its identity's origin.
	origin string
}

// sourceConsumerHash reproduces nats-server's source index hash so records can be tied to the
// epoch consumer named in their Nats-Stream-Source header.
func sourceConsumerHash(name string) string {
	sum := sha256.Sum256([]byte(name))
	hash := make([]byte, sourceHashBytes)
	for i := range hash {
		hash[i] = sourceHashDigits[int(sum[i])%len(sourceHashDigits)]
	}
	return string(hash)
}

func (s *Service) currentHeadEpoch(ctx context.Context, conn *bus.Client) (headEpoch, error) {
	status, err := conn.StreamStatus(ctx, contextRecordsStream, "")
	if err != nil {
		return headEpoch{}, fmt.Errorf("read %s recovery state: %w", contextRecordsStream, err)
	}
	notifications, err := conn.StreamStatus(ctx, bus.Stream, "")
	if err != nil {
		return headEpoch{}, fmt.Errorf("read the source of %s: %w", bus.Stream, err)
	}
	return headEpochOf(status, notifications)
}

func headEpochOf(status, notifications bus.StreamStatus) (headEpoch, error) {
	chain, err := listenerwire.DecodeRecoveryChain(contextRecordsStream, status.ID, status.Metadata)
	if err != nil {
		return headEpoch{}, fmt.Errorf("read %s recovery records: %w", contextRecordsStream, err)
	}
	epoch := uint64(1)
	current := headEpoch{origin: status.ID}
	if restore, ok := chain.Restore(); ok {
		epoch = restore.Epoch
		current.restored = true
		current.restoredThrough = restore.RestoredThrough
	}
	sourced, named, err := sourceEpoch(notifications.Sources)
	if err != nil {
		return headEpoch{}, err
	}
	if named {
		if sourced < epoch {
			return headEpoch{}, fmt.Errorf("%s sources %s through epoch %d, below the bucket's restore epoch %d", bus.Stream, contextRecordsStream, sourced, epoch)
		}
		epoch = sourced
	}
	current.hash = sourceConsumerHash(headSourceConsumerPrefix + strconv.FormatUint(epoch, 10))
	return current, nil
}

// sourceEpoch is the newest epoch whose consumer ENVOY_NOTIFICATIONS sources the bucket's stream
// through. A restore of either stream attaches the next epoch's consumer, and only a restore of
// the bucket records that epoch in the bucket's recovery record. named is false when no source of
// the bucket names a consumer.
func sourceEpoch(sources []bus.StreamSource) (uint64, bool, error) {
	var newest uint64
	named := false
	for _, source := range sources {
		if source.Name != contextRecordsStream || source.Consumer == "" {
			continue
		}
		raw, ok := strings.CutPrefix(source.Consumer, headSourceConsumerPrefix)
		epoch, err := strconv.ParseUint(raw, 10, 64)
		if !ok || err != nil || epoch == 0 {
			return 0, false, fmt.Errorf("%s sources %s through the consumer %q, which names no epoch", bus.Stream, contextRecordsStream, source.Consumer)
		}
		newest, named = max(newest, epoch), true
	}
	return newest, named, nil
}

func (e headEpoch) current(r headRecord) bool {
	return r.epoch == e.hash || (!e.restored && r.epoch == "")
}

func (e headEpoch) restoredValue(h head, record headRecord, held bool) bool {
	if !e.restored {
		return false
	}
	if h.revision <= e.restoredThrough {
		return true
	}
	// Reused revisions cannot prove a new commit or collection landed after the restore.
	return h.value != nil && h.value.Lost != "" && h.value.Collect == nil &&
		held && !record.marker && !e.current(record) &&
		record.revision > e.restoredThrough && record.revision > h.revision
}
