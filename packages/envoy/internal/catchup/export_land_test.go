package catchup

import "context"

// AdmissionCountForTest is admission's count of session sid's contexts other than cid: the entries
// of its slot record (readSlots) that name another context, read on s's storage connection.
func AdmissionCountForTest(ctx context.Context, s *Service, sid, cid string) (int, error) {
	slots, _, err := s.readSlots(ctx, s.store, sid)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, slot := range slots.Slots {
		if slot.Context != cid {
			n++
		}
	}
	return n, nil
}
