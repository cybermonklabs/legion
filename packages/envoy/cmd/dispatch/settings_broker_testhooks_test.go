//go:build testhooks

package main

import (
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
	ca := writeTestAuthority(t, t.TempDir())
	const iamURL = "http://127.0.0.1:4242"
	t.Run("beside a broker", func(t *testing.T) {
		checkMergeBotBroker(t, mergeBotBrokerCase{
			env: map[string]string{
				"DISPATCH_BROKER_URL": testBrokerURL, "DISPATCH_BROKER_PROXY_URL": testBrokerProxyURL, "DISPATCH_BROKER_CA_FILE": ca, "DISPATCH_TEST_BROKER_IAM_URL": iamURL,
			},
			want: brokertokens.Config{BrokerURL: testBrokerURL, ProxyURL: testBrokerProxyURL, CAFile: ca, IAMCredentialsURL: iamURL},
		})
	})
	t.Run("beside no broker", func(t *testing.T) {
		checkMergeBotBroker(t, mergeBotBrokerCase{
			env:     map[string]string{"DISPATCH_TEST_BROKER_IAM_URL": iamURL},
			refusal: "DISPATCH_TEST_BROKER_IAM_URL is read only beside DISPATCH_BROKER_URL",
		})
	})
}
