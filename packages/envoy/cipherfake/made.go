package cipherfake

import (
	"crypto/rand"
	"encoding/hex"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/cipherwire"
)

func newRecordID() string {
	id := make([]byte, 32)
	_, _ = rand.Read(id)
	return hex.EncodeToString(id)
}

// NewSecretRequest is a request for the secret name, for SetPending. It waits on approver until
// expiresAt, and is decided on a page of the broker at brokerURL.
func NewSecretRequest(brokerURL, approver, name string, expiresAt time.Time) PendingRow {
	id := newRecordID()
	return PendingRow{Approver: approver, PendingEntry: cipherwire.PendingEntry{
		RecordID: id, Kind: kindAgentSecret, Identifiers: []string{name}, RequestedAt: time.Now(), ExpiresAt: expiresAt,
		ApproveURL: brokerURL + "/approve/" + id,
	}}
}

// NewMachineLogin is host's login, which waits on approver until expiresAt: a machine's, or with
// scopes a Dispatch sign-in that asks for them.
func NewMachineLogin(approver, host string, expiresAt time.Time, scopes ...string) MachineLogin {
	record := cipherwire.RecordResponse{
		Kind: kindLauncherCredential, Approver: approver, Identifiers: []string{host}, LifetimeSeconds: new(7 * 24 * 60 * 60), ExpiresAt: expiresAt,
	}
	if len(scopes) > 0 {
		record.DispatchScopes = &scopes
	}
	return asked(record)
}

// NewBox is person's sign-in from a box that holds the key of thumbprint under machineAccount, for
// SetSignIns, and its request to approve as that person, which waits until expiresAt.
func NewBox(person, machineAccount, thumbprint string, expiresAt time.Time) (SignInRow, MachineLogin) {
	signIn := SignInRow{Person: person, PersonSignInResp: cipherwire.PersonSignInResp{
		SignInID: uuid.NewString(), Machine: machineAccount, Thumbprint: thumbprint, CreatedAt: time.Now(), LastUsedAt: time.Now(),
	}}
	request := asked(cipherwire.RecordResponse{
		Kind: cipherwire.KindPersonSignInApprove, Approver: person, Identifiers: []string{},
		MachineAccount: &machineAccount, Thumbprint: &thumbprint, ExpiresAt: expiresAt,
	})
	request.SignInID = signIn.SignInID
	return signIn, request
}

func asked(record cipherwire.RecordResponse) MachineLogin {
	record.RecordID, record.State, record.RulesVersion, record.RequestedAt = newRecordID(), statePending, "rules", time.Now()
	return MachineLogin{Code: rand.Text()[:4] + "-" + rand.Text()[:4], Record: record}
}

// InboxRows are the logins as their approvers' Inboxes list them, for SetPending. A box's request is
// in no Inbox.
func InboxRows(logins ...MachineLogin) []PendingRow {
	var rows []PendingRow
	for _, login := range logins {
		if isBox(&login) {
			continue
		}
		record := login.Record
		rows = append(rows, PendingRow{Approver: record.Approver, PendingEntry: cipherwire.PendingEntry{
			RecordID: record.RecordID, Kind: record.Kind, Identifiers: record.Identifiers, RequestedAt: record.RequestedAt,
			ExpiresAt: record.ExpiresAt, DispatchScopes: record.DispatchScopes,
		}})
	}
	return rows
}
