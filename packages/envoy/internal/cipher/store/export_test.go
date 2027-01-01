package store

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ordinarygrade"
)

// SettleOrdinaryGradeObservationWithProducer settles r with successor and a producer the test
// names, as FinishOrdinaryGradeObservation does with the producer the successor verified. It lets
// a test check the producer record without driving a forward to a completed job.
func (s *Store) SettleOrdinaryGradeObservationWithProducer(ctx context.Context, r OrdinaryGradeObservationReservation, successor []byte, producer ordinarygrade.PendingGrade) error {
	return s.settleOrdinaryGradeObservation(ctx, r, successor, false, &producer)
}
