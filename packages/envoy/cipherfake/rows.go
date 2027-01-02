package cipherfake

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/cipherwire"
)

// Anyone is the approver of a request that no one person owns.
const Anyone = "anyone"

const (
	statePending = "pending"
	stateExpired = "expired"
	stateRevoked = "revoked"

	kindAgentSecret        = "agent_secret"
	kindLauncherCredential = "launcher_credential"
)

// PendingRow is a request in an approver's Inbox.
type PendingRow struct {
	// Approver is the login that the request waits on, or Anyone.
	Approver string `json:"approver"`
	// Operator is the person whose Inbox a request that waits on Anyone is in. With none, it is in everyone's.
	Operator string `json:"operator,omitempty"`
	// PendingEntry is the row as it is listed. With no State, a row that has a deadline is pending
	// until then and expired after it, and a row that has none is pending and is listed with no State.
	cipherwire.PendingEntry

	dismissal *cipherwire.DismissResponse
}

func (r *PendingRow) stateAt(now time.Time) string {
	switch {
	case r.State != "":
		return r.State
	case !r.ExpiresAt.IsZero() && !r.ExpiresAt.After(now):
		return stateExpired
	}
	return statePending
}

// GrantRow is a live grant in one person's list.
type GrantRow struct {
	// ListedFor is the login whose list the grant is in, or Anyone for every list.
	ListedFor string `json:"listedFor"`
	cipherwire.ApproverGrantResp

	revoked bool
}

// LauncherCredentialRow is a live machine login in one person's list.
type LauncherCredentialRow struct {
	// ListedFor is the login whose list the machine login is in, or Anyone for every list.
	ListedFor string `json:"listedFor"`
	cipherwire.LauncherCredentialResp

	revoked bool
}

// SignInRow is a live box sign-in in its person's list.
type SignInRow struct {
	Person string `json:"person"`
	cipherwire.PersonSignInResp

	revoked bool
}

// MachineLogin is a request that a person looks up by its code and decides: a machine's login, a
// Dispatch sign-in (Record.DispatchScopes is what it asks for), or a box sign-in's request to approve
// as its person.
type MachineLogin struct {
	Code string `json:"code"`
	// Record is what the lookup answers. It is answered expired from its deadline until it is decided.
	Record cipherwire.RecordResponse `json:"record"`
	// SignInID names the SignInRow that a box's request is for. The request is revoked while no live
	// sign-in of its approver has that id and the record's thumbprint.
	SignInID string `json:"signInId,omitempty"`
}

// Decision is an approve or a deny that the broker was sent for a record it holds, whether or not it
// was refused.
type Decision struct {
	Action   string
	RecordID string
	// BrowserHeader is the Dispatch-Approver-Browser header, "" for none.
	BrowserHeader string
	Request       cipherwire.DecideRequest
}

// SetPending replaces the Inbox rows, and with them each row's dismissal. The Inbox row of a
// MachineLogin has the login's record id, and leaves the Inbox when the login is decided.
func (b *Broker) SetPending(rows ...PendingRow) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pending = slices.Clone(rows)
}

// SetGrants replaces the grants.
func (b *Broker) SetGrants(rows ...GrantRow) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.grants = slices.Clone(rows)
}

// SetLauncherCredentials replaces the machine logins that are listed. An approved MachineLogin joins
// them.
func (b *Broker) SetLauncherCredentials(rows ...LauncherCredentialRow) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.launcherCredentials = slices.Clone(rows)
}

// SetMachineLogins replaces the logins that a person looks up and decides.
func (b *Broker) SetMachineLogins(logins ...MachineLogin) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.machineLogins = slices.Clone(logins)
}

// SetSignIns replaces the box sign-ins.
func (b *Broker) SetSignIns(rows ...SignInRow) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.signIns = slices.Clone(rows)
}

// Decisions is what the broker was sent, oldest first.
func (b *Broker) Decisions() []Decision {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.decisions)
}

// Losses is what the broker was told of and answered 204 for, oldest first. A loss told twice is in it
// twice. The broker ends tokens for a loss, and a Broker ends none: RevokeToken does.
func (b *Broker) Losses() []cipherwire.AccessLoss {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.losses)
}
