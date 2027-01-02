package logmove

import (
	"slices"

	"github.com/sjawhar/envoy/natslayout"
)

var accounts = natslayout.LogMoveStores()

func accountOf(stream string) string {
	for account, streams := range accounts {
		if slices.Contains(streams, stream) {
			return account
		}
	}
	return ""
}
