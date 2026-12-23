//go:build testhooks

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_TEST_BROKER_IAM_URL": TestMergeBotBrokerStandInIAM,
})

// dispatchd-test's DISPATCH_TEST_BROKER_IAM_URL names where the broker's identity token is minted,
// beside a broker alone: with the three broker settings it reaches the merge bot's broker
// configuration, and without a broker it refuses the start naming the setting.
func TestMergeBotBrokerStandInIAM(t *testing.T) {
	t.Parallel()
	ca := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(ca, testAuthorityPEM(t), 0o600); err != nil {
		t.Fatal(err)
	}
	const brokerURL, proxyURL, iamURL = "https://secrets.internal.example", "http://secrets.internal.example:3128", "http://127.0.0.1:4242"
	t.Run("beside a broker", func(t *testing.T) {
		boot, err := resolveBootConfig(bootEnvironment(map[string]string{
			"DISPATCH_BROKER_URL": brokerURL, "DISPATCH_BROKER_PROXY_URL": proxyURL, "DISPATCH_BROKER_CA_FILE": ca, "DISPATCH_TEST_BROKER_IAM_URL": iamURL,
		}))
		want := brokertokens.Config{BrokerURL: brokerURL, ProxyURL: proxyURL, CAFile: ca, IAMCredentialsURL: iamURL}
		if err != nil || boot.MergeBotBroker != want {
			t.Fatalf("MergeBotBroker = %+v, %v; want %+v", boot.MergeBotBroker, err, want)
		}
	})
	t.Run("beside no broker", func(t *testing.T) {
		const refusal = "DISPATCH_TEST_BROKER_IAM_URL is read only beside DISPATCH_BROKER_URL"
		if _, err := resolveBootConfig(bootEnvironment(map[string]string{"DISPATCH_TEST_BROKER_IAM_URL": iamURL})); err == nil || !strings.Contains(err.Error(), refusal) {
			t.Fatalf("resolveBootConfig = %v; want the refusal %q", err, refusal)
		}
	})
}
