//go:build cipher_test_time_unit

package main

import "github.com/sjawhar/envoy/internal/cipher/logindb"

func init() {
	testTimeUnitAllowed = true
	logindb.ShortenForTests(&replicaBeat, &replicaLiveFor)
}
