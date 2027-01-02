package cipherclient

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
)

func TestDeviceLoginRefusesAReplacedLoginWithTheSameKey(t *testing.T) {
	t.Parallel()
	const broker = "http://127.0.0.1:12345"
	path := filepath.Join(t.TempDir(), "device-login.json")
	key := testKey(t)
	login := deviceLoginCorpusFields{
		Broker: broker, CredentialID: "first-fixture-id", RefreshToken: "fixture-refresh",
		ExpiresAt: time.Now().Add(time.Hour), AccessToken: "fixture-access",
		AccessExpiresAt: time.Now().Add(time.Hour), AccessLifeSeconds: 3600,
	}
	writeDeviceLoginSpendFile(t, path, key, login)
	identity, err := NewDeviceLoginIdentity(path, cipheraddr.New(broker), nil)
	if err != nil {
		t.Fatal("could not construct the device login")
	}
	if _, err := identity.Thumbprint(); err != nil {
		t.Fatal("could not bind the first login")
	}
	login.CredentialID = "second-fixture-id"
	writeDeviceLoginSpendFile(t, path, key, login)
	trades := 0
	err = identity.Spend(t.Context(), 0, func(string, string) error {
		trades++
		return nil
	})
	if trades != 0 || !errors.Is(err, ErrDeviceLoginReplaced) || !IsFinalRefusal(err) {
		t.Fatalf("a login replaced under the same key made %d trades, typed replacement refusal %t, final refusal %t; want zero, true and true",
			trades, errors.Is(err, ErrDeviceLoginReplaced), IsFinalRefusal(err))
	}
}
