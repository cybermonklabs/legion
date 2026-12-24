package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_BROKER_URL":       TestMergeBotBrokerSettings,
	"DISPATCH_BROKER_PROXY_URL": TestMergeBotBrokerSettings,
	"DISPATCH_BROKER_CA_FILE":   TestMergeBotBrokerSettings,
})

<<<<<<< ours
const testBrokerURL, testBrokerProxyURL = "https://secrets.internal.example", "http://secrets.internal.example:3128"

// The three broker settings are one group: all unset is no broker, all set is the broker the merge
// bot's writes take their profiles from, and a partial set, a URL that is no http(s) URL or carries
// a credential, or a certificate file that holds none, refuses the start naming the setting and
// never its value. dispatchd-test's stand-in of the identity token's mint beside them is
// TestMergeBotBrokerStandInIAM's.
||||||| base
// The three broker settings are one group: all unset is no broker, all set is the broker the merge
// bot's writes take their profiles from, and a partial set, a URL that is no http(s) URL or carries
// a credential, or a certificate file that holds none, refuses the start naming the setting and
// never its value. The test hook DISPATCH_TEST_BROKER_IAM_URL names where the broker's identity
// token is minted, only under the hooks and only beside a broker.
=======
>>>>>>> theirs
func TestMergeBotBrokerSettings(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ca := writeTestAuthority(t, dir)
	empty := filepath.Join(dir, "empty.crt")
	if err := os.WriteFile(empty, []byte("no certificate\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name              string
		url, proxy, file  string
		want              brokertokens.Config
		refusal, withheld string
	}{
		{name: "unset"},
		{name: "all three", url: testBrokerURL + "/", proxy: testBrokerProxyURL, file: ca,
			want: brokertokens.Config{BrokerURL: testBrokerURL, ProxyURL: testBrokerProxyURL, CAFile: ca}},
		{name: "the broker alone", url: testBrokerURL,
			refusal: "DISPATCH_BROKER_URL, DISPATCH_BROKER_PROXY_URL and DISPATCH_BROKER_CA_FILE are set together or not at all: DISPATCH_BROKER_PROXY_URL and DISPATCH_BROKER_CA_FILE are unset"},
		{name: "the certificate alone", file: ca,
			refusal: "DISPATCH_BROKER_URL and DISPATCH_BROKER_PROXY_URL are unset"},
		{name: "a broker URL with a password", url: "https://user:hunter2-broker@secrets.internal.example", proxy: testBrokerProxyURL, file: ca,
			refusal: "DISPATCH_BROKER_URL", withheld: "hunter2-broker"},
		{name: "a proxy URL that is no http(s) URL", url: testBrokerURL, proxy: "socks5://secrets.internal.example:1080", file: ca,
			refusal: "DISPATCH_BROKER_PROXY_URL"},
		{name: "a plain-http broker on the network", url: "http://secrets.example", proxy: testBrokerProxyURL, file: ca,
			refusal: "DISPATCH_BROKER_URL must be an https URL, or http on a loopback host"},
		{name: "a plain-http broker on loopback", url: "http://127.0.0.1:8443", proxy: testBrokerProxyURL, file: ca,
			want: brokertokens.Config{BrokerURL: "http://127.0.0.1:8443", ProxyURL: testBrokerProxyURL, CAFile: ca}},
		{name: "a broker URL with a path", url: "https://secrets.example/v1", proxy: testBrokerProxyURL, file: ca,
			refusal: "expected an absolute http(s) URL with no path"},
		{name: "a broker URL with a trailing slash", url: testBrokerURL + "/", proxy: testBrokerProxyURL, file: ca,
			want: brokertokens.Config{BrokerURL: testBrokerURL, ProxyURL: testBrokerProxyURL, CAFile: ca}},
		{name: "a certificate file with no certificate", url: testBrokerURL, proxy: testBrokerProxyURL, file: empty,
			refusal: "DISPATCH_BROKER_CA_FILE holds no PEM certificate"},
		{name: "a certificate file that is not there", url: testBrokerURL, proxy: testBrokerProxyURL, file: filepath.Join(dir, "missing.crt"),
			refusal: "DISPATCH_BROKER_CA_FILE cannot be read", withheld: "missing.crt"},
	} {
		t.Run(row.name, func(t *testing.T) {
			env := map[string]string{}
			for name, value := range map[string]string{"DISPATCH_BROKER_URL": row.url, "DISPATCH_BROKER_PROXY_URL": row.proxy, "DISPATCH_BROKER_CA_FILE": row.file} {
				if value != "" {
					env[name] = value
				}
			}
			checkMergeBotBroker(t, env, row.want, row.refusal, row.withheld)
		})
	}
}

func checkMergeBotBroker(t *testing.T, env map[string]string, want brokertokens.Config, refusal, withheld string) {
	t.Helper()
	boot, err := resolveBootConfig(bootEnvironment(env))
	if refusal != "" {
		if err == nil || !strings.Contains(err.Error(), refusal) {
			t.Fatalf("resolveBootConfig = %v; want the refusal %q", err, refusal)
		}
		if withheld != "" && strings.Contains(err.Error(), withheld) {
			t.Fatalf("the refusal prints the value: %v", err)
		}
		return
	}
	if err != nil || boot.MergeBotBroker != want {
		t.Fatalf("MergeBotBroker = %+v, %v; want %+v", boot.MergeBotBroker, err, want)
	}
}

func writeTestAuthority(t *testing.T, dir string) string {
	t.Helper()
	ca := filepath.Join(dir, "ca.crt")
	if err := os.WriteFile(ca, testAuthorityPEM(t), 0o600); err != nil {
		t.Fatal(err)
	}
	return ca
}

func testAuthorityPEM(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test authority"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}
