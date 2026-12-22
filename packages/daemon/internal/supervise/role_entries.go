package supervise

import (
	"encoding/json"
	"fmt"
	"maps"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// RoleEntry is what a claim records of the phase entries of one role other than its own
// (Claim.RoleEntries): Given, the entry of that role's last task the claim was queued, as
// Claim.GivenEntry is of the claim's own role, and Served, the entry of that role's last confirmed
// task the claim retired, as Claim.ServedEntry is.
type RoleEntry struct {
	Given  int64 `json:"given"`
	Served int64 `json:"served"`
}

// RoleEntries is a claim's RoleEntry of each role other than its own whose step it was queued a
// task of, by that role (Claim.RoleEntries). Phase entries are numbered per role: the workflow's
// enter raises a step's entry above every entry that role holds in its runs or legacy phase rows.
// An entry of one role says nothing of another's. A claim works steps of two roles where a stored run
// of a step of another role names it (a run keeps the claim its start wrote, record.StepRunClaim),
// and where a step of another role runs on a role's own claim, as the owner's steps run on the
// issue's own architect's. Its copies share the map, so every change makes a new one (with), and
// nothing writes into it in place.
type RoleEntries map[claim.Role]RoleEntry

// with is e with role's entries set to entry, as a new map.
func (e RoleEntries) with(role claim.Role, entry RoleEntry) RoleEntries {
	next := maps.Clone(e)
	if next == nil {
		next = RoleEntries{}
	}
	next[role] = entry
	return next
}

// OwnRole says whether role is the own role of a claim of role own, the role whose entries the
// claim's GivenEntry, ServedEntry and Handshake are: role itself, a role of "" (a request or a task
// that names none, an operator's own among them), and every role of a claim of no role, which a
// record built with none is, read as one that works its one role as every claim did before a
// claim could work two.
func OwnRole(own, role claim.Role) bool {
	return role == "" || own == "" || role == own
}

// GivenEntryOf is the entry of role's last task a claim was queued, for a claim of role own, given
// entry given of that role (Claim.GivenEntry) and others of every other (Claim.RoleEntries): given
// for its own role (OwnRole), and the entry others records for any other role, 0 for a role whose
// task it was never queued. It is the one reading by role of what a claim was given, which the
// claim's machine (Claim.GivenEntryOf) and the record's reading of a claim
// (record.RoleClaim.GivenEntryOf) both make, so a request, a run and a view of one role are never
// weighed against an entry of another.
func GivenEntryOf(own claim.Role, given int64, others RoleEntries, role claim.Role) int64 {
	if OwnRole(own, role) {
		return given
	}
	return others[role].Given
}

// GivenEntryOf is the entry of role's last task this claim was queued (GivenEntryOf over the
// claim's own GivenEntry and its RoleEntries).
func (c Claim) GivenEntryOf(role claim.Role) int64 {
	return GivenEntryOf(c.Role, c.GivenEntry, c.RoleEntries, role)
}

// otherRole is role where it is a role other than c's own (OwnRole), and "" where it is c's own:
// the role a delivery of a request of role records (Delivery.Role).
func (c Claim) otherRole(role claim.Role) claim.Role {
	if OwnRole(c.Role, role) {
		return ""
	}
	return role
}

// servedEntryOf reads role's retired entry: ServedEntry for the claim's own role, and
// RoleEntries[role].Served for another. A role with no recorded entry reads 0.
func (c Claim) servedEntryOf(role claim.Role) int64 {
	if other := c.otherRole(role); other != "" {
		return c.RoleEntries[other].Served
	}
	return c.ServedEntry
}

// pendingOf reads c.Pending only when it belongs to role. A task of another role carries no
// entry for role, even when its entry number is the same.
func (c Claim) pendingOf(role claim.Role) *Delivery {
	if p := c.Pending; p != nil && p.Role == c.otherRole(role) {
		return p
	}
	return nil
}

// HoldsEntryOf says whether c holds pending a task of role's phase entry entry: a task carrying
// that entry, of role (pendingOf). A task of another role carrying the same number holds none of
// role's work, since each role numbers its entries apart.
func (c Claim) HoldsEntryOf(role claim.Role, entry int64) bool {
	p := c.pendingOf(role)
	return p != nil && entry > 0 && p.Entry == entry
}

// EncodeRoleEntries is e as the store keeps it (claims.role_entries): a JSON object by role, `{}`
// for a claim that records no other role's entries.
func EncodeRoleEntries(e RoleEntries) ([]byte, error) {
	if len(e) == 0 {
		return []byte("{}"), nil
	}
	return json.Marshal(e)
}

// DecodeRoleEntries reads raw, the store's claims.role_entries, back: nil for a claim that records
// no other role's entries (`{}`, or no value), so a claim read back is the claim written.
func DecodeRoleEntries(raw []byte) (RoleEntries, error) {
	var e RoleEntries
	if len(raw) == 0 {
		return nil, nil
	}
	if err := json.Unmarshal(raw, &e); err != nil {
		return nil, fmt.Errorf("decode the entries of the other roles a claim works: %w", err)
	}
	if len(e) == 0 {
		return nil, nil
	}
	return e, nil
}

// ConfirmedMergeEntry reads actual serving work. Unlike ServingEntry, a first merely given or
// delivered task is not a fallback: a scoped ask requires a confirmed merger turn.
func (c Claim) ConfirmedMergeEntry() (uint64, int64) {
	if p := c.Pending; p != nil && !p.ConfirmedAt.IsZero() {
		if p == c.pendingOf(claim.RoleMerger) && p.Phase == phase.Merging {
			return p.Generation, p.Entry
		}
		return 0, 0
	}
	if c.ServingRetroRun != 0 || c.ServingCheckLook != (CheckLook{}) {
		return 0, 0
	}
	return c.ServingGeneration, c.servedEntryOf(claim.RoleMerger)
}
