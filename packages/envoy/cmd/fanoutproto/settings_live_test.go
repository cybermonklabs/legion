//go:build natslive

package main

import (
	"os"
	"path/filepath"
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
		mailboxesSoftLimitSetting + "=10000000", notificationsSoftLimitSetting + "=20000000", readingAgeSetting + "=1s",
		mailboxesWriterBytesSetting + "=123456", notificationsWriterBytesSetting + "=654321",
	}
}

func TestEachStreamRequiresItsOwnWriterBytes(t *testing.T) {
	for _, name := range []string{mailboxesWriterBytesSetting, notificationsWriterBytesSetting} {
		for _, value := range []string{"missing", "", "0", "-1", "not-bytes", "1.5", "18446744073709551616"} {
			t.Run(name+"="+value, func(t *testing.T) {
				env := prototypeEnvironment(t)
				for i, entry := range env {
					if strings.HasPrefix(entry, name+"=") {
						env[i] = name + "=" + value
						if value == "missing" {
							env = append(env[:i], env[i+1:]...)
							break
						}
					}
				}
				if _, err := readSettings(env); err == nil || !strings.Contains(err.Error(), name) {
					t.Fatalf("readSettings with invalid %s: %v; want an error naming that setting", name, err)
				}
			})
		}
	}
	v, err := readSettings(prototypeEnvironment(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg := armConfig(v, nil, nil)
	if cfg.Mailboxes.WriterBytes != 123456 || cfg.Notifications.WriterBytes != 654321 {
		t.Fatalf("writer bytes: mailboxes %d, notifications %d", cfg.Mailboxes.WriterBytes, cfg.Notifications.WriterBytes)
	}
}
