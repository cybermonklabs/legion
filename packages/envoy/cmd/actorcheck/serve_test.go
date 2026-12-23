package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestConfigRejectsAmbiguities(t *testing.T) {
	const replay = `,"replay":{"nats_url":"nats://127.0.0.1:4222"}`
	const withoutReplay = `{"listen":"127.0.0.1:0","cipher_url":"http://127.0.0.1:9050","cipher_account_token_file":"/var/run/cipher/token","local_origins":["https://relay.production.example"],"mapping_issuer":"cipher-actor:production"`
	const valid = withoutReplay + replay + `}`
	if _, err := decodeConfig([]byte(valid)); err != nil {
		t.Fatalf("valid config refused: %v", err)
	}
	for _, tc := range []struct{ name, json string }{
		{"replay_bucket_override", strings.Replace(valid, `"replay":{`, `"replay":{"bucket":"other_bucket",`, 1)},
		{"unknown_key", strings.Replace(valid, `"mapping_issuer"`, `"mapping_issure"`, 1)},
		{"duplicate_key", strings.Replace(valid, `"listen"`, `"listen":"127.0.0.1:2","listen"`, 1)},
		{"trailing_value", valid + `{}`},
		{"public_plaintext_cipher", strings.Replace(valid, `http://127.0.0.1:9050`, `http://cipher.example`, 1)},
		{"nonloopback_without_tls", strings.Replace(valid, `127.0.0.1:0`, `0.0.0.0:8443`, 1)},
		{"loopback_without_replay", withoutReplay + `}`},
		{"nonloopback_without_replay", strings.Replace(withoutReplay, `127.0.0.1:0`, `0.0.0.0:8443`, 1) + `,"tls_cert_file":"cert","tls_key_file":"key"}`},
		{"delegation_overlap", strings.TrimSuffix(valid, `}`) + `,"delegates":{"https://relay.production.example":{"url":"https://peer.example/v1/check","audience":"https://peer.example","mapping_issuer":"cipher-actor:staging"}}}`},
		{"ingress_with_outgoing_delegation", strings.TrimSuffix(valid, `}`) + `,"delegates":{"https://out.example":{"url":"https://peer.example/v1/check","audience":"https://peer.example","mapping_issuer":"cipher-actor:staging"}},"remote":{"listen":"127.0.0.1:0","tls_cert_file":"cert","tls_key_file":"key","audience":"https://this.example","caller_email":"actorcheck@project.iam.gserviceaccount.com","origins":["https://in.example"]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decodeConfig([]byte(tc.json)); err == nil {
				t.Fatal("accepted invalid configuration")
			}
		})
	}
}

func TestReplayTransportAllowsOnlyThePrivatePlaintextHub(t *testing.T) {
	const hub = "nats://envoy-hub.envoy.svc.cluster.local:4222"
	const credential = "/var/run/actorcheck/nats/token"
	for _, test := range []struct {
		name, address, tokenFile string
		wantOK                   bool
	}{
		{"cluster_hub", hub, credential, true},
		{"cluster_hub_without_identity", hub, "", false},
		{"cluster_hub_wrong_port", "nats://envoy-hub.envoy.svc.cluster.local:4223", credential, false},
		{"other_cluster_service", "nats://other.envoy.svc.cluster.local:4222", credential, false},
		{"public_plaintext", "nats://nats.example.com:4222", credential, false},
		{"public_tls", "tls://nats.example.com:4222", credential, true},
		{"isolated_loopback", "nats://127.0.0.1:4222", "", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := replayConfig{NATSURL: test.address, NATSTokenFile: test.tokenFile}
			if err := cfg.validate(); (err == nil) != test.wantOK {
				t.Fatalf("replay configuration accepted = %t, want %t: %v", err == nil, test.wantOK, err)
			}
		})
	}
}

func TestCertificateChangesWithoutListenerRestart(t *testing.T) {
	dir := t.TempDir()
	for _, serial := range []int64{1, 2} {
		writeKeypair(t, dir, serial)
	}
	if err := os.Symlink("1", filepath.Join(dir, "..data")); err != nil {
		t.Fatal(err)
	}
	cfg := listenerConfig{TLSCertFile: filepath.Join(dir, "..data", "tls.crt"), TLSKeyFile: filepath.Join(dir, "..data", "tls.key")}
	cert, err := loadCertificate(cfg)
	if err != nil {
		t.Fatal(err)
	}
	assertSerial := func(want int64) {
		t.Helper()
		got, err := cert.get(nil)
		if err != nil || got.Leaf.SerialNumber.Int64() != want {
			t.Fatalf("certificate did not load serial %d: %v", want, err)
		}
	}
	assertSerial(1)
	if err := os.Symlink("2", filepath.Join(dir, "next")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "next"), filepath.Join(dir, "..data")); err != nil {
		t.Fatal(err)
	}
	assertSerial(2)
}

func writeKeypair(t *testing.T, root string, serial int64) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(serial), DNSNames: []string{"localhost"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, leaf, leaf, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private})
	if _, err := tls.X509KeyPair(certPEM, keyPEM); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, leaf.SerialNumber.String())
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tls.crt"), certPEM, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tls.key"), keyPEM, 0600); err != nil {
		t.Fatal(err)
	}
}
