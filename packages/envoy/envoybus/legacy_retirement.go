package envoybus

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

// LegacyRelayRetirementReader owns a connection for Dispatch's read of its hub's retirement record.
type LegacyRelayRetirementReader struct {
	reader *bus.LegacyRelayRetirementReader
}

// ConnectLegacyRelayRetirement opens the reader using credentials from environment.
// Pass os.LookupEnv to use the process environment.
func ConnectLegacyRelayRetirement(name string, urls []string, environment func(string) (string, bool)) (*LegacyRelayRetirementReader, error) {
	reader, err := bus.ConnectLegacyRelayRetirementReader(urls, bus.WithName(name), bus.WithEnvironment(environment))
	if err != nil {
		return nil, err
	}
	return &LegacyRelayRetirementReader{reader: reader}, nil
}

// Read reads the exact legacy-relay key within ctx.
// A canonical put returns true; its headers do not authenticate the writer.
// No message returns false without an error. Every other invalid or unreadable answer returns an error.
func (r *LegacyRelayRetirementReader) Read(ctx context.Context) (listenerwire.LegacyRelayRetirementRecord, bool, error) {
	return r.reader.Read(ctx)
}

// Close closes the reader's connection.
func (r *LegacyRelayRetirementReader) Close() error { return r.reader.Close() }
