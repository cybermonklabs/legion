package policy

import "github.com/sjawhar/envoy/internal/cipher/record"

// GroupOwned reports whether the set serves name as a secret a group owns. Who is a member of
// the group rests on the set of group members a sync last told the broker (groups.Directory),
// which is not in Version, so a caller re-checks every grant of such a name on every use rather
// than only once Version moves.
func (s *Set) GroupOwned(name string) bool {
	return s.Secrets[name].ownership == ownerGroup
}

// Groups answers the group members the set's decisions ask (Loader.Groups), and nil for a set no
// Current published, which admits nobody to a group.
func (s *Set) Groups() record.Groups {
	return s.groups
}
