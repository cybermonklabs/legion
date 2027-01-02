package config

import (
	"crypto/ed25519"
	"encoding/base64"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTheSignInListIsReadWithItsNameAndItsKeysOrNotAtAll(t *testing.T) {
	t.Parallel()
	first, second := make([]byte, ed25519.PublicKeySize), make([]byte, ed25519.PublicKeySize)
	second[0] = 1
	one, two := "k1="+base64.RawURLEncoding.EncodeToString(first), "k2="+base64.RawURLEncoding.EncodeToString(second)
	const address, source = "https://signin.example.com/ends", "example-signin"
	hub := []string{"n1"}
	for name, row := range map[string]struct {
		url, source, keys string
		servers           []string
		want              SignInList
		refused           string
	}{
		"unset":              {servers: hub},
		"unset-without-cuts": {},
		"two-keys": {url: " " + address + " ", source: source, keys: one + ", " + two, servers: hub,
			want: SignInList{URL: address, Source: source, Keys: map[string]ed25519.PublicKey{"k1": first, "k2": second}}},
		"this-machine": {url: "http://127.0.0.1:8080", source: source, keys: one, servers: hub,
			want: SignInList{URL: "http://127.0.0.1:8080", Source: source, Keys: map[string]ed25519.PublicKey{"k1": first}}},
		"no-encryption":   {url: "http://signin.example.com", source: source, keys: one, servers: hub, refused: NATSSignInListURLVariable},
		"no-cut":          {url: address, source: source, keys: one, refused: NATSServerNamesVariable},
		"no-address":      {source: source, keys: one, servers: hub, refused: NATSSignInListURLVariable},
		"no-source":       {url: address, keys: one, servers: hub, refused: NATSSignInListSourceVariable},
		"no-key":          {url: address, source: source, servers: hub, refused: NATSSignInListKeysVariable},
		"no-host":         {url: "https:///ends", source: source, keys: one, servers: hub, refused: NATSSignInListURLVariable},
		"another-scheme":  {url: "nats://signin.example.com", source: source, keys: one, servers: hub, refused: NATSSignInListURLVariable},
		"a-password":      {url: "https://a:secret@signin.example.com", source: source, keys: one, servers: hub, refused: NATSSignInListURLVariable},
		"a-key-of-no-id":  {url: address, source: source, keys: one[2:], servers: hub, refused: "entry 1"},
		"a-short-key":     {url: address, source: source, keys: one + " k2=AAAA", servers: hub, refused: "entry 2"},
		"one-id-two-keys": {url: address, source: source, keys: one + "," + "k1=" + two[3:], servers: hub, refused: "entry 2"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			settings := NATSCallout{ServerNames: row.servers}
			err := loadNATSSignInList(env(map[string]string{
				NATSSignInListURLVariable: row.url, NATSSignInListSourceVariable: row.source, NATSSignInListKeysVariable: row.keys,
			}), &settings)
			if row.refused != "" {
				require.ErrorContains(t, err, row.refused)
				require.NotContains(t, err.Error(), "secret")
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, row.want, settings.SignInList)
			require.Equal(t, row.want.URL != "", settings.SignInList.On())
		})
	}
}

func TestTheSignInListIsRefusedWithoutAHub(t *testing.T) {
	e := validEnv()
	e[NATSSignInListURLVariable], e[NATSSignInListSourceVariable] = "https://signin.example.com", "example-signin"
	e[NATSSignInListKeysVariable] = "k1=" + base64.RawURLEncoding.EncodeToString(make([]byte, ed25519.PublicKeySize))
	_, err := Load(env(e))
	require.ErrorContains(t, err, NATSServerNamesVariable)
}
