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
	"DISPATCH_BROKER_URL":             TestMergeBotBrokerSettings,
	"DISPATCH_BROKER_PROXY_URL":       TestMergeBotBrokerSettings,
	"DISPATCH_BROKER_CA_FILE":         TestMergeBotBrokerSettings,
	"DISPATCH_BROKER_SERVICE_ACCOUNT": TestMergeBotBrokerSettings,
	"DISPATCH_TEST_BROKER_IAM_URL":    TestMergeBotBrokerSettings,
})

func TestMergeBotBrokerSettings(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.crt")
	if err := os.WriteFile(ca, testAuthorityPEM(t), 0o600); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(dir, "empty.crt")
	if err := os.WriteFile(empty, []byte("no certificate\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const brokerURL, proxyURL, iamURL = "https://secrets.internal.example", "http://secrets.internal.example:3128", "http://127.0.0.1:4242"
	for _, row := range []struct {
		name              string
		url, proxy, file  string
		account           string
		iam               string
		hooks             bool
		want              brokertokens.Config
		refusal, withheld string
	}{
		{name: "unset"},
		{name: "all four", url: brokerURL + "/", proxy: proxyURL, file: ca, account: " " + exampleBrokerServiceAccount + " ",
			want: brokertokens.Config{BrokerURL: brokerURL, ProxyURL: proxyURL, CAFile: ca, Account: exampleBrokerServiceAccount}},
		{name: "the account omitted", url: brokerURL, proxy: proxyURL, file: ca,
			refusal: "DISPATCH_BROKER_SERVICE_ACCOUNT is unset"},
		{name: "the account is only whitespace", url: brokerURL, proxy: proxyURL, file: ca, account: " \t ",
			refusal: "DISPATCH_BROKER_SERVICE_ACCOUNT is unset"},
		{name: "the account alone", account: exampleBrokerServiceAccount,
			refusal: "DISPATCH_BROKER_URL and DISPATCH_BROKER_PROXY_URL and DISPATCH_BROKER_CA_FILE are unset", withheld: exampleBrokerServiceAccount},
		{name: "the broker alone", url: brokerURL,
			refusal: "DISPATCH_BROKER_PROXY_URL and DISPATCH_BROKER_CA_FILE and DISPATCH_BROKER_SERVICE_ACCOUNT are unset"},
		{name: "the certificate alone", file: ca,
			refusal: "DISPATCH_BROKER_URL and DISPATCH_BROKER_PROXY_URL and DISPATCH_BROKER_SERVICE_ACCOUNT are unset"},
		{name: "a broker URL with a password", url: "https://user:hunter2-broker@secrets.internal.example", proxy: proxyURL, file: ca, account: exampleBrokerServiceAccount,
			refusal: "DISPATCH_BROKER_URL", withheld: "hunter2-broker"},
		{name: "a proxy URL that is no http(s) URL", url: brokerURL, proxy: "socks5://secrets.internal.example:1080", file: ca, account: exampleBrokerServiceAccount,
			refusal: "DISPATCH_BROKER_PROXY_URL"},
		{name: "a plain-http broker on the network", url: "http://secrets.example", proxy: proxyURL, file: ca, account: exampleBrokerServiceAccount,
			refusal: "DISPATCH_BROKER_URL must be an https URL, or http on a loopback host"},
		{name: "a plain-http broker on loopback", url: "http://127.0.0.1:8443", proxy: proxyURL, file: ca, account: exampleBrokerServiceAccount,
			want: brokertokens.Config{BrokerURL: "http://127.0.0.1:8443", ProxyURL: proxyURL, CAFile: ca, Account: exampleBrokerServiceAccount}},
		{name: "a broker URL with a path", url: "https://secrets.example/v1", proxy: proxyURL, file: ca, account: exampleBrokerServiceAccount,
			refusal: "expected an absolute http(s) URL with no path"},
		{name: "a broker URL with a trailing slash", url: brokerURL + "/", proxy: proxyURL, file: ca, account: exampleBrokerServiceAccount,
			want: brokertokens.Config{BrokerURL: brokerURL, ProxyURL: proxyURL, CAFile: ca, Account: exampleBrokerServiceAccount}},
		{name: "a certificate file with no certificate", url: brokerURL, proxy: proxyURL, file: empty, account: exampleBrokerServiceAccount,
			refusal: "DISPATCH_BROKER_CA_FILE holds no PEM certificate"},
		{name: "a certificate file that is not there", url: brokerURL, proxy: proxyURL, file: filepath.Join(dir, "missing.crt"), account: exampleBrokerServiceAccount,
			refusal: "DISPATCH_BROKER_CA_FILE cannot be read", withheld: "missing.crt"},
		{name: "a stand-in IAM under the test hooks", url: brokerURL, proxy: proxyURL, file: ca, account: exampleBrokerServiceAccount, iam: iamURL, hooks: true,
			want: brokertokens.Config{BrokerURL: brokerURL, ProxyURL: proxyURL, CAFile: ca, Account: exampleBrokerServiceAccount, IAMCredentialsURL: iamURL}},
		{name: "a stand-in IAM without the test hooks", url: brokerURL, proxy: proxyURL, file: ca, account: exampleBrokerServiceAccount, iam: iamURL,
			refusal: "DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_BROKER_IAM_URL"},
		{name: "a stand-in IAM beside no broker", iam: iamURL, hooks: true,
			refusal: "DISPATCH_TEST_BROKER_IAM_URL is read only beside DISPATCH_BROKER_URL"},
	} {
		t.Run(row.name, func(t *testing.T) {
			env := map[string]string{}
			for name, value := range map[string]string{
				"DISPATCH_BROKER_URL":             row.url,
				"DISPATCH_BROKER_PROXY_URL":       row.proxy,
				"DISPATCH_BROKER_CA_FILE":         row.file,
				"DISPATCH_BROKER_SERVICE_ACCOUNT": row.account,
				"DISPATCH_TEST_BROKER_IAM_URL":    row.iam,
			} {
				if value != "" {
					env[name] = value
				}
			}
			if row.hooks {
				env["DISPATCH_TEST_HOOKS"] = "1"
			}
			boot, err := resolveBootConfig(bootEnvironment(env))
			if row.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), row.refusal) {
					t.Fatalf("resolveBootConfig = %v; want the refusal %q", err, row.refusal)
				}
				if row.withheld != "" && strings.Contains(err.Error(), row.withheld) {
					t.Fatalf("the refusal prints the value: %v", err)
				}
				return
			}
			if err != nil || boot.MergeBotBroker != row.want {
				t.Fatalf("MergeBotBroker = %+v, %v; want %+v", boot.MergeBotBroker, err, row.want)
			}
		})
	}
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
