//go:build envoy_observation_test

package bus

import (
	"encoding/json"
	"sync"
	"sync/atomic"
)

// APIObservation is an event at an accounting boundary. The callback runs outside
// the bank mutex. These controls and their per-bank state exist only in test builds.
type APIObservation struct {
	Bank           *JetStreamAPIBank `json:"-"`
	Boundary       string            `json:"boundary"`
	Family         string            `json:"family,omitempty"`
	Origin         string            `json:"origin,omitempty"`
	Caller         string            `json:"caller,omitempty"`
	Kind           string            `json:"kind,omitempty"`
	Outcome        string            `json:"outcome,omitempty"`
	Offset         *int              `json:"offset,omitempty"`
	Error          string            `json:"error,omitempty"`
	Code           string            `json:"code,omitempty"`
	CallbackID     uint64            `json:"callback_id,omitempty"`
	DeliverSubject string            `json:"deliver_subject,omitempty"`
}

// apiObservationCountsBuild is set to off only in the counts-off test binary.
var apiObservationCountsBuild string
var apiCallbackSeq atomic.Uint64

var apiObservation struct {
	sync.RWMutex
	hook func(APIObservation)
	off  map[*JetStreamAPIBank]bool
}

// init replaces every observation hook's normal default with this build's control.
func init() {
	apiCountsOff = apiCountsOffControl
	observeAPI = observeAPIControl
	observeAPIPage = observeAPIPageControl
	observeAPIPeriodic = observeAPIPeriodicControl
	observeAPIOperation = observeAPIOperationControl
	observeSDKRequestBeforeAccounting = observeSDKRequestBeforeAccountingControl
	observeSDKRequestHookReturned = observeSDKRequestHookReturnedControl
}

// SetAPIObservation installs the test build's observer before clients start.
// Replacing it does not wait for callbacks already running.
func SetAPIObservation(hook func(APIObservation)) {
	apiObservation.Lock()
	apiObservation.hook = hook
	apiObservation.Unlock()
}

// SetAPIObservationCountsOff leaves the native traces and test controls installed
// while suppressing accounting in bank. Call only between completed fixture steps.
func SetAPIObservationCountsOff(bank *JetStreamAPIBank, off bool) {
	apiObservation.Lock()
	if apiObservation.off == nil {
		apiObservation.off = make(map[*JetStreamAPIBank]bool)
	}
	if off {
		apiObservation.off[bank] = true
	} else {
		delete(apiObservation.off, bank)
	}
	apiObservation.Unlock()
}

func apiCountsOffControl(bank *JetStreamAPIBank) bool {
	apiObservation.RLock()
	off := apiObservationCountsBuild == "off" || apiObservation.off[bank]
	apiObservation.RUnlock()
	return off
}

func observeAPIControl(bank *JetStreamAPIBank, boundary string, family, origin uint8, caller JetStreamCaller, code uint16) {
	apiObservation.RLock()
	hook := apiObservation.hook
	apiObservation.RUnlock()
	if hook != nil {
		hook(APIObservation{Bank: bank, Boundary: boundary, Family: jetStreamAPIFamilies[family], Origin: originNames[origin], Caller: callerNames[caller], Code: jetStreamAPICodes[code]})
	}
}

func reportAPI(event APIObservation) {
	apiObservation.RLock()
	hook := apiObservation.hook
	apiObservation.RUnlock()
	if hook != nil {
		hook(event)
	}
}

func observeAPIOperationControl(bank *JetStreamAPIBank, key operationKey) {
	reportAPI(APIObservation{Bank: bank, Boundary: "api-operation-settled", Caller: callerNames[key.caller], Kind: kindNames[key.kind], Outcome: outcomeNames[key.outcome], Code: jetStreamAPICodes[key.code]})
}

func observeAPIPageControl(boundary string, offset int, err error) {
	event := APIObservation{Boundary: boundary, Family: "CONSUMER.NAMES", Origin: "raw", Caller: "stream_subjects", Offset: &offset}
	if err != nil {
		event.Error = err.Error()
	}
	reportAPI(event)
}

func observeAPIPeriodicControl(client *Client) {
	reportAPI(APIObservation{Bank: client.apiBank(), Boundary: "api-periodic-before-work"})
}

func extractDeliverSubject(payload []byte) string {
	if len(payload) == 0 {
		return ""
	}
	var req struct {
		Config struct {
			DeliverSubject string `json:"deliver_subject"`
		} `json:"config"`
	}
	if json.Unmarshal(payload, &req) != nil {
		return ""
	}
	return req.Config.DeliverSubject
}

func observeSDKRequestBeforeAccountingControl(bank *JetStreamAPIBank, subject string, payload []byte) uint64 {
	family := familyOf(subject)
	name := jetStreamAPIFamilies[family]
	if name != "CONSUMER.DELETE" && name != "CONSUMER.CREATE" && name != "CONSUMER.DURABLE.CREATE" {
		return 0
	}
	apiObservation.RLock()
	hook := apiObservation.hook
	apiObservation.RUnlock()
	if hook == nil {
		return 0
	}
	id := apiCallbackSeq.Add(1)
	hook(APIObservation{
		Bank:           bank,
		Boundary:       "api-reset-request-parked",
		Family:         name,
		Origin:         originNames[originSDK],
		Caller:         callerNames[callerNone],
		CallbackID:     id,
		DeliverSubject: extractDeliverSubject(payload),
	})
	return id
}

func observeSDKRequestHookReturnedControl(bank *JetStreamAPIBank, subject string, payload []byte, id uint64) {
	if id == 0 {
		return
	}
	reportAPI(APIObservation{
		Bank:           bank,
		Boundary:       "api-reset-request-hook-returned",
		Family:         jetStreamAPIFamilies[familyOf(subject)],
		Origin:         originNames[originSDK],
		Caller:         callerNames[callerNone],
		CallbackID:     id,
		DeliverSubject: extractDeliverSubject(payload),
	})
}
