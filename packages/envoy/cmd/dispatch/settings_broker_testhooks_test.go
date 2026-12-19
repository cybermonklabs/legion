//go:build testhooks

package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_TEST_BROKER_IAM_URL": TestMergeBotBrokerIAMStandIn,
})

// DISPATCH_TEST_BROKER_IAM_URL, dispatchd-test's own setting, names where the broker's identity
// token is minted, and only beside a broker: beside none it would configure nothing, and refuses the
// start. The production build refuses it by name (TestTheProductionBuildRefusesEachTestSetting).
func TestMergeBotBrokerIAMStandIn(t *testing.T) {
	t.Parallel()
	ca := brokerAuthorityFile(t, t.TempDir())
	const iamURL = "http://127.0.0.1:4242"
	checkBrokerRows(t, []brokerRow{
		{name: "a stand-in IAM beside a broker", url: brokerURL, proxy: proxyURL, file: ca, iam: iamURL,
			want: brokertokens.Config{BrokerURL: brokerURL, ProxyURL: proxyURL, CAFile: ca, IAMCredentialsURL: iamURL}},
		{name: "a stand-in IAM beside no broker", iam: iamURL,
			refusal: "DISPATCH_TEST_BROKER_IAM_URL is read only beside DISPATCH_BROKER_URL"},
		{name: "a stand-in IAM that is no http(s) URL", url: brokerURL, proxy: proxyURL, file: ca, iam: "ftp://127.0.0.1:4242",
			refusal: "DISPATCH_TEST_BROKER_IAM_URL"},
	})
}
