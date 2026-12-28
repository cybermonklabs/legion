package envoybus

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
)

const (
	PrivacyAnswerOpen       string = bus.PrivacyAnswerOpen
	PrivacyAnswerRestricted string = bus.PrivacyAnswerRestricted
)

// PrivacyAnswerKind says what the bucket's leader holds for the answer. Only PrivacyAnswerPut
// carries a value that a client wrote.
type PrivacyAnswerKind uint8

const (
	PrivacyAnswerAbsent        PrivacyAnswerKind = PrivacyAnswerKind(bus.LeaderAbsent)
	PrivacyAnswerMarker        PrivacyAnswerKind = PrivacyAnswerKind(bus.LeaderMarker)
	PrivacyAnswerServerWritten PrivacyAnswerKind = PrivacyAnswerKind(bus.LeaderServerWritten)
	PrivacyAnswerPut           PrivacyAnswerKind = PrivacyAnswerKind(bus.LeaderPut)
)

type PrivacyAnswer struct {
	client *bus.Client
}

type PrivacyAnswerEntry struct {
	Kind     PrivacyAnswerKind
	Revision uint64
	Value    []byte
}

func ConnectPrivacyAnswer(name string, urls []string, environment func(string) (string, bool)) (*PrivacyAnswer, error) {
	client, err := connectInBackground(name, urls, environment)
	if err != nil {
		return nil, err
	}
	return &PrivacyAnswer{client: client}, nil
}

func connectInBackground(name string, urls []string, environment func(string) (string, bool)) (*bus.Client, error) {
	return bus.Connect(urls, bus.WithName(name), bus.WithEnvironment(environment),
		bus.WithConnectInBackground(), bus.WithSilentCutDetection())
}

// WithLockHeld marks requests made while the caller holds a database lock: where the connection is
// down, such a request sends nothing and fails at once rather than waiting for it to return.
func WithLockHeld(ctx context.Context) context.Context { return bus.WithLockHeld(ctx) }

func (p *PrivacyAnswer) Connected() bool { return p.client.Connected() }

func (p *PrivacyAnswer) Close() { p.client.Close() }

// Read reads the answer from the bucket's leader and creates no storage.
func (p *PrivacyAnswer) Read(ctx context.Context) (PrivacyAnswerEntry, error) {
	entry, err := bus.ReadPrivacyAnswer(ctx, p.client)
	return PrivacyAnswerEntry{Kind: PrivacyAnswerKind(entry.Kind), Revision: entry.Revision, Value: entry.Value}, err
}

// Write puts an answer unconditionally when previous is nil, otherwise at exactly that revision.
func (p *PrivacyAnswer) Write(ctx context.Context, value string, previous *uint64) (uint64, error) {
	return bus.WritePrivacyAnswer(ctx, p.client, value, previous)
}

// PrivacyAnswerMoved reports whether err is Write's refusal of a value because the answer had left its previous revision.
func PrivacyAnswerMoved(err error) bool { return bus.IsCASConflict(err) }
