//go:build !envoy_observation_test

package bus

// Normal builds neither retain observation controls nor change request accounting.
func apiCountsOff(*JetStreamAPIBank) bool                                         { return false }
func observeAPI(*JetStreamAPIBank, string, uint8, uint8, JetStreamCaller, uint16) {}
func observeAPIPage(string, int, error)                                           {}
func observeAPIPeriodic(*Client)                                                  {}
func observeAPIOperation(*JetStreamAPIBank, operationKey)                         {}
func observeSDKRequestBeforeAccounting(*JetStreamAPIBank, string, []byte) uint64  { return 0 }
func observeSDKRequestHookReturned(*JetStreamAPIBank, string, []byte, uint64)     {}
