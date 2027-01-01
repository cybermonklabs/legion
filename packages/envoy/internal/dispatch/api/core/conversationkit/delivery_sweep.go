package conversationkit

import (
	"cmp"
)

const deliverySweepBatch = 100

func (s *Server) SweepBatchSize() int { return cmp.Or(s.SweepBatch, deliverySweepBatch) }
