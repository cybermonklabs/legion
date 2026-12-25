package auditreader

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
)

// Makers is the set of the identities that may write a stream, each as the hub names it in an audit
// event's client.user.
type Makers struct {
	users map[string]struct{}
}

func NewMakers(users []string) (Makers, error) {
	if len(users) == 0 {
		return Makers{}, errors.New("the set of makers is empty; name each maker")
	}
	set := make(map[string]struct{}, len(users))
	for _, user := range users {
		if user == "" || strings.ContainsFunc(user, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
			return Makers{}, fmt.Errorf("the maker %q is empty, or holds a space or a control character", user)
		}
		set[user] = struct{}{}
	}
	return Makers{users: set}, nil
}

func (m Makers) Has(user string) bool {
	_, has := m.users[user]
	return has
}

// Digest is the same for two sets of the same users, in whatever order they were given.
func (m Makers) Digest() string {
	sum := sha256.New()
	for _, user := range slices.Sorted(maps.Keys(m.users)) {
		sum.Write([]byte(user + "\n"))
	}
	return "sha256:" + hex.EncodeToString(sum.Sum(nil))
}
