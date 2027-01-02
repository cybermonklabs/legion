package main

import (
	"encoding/json"
	"reflect"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
)

const (
	leaseFormerBootAge  = 70 * time.Second
	leaseFormerBootsMax = 16
)

type leaseFields struct {
	Holder         string       `json:"holder"`
	Boot           string       `json:"boot"`
	AcquisitionID  string       `json:"acquisition_id"`
	Subscribed     bool         `json:"subscribed"`
	DeliverSubject string       `json:"deliver_subject"`
	ServiceSince   time.Time    `json:"service_since,omitzero"`
	AcquiredAt     time.Time    `json:"acquired_at,omitzero"`
	Released       bool         `json:"released"`
	StaleBinding   bool         `json:"stale_binding"`
	Unsettled      bool         `json:"unsettled"`
	AckWaitOwed    bool         `json:"ack_wait_owed"`
	FormerBoots    []formerBoot `json:"former_boots,omitempty"`
}

type formerBoot struct {
	Boot     string    `json:"boot"`
	Stopped  time.Time `json:"stopped"`
	Released bool      `json:"released,omitempty"`
}

func formerBoots(previous leaseRecord, boot string, stopped time.Time) []formerBoot {
	boots := make([]formerBoot, 0, len(previous.FormerBoots)+1)
	for _, former := range previous.FormerBoots {
		if former.Boot != boot && former.Boot != previous.Boot && stopped.Sub(former.Stopped) < leaseFormerBootAge {
			boots = append(boots, former)
		}
	}
	if previous.Boot != "" && previous.Boot != boot {
		boots = append(boots, formerBoot{Boot: previous.Boot, Stopped: stopped, Released: previous.Released})
	}
	return boots[max(0, len(boots)-leaseFormerBootsMax):]
}

var leaseRecordKeys = store.JSONKeys(reflect.TypeFor[leaseFields]())

type leaseRecord struct {
	leaseFields
	unknown map[string]json.RawMessage
}

func (r leaseRecord) id() string { return r.Boot + "/" + r.AcquisitionID }

func (r leaseRecord) bound() bool { return r.Subscribed || r.StaleBinding }

func decodeLeaseRecord(data []byte) (leaseRecord, error) {
	var record leaseRecord
	unknown, err := store.DecodeKeeping(data, &record.leaseFields, leaseRecordKeys)
	if err != nil {
		return leaseRecord{}, err
	}
	record.unknown = unknown
	return record, nil
}

func (r leaseRecord) encode() ([]byte, error) {
	return store.EncodeKeeping(r.leaseFields, r.unknown)
}

const relayFormerSettle = relaySettleGrace + 250*time.Millisecond

const ledgerFormerSettle = roleForwardTimeout + 250*time.Millisecond

// FormerHolder reports whether boot is one of the boots that held the lease before the holder of
// the record as this process last wrote or read it (former_boots), and how long that process may
// still be settling a delivery it had in hand. A boot taken over by force - killed, its node
// lost, its record left to expire - writes nothing more, so it is reported with no time at all
// and the ledger takes its unresolved attempt over at once. One that released the record is
// alive and its role lane has roleForwardTimeout to finish the forward it had in flight and
// record it, give its attempt up, or report it failed, so what is left of ledgerFormerSettle
// since this term's acquisition is reported and the ledger defers that attempt until then. A pod
// that never held a term reports no time. A pod whose term ended still counts from that term's
// start, since nothing clears its start (leaseTerm.started) when a term ends: until
// ledgerFormerSettle after that start it reports what is left of it, and no time after that.
func (l *lease) FormerHolder(boot string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, former := range l.record.FormerBoots {
		if former.Boot != boot {
			continue
		}
		if !former.Released || l.current.started.IsZero() {
			return true, 0
		}
		return true, max(0, ledgerFormerSettle-l.now().Sub(l.current.started))
	}
	return false, 0
}

// FormerSettleWait is how long any former holder that released the lease may still be settling
// what it had in hand, counted from this term's acquisition: what is left of relayFormerSettle,
// and zero when every former boot was taken over by force, which settles nothing, and zero for a
// pod that never held a term. A pod whose term ended still counts from that term's start
// (leaseTerm.started), as FormerHolder does. A relay waits it out before it restarts a session's
// consumer at its ack floor, so the acks the stopping pod is still writing have moved that floor
// as far as it will go before the restart reads it; a restart sends again every frame left above
// it (the README's "When a session can see a message twice", sessionRelays.relay).
func (l *lease) FormerSettleWait() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.current.started.IsZero() {
		return 0
	}
	for _, former := range l.record.FormerBoots {
		if former.Released {
			return max(0, relayFormerSettle-l.now().Sub(l.current.started))
		}
	}
	return 0
}
