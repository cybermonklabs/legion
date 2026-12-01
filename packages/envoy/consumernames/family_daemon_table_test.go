// The daemon consumer table's test is an external test package: natsgrant, which holds the table,
// imports consumernames, so an internal test of consumernames that imported natsgrant would be an
// import cycle.
package consumernames_test

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/natsgrant"
)

// A daemon's store takes the name of every consumer of the daemon's table
// (natsgrant.DaemonConsumers), the private ones among them, as a key, since the daemon keeps a
// record for each on fresh names, and takes no probe's name, since a probe keeps none: the key
// rule's kinds are the table's. Before, the kinds were dispatch, github, wake and ready alone, and
// a fresh daemon's create of a private consumer was refused as ErrInvalidKey.
func TestDaemonKeysAreTheDaemonsConsumerTable(t *testing.T) {
	rows, err := natsgrant.DaemonConsumers("PUB")
	if err != nil {
		t.Fatal(err)
	}
	family, err := consumernames.DaemonFamily("PUB")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if _, err := consumernames.FamilyNaming(family, row.Name); err != nil {
			t.Errorf("FamilyNaming(%s, %s) = %v, want the table's consumer taken as a key", family, row.Name, err)
		}
		if row.Probe == "" {
			continue
		}
		if _, err := consumernames.FamilyNaming(family, row.Probe); !errors.Is(err, consumernames.ErrInvalidKey) {
			t.Errorf("FamilyNaming(%s, %s) = %v, want ErrInvalidKey: a probe keeps no record", family, row.Probe, err)
		}
	}
}
