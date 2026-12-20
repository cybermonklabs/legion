//go:build natslive

package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nkeys"
)

func prototypeEnvironment(t *testing.T) []string {
	t.Helper()
	key, err := nkeys.CreateUser()
	if err != nil {
		t.Fatal(err)
	}
	defer key.Wipe()
	seed, err := key.Seed()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "seed")
	if err := os.WriteFile(path, seed, 0600); err != nil {
		t.Fatal(err)
	}
	return []string{
		layoutSetting + "=scan", natsURLsSetting + "=nats://127.0.0.1:4222", credentialsFileSetting + "=" + path,
		holderSetting + "=replica-a", partitionsSetting + "=2", contextCapSetting + "=8", projectsSetting + "=INFRA",
		cipherURLSetting + "=http://127.0.0.1:8080", cipherTokenFileSetting + "=" + path,
	}
}

// ENVOY_FANOUT_BATCH is each partition's most decided sources above its committed checkpoint at
// once: unset, 256; a whole number of at least 1 as written; anything else refused, naming the
// setting.
func TestTheBatchSettingBoundsEachPartitionsUnsettledSources(t *testing.T) {
	v, err := readSettings(prototypeEnvironment(t))
	if err != nil {
		t.Fatal(err)
	}
	if got := armConfig(v, nil, nil).Batch; got != 256 {
		t.Fatalf("the arm's Batch with %s unset is %d, want 256", batchSetting, got)
	}
	for _, value := range []string{"1", "3", "4096"} {
		v, err := readSettings(append(prototypeEnvironment(t), batchSetting+"="+value))
		if err != nil {
			t.Fatalf("readSettings with %s=%s: %v", batchSetting, value, err)
		}
		if got := armConfig(v, nil, nil).Batch; strconv.Itoa(got) != value {
			t.Fatalf("the arm's Batch with %s=%s is %d", batchSetting, value, got)
		}
	}
	for _, value := range []string{"", "0", "-1", "1.5", "many", " 4", "4 "} {
		if _, err := readSettings(append(prototypeEnvironment(t), batchSetting+"="+value)); err == nil || !strings.Contains(err.Error(), batchSetting) {
			t.Fatalf("readSettings with %s=%q: %v; want an error naming that setting", batchSetting, value, err)
		}
	}
}
