package toolwrap

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// NewIdentity is the identity a tool account gives its tools: the account's UID, its primary GID,
// and every group it belongs to (os/user's GroupIds, which also lists the primary group). It
// refuses an account that would give tools root's user or root's group: a tool in group 0 reads
// every root-owned file that is group-readable.
func NewIdentity(uid, gid string, groups []string) (*Identity, error) {
	u, err := parseID(uid)
	if err != nil {
		return nil, fmt.Errorf("read UID: %w", err)
	}
	if u == 0 {
		return nil, errors.New("uid 0 is not allowed")
	}
	g, err := parseID(gid)
	if err != nil {
		return nil, fmt.Errorf("read GID: %w", err)
	}
	if g == 0 {
		return nil, errors.New("gid 0 is not allowed: tools would keep the root group")
	}
	ids := make([]uint32, 0, len(groups))
	for _, group := range groups {
		id, err := parseID(group)
		if err != nil {
			return nil, fmt.Errorf("read supplementary GID: %w", err)
		}
		if id == 0 {
			return nil, errors.New("group 0 is not allowed: tools would keep the root group")
		}
		ids = append(ids, id)
	}
	return &Identity{UID: u, GID: g, Groups: ids}, nil
}

// Flag writes the identity as "uid:gid:group,group", the form ParseIdentityFlag reads.
func (id *Identity) Flag() string {
	groups := make([]string, len(id.Groups))
	for i, g := range id.Groups {
		groups[i] = strconv.FormatUint(uint64(g), 10)
	}
	return fmt.Sprintf("%d:%d:%s", id.UID, id.GID, strings.Join(groups, ","))
}

// ParseIdentityFlag reads the form Flag writes, with NewIdentity's refusals.
func ParseIdentityFlag(s string) (*Identity, error) {
	parts := strings.Split(s, ":")
	if len(parts) != 3 {
		return nil, fmt.Errorf("tool identity %q is not uid:gid:group,group", s)
	}
	var groups []string
	if parts[2] != "" {
		groups = strings.Split(parts[2], ",")
	}
	return NewIdentity(parts[0], parts[1], groups)
}

func parseID(s string) (uint32, error) {
	id, err := strconv.ParseUint(s, 10, 32)
	return uint32(id), err
}
