package bus

// Normal builds neither retain observation controls nor change request accounting.
// The observation build installs its controls in jsapi_observation_control.go's init.
var apiCountsOff = func(*JetStreamAPIBank) bool { return false }
var observeAPI = func(*JetStreamAPIBank, string, uint8, uint8, JetStreamCaller, uint16) {}
var observeAPIPage = func(string, int, error) {}
var observeAPIPeriodic = func(*Client) {}
var observeAPIOperation = func(*JetStreamAPIBank, operationKey) {}
var observeSDKRequestBeforeAccounting = func(*JetStreamAPIBank, string, []byte) uint64 { return 0 }
var observeSDKRequestHookReturned = func(*JetStreamAPIBank, string, []byte, uint64) {}
