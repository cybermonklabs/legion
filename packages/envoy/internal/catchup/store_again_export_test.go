package catchup

// SetHeaderBoundsForTest holds each write of envoy_context_records that s sends to the header bounds
// base, line and batch in place of R7's (headerBounds).
func SetHeaderBoundsForTest(s *Service, base, line, batch int) {
	s.headerBounds.Store(&headerBounds{base: base, line: line, batch: batch})
}

// ErrHeaderBlockAboveBound is wrapped by a write of envoy_context_records refused before it was sent,
// because its header block is above its declared bound (errHeaderBound).
var ErrHeaderBlockAboveBound = errHeaderBound

// HeaderBlockBytes is the bytes header takes as a stream stores it (headerBlockBytes).
func HeaderBlockBytes(header map[string][]string) int { return headerBlockBytes(header) }
