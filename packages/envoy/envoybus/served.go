package envoybus

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
)

// CatchupServed is what Dispatch's read of catch-up's served key answers.
type CatchupServed uint8

const (
	// CatchupServedAbsent is a served key that holds no message, or a delete or purge marker.
	CatchupServedAbsent CatchupServed = CatchupServed(bus.ServedAbsent)
	// CatchupServedPresent is catch-up's own marker on the served key.
	CatchupServedPresent CatchupServed = CatchupServed(bus.ServedPresent)
)

// CatchupServedReader owns a connection dedicated to Dispatch's read of catch-up's served key.
type CatchupServedReader struct {
	reader *bus.ServedReader
}

// ConnectCatchupServed opens the reader's connection using the credentials in environment, such as
// NATS_SERVICE_TOKEN_FILE. Pass os.LookupEnv to use the process environment. A nonempty inboxPrefix
// names its reply inboxes; an empty prefix keeps nats.go's default.
func ConnectCatchupServed(name string, urls []string, environment func(string) (string, bool), inboxPrefix string) (*CatchupServedReader, error) {
	options := []bus.ConnectOption{bus.WithName(name), bus.WithEnvironment(environment)}
	if inboxPrefix != "" {
		options = append(options, bus.WithInboxPrefix(inboxPrefix))
	}
	reader, err := bus.ConnectServedReader(urls, options...)
	if err != nil {
		return nil, err
	}
	return &CatchupServedReader{reader: reader}, nil
}

// Read sends one direct get of the served key, the one read of catch-up's bucket that Dispatch's
// grant holds, and waits for its answer within ctx. It answers CatchupServedPresent for catch-up's
// own marker alone, CatchupServedAbsent for no marker, and an error for any other answer.
func (r *CatchupServedReader) Read(ctx context.Context) (CatchupServed, error) {
	answer, err := r.reader.Read(ctx)
	return CatchupServed(answer), err
}

// Close closes the reader's connection.
func (r *CatchupServedReader) Close() error { return r.reader.Close() }
