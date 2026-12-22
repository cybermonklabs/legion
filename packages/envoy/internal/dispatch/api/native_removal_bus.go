package api

import (
	"context"

	"github.com/sjawhar/envoy/envoybus"
)

// busServedReader is the ServedReader of a process with NATS: the read of catch-up's served key
// that Envoy's package publishes, and nothing else of catch-up's store.
type busServedReader struct {
	reader *envoybus.CatchupServedReader
}

// NewBusServedReader is the read of catch-up's served key through reader, the connection
// envoybus.ConnectCatchupServed made, which its caller closes.
func NewBusServedReader(reader *envoybus.CatchupServedReader) ServedReader {
	return busServedReader{reader: reader}
}

// ReadServed answers true for envoybus.CatchupServedPresent alone, false for
// envoybus.CatchupServedAbsent, and the read's error for any other answer, a missing bucket among
// them.
func (r busServedReader) ReadServed(ctx context.Context) (bool, error) {
	answer, err := r.reader.Read(ctx)
	if err != nil {
		return false, err
	}
	return answer == envoybus.CatchupServedPresent, nil
}
