package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
		dispatchURLSetting + "=http://127.0.0.1:8081", dispatchTokenFileSetting + "=" + path,
	}
}

// ENVOY_FANOUT_FENCE_REFRESH_EVERY is how often each owner the arm runs, the router among them,
// stores a new version of its fences: unset, 24h, the store's own interval; a Go duration of at
// least 1s as written; anything else refused, naming the setting.
func TestTheFenceRefreshSettingIsEachOwnersFenceRefreshInterval(t *testing.T) {
	v, err := readSettings(prototypeEnvironment(t))
	if err != nil {
		t.Fatal(err)
	}
	if got := armConfig(v, nil, nil, nil, nil).FenceRefreshEvery; got != 24*time.Hour {
		t.Fatalf("the owners' FenceRefreshEvery with %s unset is %s, want 24h", fenceRefreshEverySetting, got)
	}
	for value, want := range map[string]time.Duration{"1s": time.Second, "90s": 90 * time.Second, "2m30s": 150 * time.Second} {
		v, err := readSettings(append(prototypeEnvironment(t), fenceRefreshEverySetting+"="+value))
		if err != nil {
			t.Fatalf("readSettings with %s=%s: %v", fenceRefreshEverySetting, value, err)
		}
		if got := armConfig(v, nil, nil, nil, nil).FenceRefreshEvery; got != want {
			t.Fatalf("the owners' FenceRefreshEvery with %s=%s is %s, want %s", fenceRefreshEverySetting, value, got, want)
		}
	}
	for _, value := range []string{"", "0", "0s", "999ms", "-1s", "soon", " 2s"} {
		if _, err := readSettings(append(prototypeEnvironment(t), fenceRefreshEverySetting+"="+value)); err == nil || !strings.Contains(err.Error(), fenceRefreshEverySetting) {
			t.Fatalf("readSettings with %s=%q: %v; want an error naming that setting", fenceRefreshEverySetting, value, err)
		}
	}
}

// ENVOY_FANOUT_SOURCE_CHECK turns on each owner's publisher-source check: unset or off, the check is
// off; on, it is on. Either way the owners judge by the contracts' lane table, which refuses github
// on a session's direct mail and allows it on a repository's events. Anything else is refused,
// naming the setting.
func TestTheSourceCheckSettingTurnsOnEachOwnersCheck(t *testing.T) {
	for _, row := range []struct {
		environ []string
		want    bool
	}{
		{prototypeEnvironment(t), false},
		{append(prototypeEnvironment(t), sourceCheckSetting+"=off"), false},
		{append(prototypeEnvironment(t), sourceCheckSetting+"=on"), true},
	} {
		v, err := readSettings(row.environ)
		if err != nil {
			t.Fatalf("readSettings of %v: %v", row.environ, err)
		}
		cfg := armConfig(v, nil, nil, nil, nil)
		if cfg.SourceCheck != row.want {
			t.Fatalf("the owners' SourceCheck with %v is %t, want %t", row.environ[len(row.environ)-1], cfg.SourceCheck, row.want)
		}
		if cfg.PublisherSourceAllowed == nil || cfg.PublisherSourceAllowed("github", "notifications.agent.INFRA.ses_a") || !cfg.PublisherSourceAllowed("github", "notifications.github.acme.widget.push") {
			t.Fatalf("the owners' table with %v is not the contracts' lane table", row.environ[len(row.environ)-1])
		}
	}
	for _, value := range []string{"", "ON", "Off", "true", "1", " on", "on "} {
		if _, err := readSettings(append(prototypeEnvironment(t), sourceCheckSetting+"="+value)); err == nil || !strings.Contains(err.Error(), sourceCheckSetting) {
			t.Fatalf("readSettings with %s=%q: %v; want an error naming that setting", sourceCheckSetting, value, err)
		}
	}
}
