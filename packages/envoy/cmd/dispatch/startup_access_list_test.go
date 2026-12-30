package main

import (
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

const (
	accessListTestKey    = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAE"
	accessListTestPublic = "MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEaxfR8uEsQkf4vOblY6RA8ncDfYEt6zOg9KE5RdiYwpZP40Li/hp/m47n60p8D54WK84zV2sxXs7LtkBoN79R9Q=="
)

func TestAServerKeepsTheAccessListOutsideOnlyWithItsMachineID(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		machine string
		line    lineWant
		keeps   bool
	}{
		{"with it", "example-dispatch", logLine("dispatch: signs the access list").holding("public_key", accessListTestPublic), true},
		{"without it", "", logLine("dispatch: gives no access list and keeps none outside its database").holding("reason", machineIDSetting+" is not set"), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newRestoredStart(t)
			_, js := streamCheckBus(t, s.admin)
			for _, declared := range topology.Declared() {
				if declared.Bucket != nil && declared.Bucket.Bucket == bus.AccessListBucket {
					config := declared.Config()
					config.Replicas, config.Storage = 1, nats.MemoryStorage
					if _, err := js.AddStream(&config); err != nil {
						t.Fatal(err)
					}
				}
			}
			s.env = map[string]string{accessListKeySetting: accessListTestKey, machineIDSetting: row.machine}
			process, _ := s.start(t, s.nats)
			testwait.Eventually(t, "the start's line on the access list", func() bool { return process.loggedLine(row.line) })
			if row.keeps {
				testwait.Eventually(t, "the list outside", func() bool {
					message, err := js.GetLastMsg("KV_"+bus.AccessListBucket, "$KV."+bus.AccessListBucket+"."+bus.AccessListKey)
					return err == nil && len(message.Data) > 0
				})
				return
			}
			s.awaitRegistered(t)
			info, err := js.StreamInfo("KV_" + bus.AccessListBucket)
			if err != nil {
				t.Fatal(err)
			}
			var numbered int
			if err := s.database.Pool.QueryRow(t.Context(), `select count(*) from access_lists`).Scan(&numbered); err != nil {
				t.Fatal(err)
			}
			if info.State.LastSeq != 0 || numbered != 0 {
				t.Fatalf("a server without a machine id wrote %d lists outside and numbered %d", info.State.LastSeq, numbered)
			}
		})
	}
}
