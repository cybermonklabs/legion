package supervise

import (
	"encoding/json"
	"fmt"
	"maps"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

type RoleEntry struct {
	Given  int64 `json:"given"`
	Served int64 `json:"served"`
}

type RoleEntries map[claim.Role]RoleEntry

func (e RoleEntries) with(role claim.Role, entry RoleEntry) RoleEntries {
	next := maps.Clone(e)
	if next == nil {
		next = RoleEntries{}
	}
	next[role] = entry
	return next
}

func OwnRole(own, role claim.Role) bool {
	return role == "" || own == "" || role == own
}

func GivenEntryOf(own claim.Role, given int64, others RoleEntries, role claim.Role) int64 {
	if OwnRole(own, role) {
		return given
	}
	return others[role].Given
}

func (c Claim) GivenEntryOf(role claim.Role) int64 {
	return GivenEntryOf(c.Role, c.GivenEntry, c.RoleEntries, role)
}

func (c Claim) otherRole(role claim.Role) claim.Role {
	if OwnRole(c.Role, role) {
		return ""
	}
	return role
}

func (c Claim) servedEntryOf(role claim.Role) int64 {
	if other := c.otherRole(role); other != "" {
		return c.RoleEntries[other].Served
	}
	return c.ServedEntry
}

func (c Claim) pendingOf(role claim.Role) *Delivery {
	if p := c.Pending; p != nil && p.Role == c.otherRole(role) {
		return p
	}
	return nil
}

func (c Claim) HoldsEntryOf(role claim.Role, entry int64) bool {
	p := c.pendingOf(role)
	return p != nil && entry > 0 && p.Entry == entry
}

func EncodeRoleEntries(e RoleEntries) ([]byte, error) {
	if len(e) == 0 {
		return []byte("{}"), nil
	}
	return json.Marshal(e)
}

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
