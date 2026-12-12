package bus

// Normal builds neither retain observation controls nor change request accounting.
// The observation build installs its controls in jsapi_observation_control.go's init.
var apiCountsOff = func(*JetStreamAPIBank) bool { return false }
var observeAPI = func(*JetStreamAPIBank, string, uint8, uint8, JetStreamCaller, uint16) {}
var observeAPIPage = func(string, int, error) {}
var observeAPIPeriodic = func(*Client) {}
var observeAPIOperation = func(*JetStreamAPIBank, operationKey) {}

// observeAPIOperationBeforeAccounting and observeAPICutBeforeCopy run before an operation's outcome
// takes the bank's mutex and before a cut's copy takes it. The observation build orders each count
// against each cut with them; every other build does nothing there.
var observeAPIOperationBeforeAccounting = func(*JetStreamAPIBank) {}
var observeAPICutBeforeCopy = func(*JetStreamAPIBank) {}
var observeSDKRequestBeforeAccounting = func(*JetStreamAPIBank, string, []byte) uint64 { return 0 }
var observeSDKRequestHookReturned = func(*JetStreamAPIBank, string, []byte, uint64) {}
