// Package entitlementwire is the wire contract of the secrets broker's entitlement routes: who
// the broker holds entitled, as a direct member of one of the deployment's roster groups until
// that membership's end, and whether a person is a member of a group. A client outside this module
// reads the same types, and testdata holds one answer of each kind for a client's own tests.
package entitlementwire

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"
)

const (
	// ListPath answers the whole List; with after=<digest>&wait=<seconds> it answers once the
	// list's digest differs from after, or once the wait ends.
	ListPath = "/v1/entitlement"
	// MembershipPath answers a MembershipRequest with a MembershipAnswer.
	MembershipPath = "/v1/entitlement/membership"
	// MaxWait is the longest wait ListPath holds a request for: the broker ends every request at
	// 45 seconds, and a wait must answer before that.
	MaxWait = 30 * time.Second
)

// List is everyone the broker holds entitled, as of AsOf.
type List struct {
	// Digest is Digest(Groups, People): a client that holds a list asks for the next one after it.
	Digest string `json:"digest"`
	// AsOf is the broker's clock when it answered.
	AsOf time.Time `json:"as_of"`
	// Groups are the roster groups, sorted.
	Groups []string `json:"groups"`
	// People are the entitled people alone, sorted by Person.
	People []Person `json:"people"`
}

// Person is one entitled person and every membership of theirs that has not ended.
type Person struct {
	// Person is the person's lowercase address.
	Person string `json:"person"`
	// Memberships are sorted by Group; an ended membership is left out.
	Memberships []Membership `json:"memberships"`
}

// Membership is a direct membership of one roster group.
type Membership struct {
	// Group is the roster group's lowercase address.
	Group string `json:"group"`
	// EndsAt is when the membership ends, in UTC, or null for no end.
	EndsAt *time.Time `json:"ends_at"`
	// EndMissing marks a membership of a group that ends its members by an attribute, whose
	// member has neither an expiry nor that attribute: it has no end, and an administrator
	// should give it one.
	EndMissing bool `json:"end_missing"`
}

// MembershipRequest asks whether Member is a member of Group, through nested groups.
type MembershipRequest struct {
	// Group is the lowercase address of the group asked about, one the caller's entry lists.
	Group string `json:"group"`
	// Member is the address of the person asked about.
	Member string `json:"member"`
}

// MembershipAnswer answers a MembershipRequest.
type MembershipAnswer struct {
	// Member is whether the group's members include Member, directly or through a nested group,
	// by a read of the group made at most ten minutes before.
	Member bool `json:"member"`
}

// Refusal is the body of every answer of the routes that is not a 200.
type Refusal struct {
	// Code is the refusal's code, such as GROUP_NOT_ALLOWED.
	Code string `json:"code"`
	// Error is the refusal's words for a person to read.
	Error string `json:"error"`
}

// Digest is the hex SHA-256 of the canonical JSON of {"groups":groups,"people":people}: the
// compact encoding/json form, fields in the order of these types, each end in UTC as RFC 3339
// with no fraction for a whole second, and an absent list as []. Two brokers that hold the same
// list answer the same digest, whatever zone an end was read in.
func Digest(groups []string, people []Person) string {
	canonical := struct {
		Groups []string `json:"groups"`
		People []Person `json:"people"`
	}{Groups: groups, People: make([]Person, 0, len(people))}
	if canonical.Groups == nil {
		canonical.Groups = []string{}
	}
	for _, person := range people {
		memberships := make([]Membership, 0, len(person.Memberships))
		for _, m := range person.Memberships {
			if m.EndsAt != nil {
				end := m.EndsAt.UTC()
				m.EndsAt = &end
			}
			memberships = append(memberships, m)
		}
		canonical.People = append(canonical.People, Person{Person: person.Person, Memberships: memberships})
	}
	// The value holds strings, booleans and times alone, which always encode.
	encoded, _ := json.Marshal(canonical)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}
