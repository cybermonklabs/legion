package main

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
)

func TestZZServe(t *testing.T) {
	rig := zzStart(t, issuelistseed.Production)
	stop := os.Getenv("ZZ_STOP")
	line := fmt.Sprintf("head=%d base=%d project=%s priority=%s db=%s\n", rig.pair.head.port, rig.pair.base.port, rig.corpus.LargestProject, rig.corpus.Priorities[0].ID, rig.database.Pool.Config().ConnConfig.Database)
	if err := os.WriteFile(stop+".up", []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(40 * time.Minute); time.Now().Before(end); time.Sleep(time.Second) {
		if _, err := os.Stat(stop); err == nil {
			return
		}
	}
}
