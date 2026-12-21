package catchup

import (
	"context"
	"math"
)

// AdmissionCountForTest is admission's count of the registered contexts of session sid other than
// cid (registeredElsewhere), read on s's storage connection.
func AdmissionCountForTest(ctx context.Context, s *Service, sid, cid string) (int, error) {
	return s.registeredElsewhere(ctx, s.store, sid, cid, math.MaxUint64)
}
