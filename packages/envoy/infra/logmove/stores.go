package logmove

import (
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/topology"
)

const keyValue = "KV_"

var accounts = map[string][]string{
	natslayout.JetStreamAccount: {bus.Stream},
	natslayout.CIStateAccount: {
		keyValue + bus.CIStateBucket, keyValue + bus.PrivateProjectsBucket, keyValue + bus.DPoPProofBucket, keyValue + bus.LegionAgentBucket,
	},
	natslayout.StoreAccount: {topology.CIReceiptsStream, topology.CICopiesStream, keyValue + native.PresenceBucket, keyValue + native.TransfersBucket},
}

func accountOf(stream string) string {
	for account, streams := range accounts {
		for _, held := range streams {
			if held == stream {
				return account
			}
		}
	}
	return ""
}
