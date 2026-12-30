package main

import (
	"encoding/json"
	"reflect"
	"time"

	"github.com/sjawhar/envoy/internal/store"
)

type leaseFields struct {
	Holder         string    `json:"holder"`
	Boot           string    `json:"boot"`
	AcquisitionID  string    `json:"acquisition_id"`
	Subscribed     bool      `json:"subscribed"`
	DeliverSubject string    `json:"deliver_subject"`
	ServiceSince   time.Time `json:"service_since,omitzero"`
	AcquiredAt     time.Time `json:"acquired_at,omitzero"`
	Released       bool      `json:"released"`
	StaleBinding   bool      `json:"stale_binding"`
	Unsettled      bool      `json:"unsettled"`
	// RelayInbox is the token of the inbox the relays of each holder of the lineage pull on
	// (relayCapture); RelayInboxBoot is the boot of the last holder that pulled on it, and
	// RelayInboxSince the time from which every holder did.
	RelayInbox      string    `json:"relay_inbox,omitempty"`
	RelayInboxBoot  string    `json:"relay_inbox_boot,omitempty"`
	RelayInboxSince time.Time `json:"relay_inbox_since,omitzero"`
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
