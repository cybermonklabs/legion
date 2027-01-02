package consumernames

import (
	"errors"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
)

func sessionConfig() Config {
	naming := SessionNaming()
	return Config{Prefix: naming.Prefix, Fixed: naming.Fixed, Metadata: naming.Metadata, CheckKey: naming.CheckKey, CreateBound: testCreateBound}
}

func TestSessionNamingTakesOnlyTheSessionsOwnFixedNameAsAReplacesOldName(t *testing.T) {
	names := New(sessionConfig())
	for _, c := range []struct {
		name, old string
		served    bool
	}{
		{"a convert's open replace of s-ses-A", "s-ses-A", true},
		{"another session's fixed name as the old name", "s-ses-B", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			record := Record{Start: 3, Op: &Op{Kind: OpReplace, Old: c.old, Candidate: "session~B", ReservedAt: testEpoch}}
			err := names.check("ses-A", record)
			if c.served && err != nil || !c.served && !errors.Is(err, ErrMalformedRecord) {
				t.Fatalf("the check of ses-A's %+v with the old name %s = %v; want served %t", record, c.old, err, c.served)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestSessionNamingOwnsOnlyTheSessionsConsumers(t *testing.T) {
	names := New(sessionConfig())
	consumer := func(name string, metadata map[string]string) *jetstream.ConsumerInfo {
		return &jetstream.ConsumerInfo{Name: name, Config: jetstream.ConsumerConfig{Durable: name, Metadata: metadata}}
	}
	for _, c := range []struct {
		name  string
		info  *jetstream.ConsumerInfo
		owned bool
	}{
		{"its own consumer", consumer("session~A", map[string]string{LogicalMetadataKey: "ses-A", SessionIDMetadataKey: "ses-A"}), true},
		{"its fixed consumer, unmarked", consumer("s-ses-A", nil), true},
		{"another session's consumer", consumer("session~A", map[string]string{LogicalMetadataKey: "ses-B", SessionIDMetadataKey: "ses-B"}), false},
		{"an unmarked fresh consumer", consumer("session~A", nil), false},
	} {
		if err := names.Owns("ses-A", c.info); c.owned && err != nil || !c.owned && !errors.Is(err, ErrMalformedRecord) {
			t.Errorf("%s: Owns = %v; want owned %t", c.name, err, c.owned)
		}
	}
}
