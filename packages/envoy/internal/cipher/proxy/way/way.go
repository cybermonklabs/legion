// Package way is the airlock's one table of the ways a credential can enter a call: a row per
// way, each holding the code that puts the credential in. The list a profiles file is validated
// against (Table.Names) and the lookup from a secret's type to its way (Table.Of) are read from
// it. It imports no package of proxy or requests; policy and proxyrules, which agent-secrets
// links, never import it and read it through what their callers pass.
//
// A way a credential enters an airlock call is one row of this table (New), holding its code; a
// profiles file's ways and a secret type's way are read from that table, so a new way is that row
// and its file. No code outside the table branches on a way to decide how a credential enters a
// call, and no shared type of the proxy or of requests holds a field of one way: a field one row
// alone reads belongs in that row's Settings.
package way

import (
	"context"
	"crypto/ecdsa"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

// Code is what one row runs. Claims reads the request's method and path alone, reads no value
// and refuses nothing; it is the one hook ahead of the shared refusals. Admit refuses before any
// value of the grant is read, or answers nil. Inject puts the credential into a request the
// decision allowed.
type Code interface {
	Claims(c *Call) (slot string, answers bool)
	Admit(c *Call) *Refusal
	Inject(ctx context.Context, c *Call) (Out, *Refusal)
}

// Answerer is a row that answers a request itself (Claims answered true).
type Answerer interface {
	Answer(ctx context.Context, c *Call) (Answer, *Refusal)
}

// Filler is a row that fills slots the broker holds no value for, and holds what it filled.
type Filler interface {
	Fills(slot string) bool
	Fill(ctx context.Context, c *Call) (string, error)
	Drop(name string)
}

// StoredFields is how a stored value released under a row fills its slots: each JSON field of the
// value's object, mapped to the slot it fills.
type StoredFields struct{ Required, Optional map[string]string } // JSON field -> slot

// Row is one way a credential can enter a call.
type Row struct {
	Name            string        // the word a kind's ways and a binding carry (proxyrules.WaySwap, ...)
	Types           []string      // the secret types whose credential takes this way; "" is a stored value
	Stored          *StoredFields // how a stored value released under this way fills its slots; nil: the value slot
	MintedOnly      bool          // a capability the broker mints and holds: never a stored secret's release
	Limits          bool          // holds a Limited secret to its channel limit; a row without it carries none
	KeptUnderNoKind bool          // proxy.Options.NoKind leaves this row as it is
	Code            Code
}

// Table is the rows, in the order a refusal names them.
type Table []Row

// Names is every row's name, in table order: the ways a profiles file's kinds may list.
func (t Table) Names() []string {
	names := make([]string, 0, len(t))
	for _, row := range t {
		names = append(names, row.Name)
	}
	return names
}

// Of is the way a credential of a secret of secretType takes under kind, and whether kind's ways
// hold it, read from the rows' Types in table order: the first row that takes secretType and whose
// name kind's ways hold answers (its name, true); else the first row that takes it answers (its
// name, false); a type no row takes answers ("", false). The policy load refuses a secret whose way
// its kind's ways do not hold: its credential would go into no call.
func (t Table) Of(kind proxyrules.Kind, secretType string) (string, bool) {
	first := ""
	for _, row := range t {
		if !slices.Contains(row.Types, secretType) {
			continue
		}
		if slices.Contains(kind.Ways, row.Name) {
			return row.Name, true
		}
		if first == "" {
			first = row.Name
		}
	}
	return first, false
}

// Row is the row named name, and false when no row has that name.
func (t Table) Row(name string) (Row, bool) {
	for _, row := range t {
		if row.Name == name {
			return row, true
		}
	}
	return Row{}, false
}

// MintedOnly is whether the row named name is a capability the broker mints and holds, which a
// stored secret is never released under; false for a name no row has.
func (t Table) MintedOnly(name string) bool {
	row, ok := t.Row(name)
	return ok && row.MintedOnly
}

// Plain is the row named proxyrules.WaySwap, the plain header swap, and the zero Row when the table
// holds none.
func (t Table) Plain() Row {
	row, _ := t.Row(proxyrules.WaySwap)
	return row
}

// Filler is the code of the row that fills slot, and false when no row's code fills it.
func (t Table) Filler(slot string) (Filler, bool) {
	for _, row := range t {
		if filler, ok := row.Code.(Filler); ok && filler.Fills(slot) {
			return filler, true
		}
	}
	return nil, false
}

// Drop forgets, in every row whose code fills slots, what it filled for name: the reread of a name
// moved its value, so what was filled from the old one is no longer what a request of it carries.
func (t Table) Drop(name string) {
	for _, row := range t {
		if filler, ok := row.Code.(Filler); ok {
			filler.Drop(name)
		}
	}
}

// Settings are what the rows' code is built with, each read by one row alone.
type Settings struct {
	HashBudget     int64             // sign: bytes of body held at once to hash; <= 0 is 256 MiB
	AzureAuthority string            // exchange: the token authority's host; "" is login.microsoftonline.com
	DPoPKey        *ecdsa.PrivateKey // dpop: the pod's key; nil refuses every dpop request
	GrantTokens    GrantTokens       // dpop: mints a minted grant's token (requests.Machine.MintedTokens, moved); nil mints none
	GrantKey       string            // dpop: the RFC 7638 thumbprint of DPoPKey each minted token is bound to (Machine.MintedKey, moved); "" mints none
}

// GrantTokens mints a minted grant's access token for this broker pod, bound to the pod key whose
// RFC 7638 thumbprint jkt is, and ending with the grant. *oauth.Provider is one. It is
// requests.MintedTokens, moved.
type GrantTokens interface {
	MintGrantToken(ctx context.Context, grant oauthstore.MintedGrant, jkt string) (string, error)
}

// GrantMinter is the row that mints a minted grant's token for this pod: the token its Inject
// swaps in, bound to the key its proof is signed with.
type GrantMinter interface {
	MintGrantToken(ctx context.Context, grant oauthstore.MintedGrant) (string, error)
}

// grantMinter is a GrantMinter of this package's own code, which says whether it was given what
// minting needs. Only this package's code can be one, since mints is unexported.
type grantMinter interface {
	GrantMinter
	mints() bool
}

// GrantMinter is the one row whose code is a GrantMinter, and false when no row's is or that row
// was given no GrantTokens or an empty GrantKey.
func (t Table) GrantMinter() (GrantMinter, bool) {
	for _, row := range t {
		if minter, ok := row.Code.(grantMinter); ok && minter.mints() {
			return minter, true
		}
	}
	return nil, false
}

// Secret is the grant's values of the name a request is handled for, as the broker released them.
type Secret struct {
	Slots    map[string]string // slot -> real value
	Facts    map[string]string // requests.AirlockSecret.Facts
	Type     string
	Limited  bool
	Channels []string
}

// Call is one request on a bound host as a row's code reads it: what the proxy read of it and of
// its grant, and what the proxy lends the row to answer it.
type Call struct {
	Request          *http.Request
	Rules            proxyrules.Rules    // the request's one copy of the rules
	Decision         *proxyrules.Request // the request as the decision reads it
	Grant            proxyrules.Grant    // the name and the placeholder the command sent
	GrantID          string
	Slot             string
	HoldsPlaceholder bool
	Placeholders     map[string]string // the grant's placeholder of each slot of the name
	Host             string            // the CONNECT host, ASCII lower-cased
	Authority        string            // the CONNECT target as a Host header writes it (no ":443")
	LiveHosts        func() []string   // the name's hosts in the rules in force now, not the request's copy
	Sent             http.Header       // the request's headers as the decision read them
	Secret           Secret            // zero until the grant's values are read
	Swapped          http.Header       // the decision's swap; nil until it allowed
	Now              func() time.Time
	Fresh            func(expires time.Time) bool // a held token still usable: zero, or 5 minutes or more from now
	Upstream         http.RoundTripper            // the proxy's own upstream transport
	Reason           func(error) string           // how an upstream error reads (proxy's upstreamReason)
	SlotPlaceholder  func(ctx context.Context, slot string) (string, error)
	Minted           func(slot, token string) // writes the mint line for a token a row got
}

// Out is what a request leaves with once a row put its credential in.
type Out struct {
	Header       http.Header
	RawQuery     string
	Body         []byte                                    // nil: the request's own body
	Release      func()                                    // run when the round trip ends; nil for none
	Scan         http.Header                               // what the leftover scan reads; nil: the swap's scan
	Transport    func(http.RoundTripper) http.RoundTripper // nil keeps the proxy's
	NoForwarding bool                                      // restore none of the command's forwarding headers
	Drop         []string                                  // more headers to delete before sending
}

// Refusal is a row's refusal of a request: a status, a code and the broker's words, or a grant
// read the row made that failed (Read and Err), which the proxy answers as it answers every grant
// read.
type Refusal struct {
	Status       int
	Code, Reason string
	Read         string // with Err: a grant read the row made, answered by the proxy's grantRefusal
	Err          error
}

// Answer is a row's own answer to a request it answers itself.
type Answer struct {
	Status int
	Header http.Header
	Body   []byte
}

// The codes a row refuses with that serveBound's shared code also refuses with.
const (
	CodeProtocolSwitch    = "PROTOCOL_SWITCH_REFUSED"
	CodeNoValue           = "NO_VALUE_RELEASED"
	CodeNotAllowed        = "REQUEST_NOT_ALLOWED"
	CodeChannelNotAllowed = "CHANNEL_NOT_ALLOWED"
)
