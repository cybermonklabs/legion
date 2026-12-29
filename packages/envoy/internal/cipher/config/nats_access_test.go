package config

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/accesswire"
)

func encodedAccessKey(t *testing.T, curve elliptic.Curve) (*ecdsa.PrivateKey, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key, publicAccessKey(t, &key.PublicKey)
}

func publicAccessKey(t *testing.T, public any) string {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(der)
}

func TestDispatchAccessKeysReadOnlyConfiguredPublicKeys(t *testing.T) {
	t.Parallel()
	first, one := encodedAccessKey(t, elliptic.P256())
	second, two := encodedAccessKey(t, elliptic.P256())
	keys, err := parseDispatchAccessKeys(" " + one + ",\n" + two + "\t")
	if err != nil || keys == nil {
		t.Fatalf("configured rotation keys = %v, %v, want both public keys", keys, err)
	}
	body, err := accesswire.Encode(accesswire.List{})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []*ecdsa.PrivateKey{first, second} {
		signer, err := accesswire.NewSigner(key)
		if err != nil {
			t.Fatal(err)
		}
		record, err := signer.Record(10, body)
		if err != nil {
			t.Fatal(err)
		}
		if err := keys.VerifyRecord(record); err != nil {
			t.Fatalf("a configured key cannot verify a source record: %v", err)
		}
	}
	if keys, err := parseDispatchAccessKeys(""); err != nil || keys != nil {
		t.Fatalf("an unconfigured source = %v, %v, want nil", keys, err)
	}
}

func TestDispatchAccessKeysRefuseOtherKeyFormsWithoutPrintingThem(t *testing.T) {
	t.Parallel()
	private, good := encodedAccessKey(t, elliptic.P256())
	_, otherCurve := encodedAccessKey(t, elliptic.P384())
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	secret, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string]string{
		"malformed": "not*a*key", "other-curve": otherCurve, "rsa": publicAccessKey(t, &rsaKey.PublicKey),
		"private": base64.StdEncoding.EncodeToString(secret),
	} {
		t.Run(name, func(t *testing.T) {
			keys, err := parseDispatchAccessKeys(good + "," + raw)
			if err == nil || keys != nil || !strings.Contains(err.Error(), NATSAccessKeysVariable+" entry 2") || strings.Contains(err.Error(), raw) {
				t.Fatalf("invalid source key = %v, %v, want its setting and position alone", keys, err)
			}
		})
	}
}

func TestDispatchAccessConfigurationRequiresTheSourceAndAuthService(t *testing.T) {
	t.Parallel()
	_, key := encodedAccessKey(t, elliptic.P256())
	for name, row := range map[string]struct {
		settings map[string]string
		want     string
	}{
		"no source URL":   {map[string]string{NATSAccessKeysVariable: key}, "BROKER_PROJECT_ACCESS_URL"},
		"no auth service": {map[string]string{NATSAccessKeysVariable: key, "BROKER_PROJECT_ACCESS_URL": "https://dispatch.example", "BROKER_PROJECT_ACCESS_TOKEN_FILE": "/projection"}, "BROKER_NATS_URLS"},
	} {
		t.Run(name, func(t *testing.T) {
			e := validEnv()
			for setting, value := range row.settings {
				e[setting] = value
			}
			if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("configured source = %v, want a refusal naming %s", err, row.want)
			}
		})
	}
}
