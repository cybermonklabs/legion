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

// observeCallAside runs on a goroutine that starts call on a goroutine of its own and waits for its
// answer (Bounded, boundedBeside, refusedByRecord), and what it returns runs on that new goroutine.
// The observation build hands the waiting goroutine's operation over with it, so an answer that
// call counts is that operation's; every other build returns call.
var observeCallAside = func(call func()) func() { return call }
var observeSDKRequestBeforeAccounting = func(*JetStreamAPIBank, string, []byte) uint64 { return 0 }
var observeSDKRequestHookReturned = func(*JetStreamAPIBank, string, []byte, uint64) {}
