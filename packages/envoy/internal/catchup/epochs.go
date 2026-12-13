package catchup

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strconv"

	"github.com/sjawhar/envoy/listenerwire"
)

const sourceHashDigits = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

type headEpoch struct {
	hash            string
	restored        bool
	restoredThrough uint64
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

func (s *Service) currentHeadEpoch(ctx context.Context) (headEpoch, error) {
	status, err := s.store.StreamStatus(ctx, contextRecordsStream, "")
	if err != nil {
		return headEpoch{}, fmt.Errorf("read %s recovery state: %w", contextRecordsStream, err)
	}
	chain, err := listenerwire.DecodeRecoveryChain(contextRecordsStream, status.ID, status.Metadata)
	if err != nil {
		return headEpoch{}, fmt.Errorf("read %s recovery records: %w", contextRecordsStream, err)
	}
	epoch := uint64(1)
	current := headEpoch{}
	if restore, ok := chain.Restore(); ok {
		epoch = restore.Epoch
		current.restored = true
		current.restoredThrough = restore.RestoredThrough
	}
	current.hash = sourceConsumerHash(headSourceConsumerPrefix + strconv.FormatUint(epoch, 10))
	return current, nil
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
