package entitlementwire

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// decodeStrict decodes data into v and fails on a field v does not name, so a fixture that drifts
// from the types fails here rather than decoding with a field dropped.
func decodeStrict(t *testing.T, name string, data []byte, v any) {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(v); err != nil {
		t.Fatalf("%s does not decode: %v", name, err)
	}
}

// sha256Hex is the hex SHA-256 of text, the digest the tests compute by hand.
func sha256Hex(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// TestTheDigestIsTheSHA256OfTheCanonicalJSON: the digest is the hex SHA-256 of the compact JSON
// of the groups and people, fields in the order of the types, an end read in UTC whatever zone it
// was given in. A client that holds a list compares digests, so two brokers that hold the same
// list must answer the same digest.
func TestTheDigestIsTheSHA256OfTheCanonicalJSON(t *testing.T) {
	t.Parallel()
	end := time.Date(2027, 1, 1, 2, 0, 0, 0, time.FixedZone("UTC+2", 2*60*60))
	people := []Person{{Person: "b@example.com", Memberships: []Membership{
		{Group: "a@example.com", EndsAt: &end},
		{Group: "c@example.com", EndMissing: true},
	}}}
	want := sha256Hex(`{"groups":["a@example.com","c@example.com"],"people":[{"person":"b@example.com","memberships":[` +
		`{"group":"a@example.com","ends_at":"2027-01-01T00:00:00Z","end_missing":false},` +
		`{"group":"c@example.com","ends_at":null,"end_missing":true}]}]}`)
	if got := Digest([]string{"a@example.com", "c@example.com"}, people); got != want {
		t.Fatalf("Digest = %s, want %s", got, want)
	}
	if people[0].Memberships[0].EndsAt.Location() == time.UTC {
		t.Fatal("Digest wrote UTC into the end it was given; it must read a copy")
	}
}

// TestAnEmptyListDigestsAsEmptyArrays: no groups and no people digest as empty arrays, nil or
// not, so a list with nobody in it has one digest.
func TestAnEmptyListDigestsAsEmptyArrays(t *testing.T) {
	t.Parallel()
	want := sha256Hex(`{"groups":[],"people":[]}`)
	if got := Digest(nil, nil); got != want {
		t.Fatalf("Digest(nil, nil) = %s, want %s", got, want)
	}
	if got := Digest([]string{}, []Person{}); got != want {
		t.Fatalf("Digest of empty lists = %s, want %s", got, want)
	}
	withNil := Digest([]string{"a@example.com"}, []Person{{Person: "b@example.com"}})
	withEmpty := Digest([]string{"a@example.com"}, []Person{{Person: "b@example.com", Memberships: []Membership{}}})
	if withNil != withEmpty {
		t.Fatalf("a person with nil memberships digests as %s, with none as %s", withNil, withEmpty)
	}
}

// TestEveryListFixtureDecodesAndHoldsItsDigest: each list fixture decodes into List with no field
// left over, is sorted as the broker answers it, writes every end in UTC, and carries the digest
// Digest answers for its groups and people.
func TestEveryListFixtureDecodesAndHoldsItsDigest(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"list.json", "list-after-removal.json"} {
		data, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		var list List
		decodeStrict(t, name, data, &list)
		if want := Digest(list.Groups, list.People); list.Digest != want {
			t.Errorf("%s holds digest %s, want %s", name, list.Digest, want)
		}
		if list.AsOf.IsZero() || len(list.Groups) == 0 || len(list.People) == 0 {
			t.Errorf("%s has no as_of, groups or people: %+v", name, list)
		}
		if !slices.IsSorted(list.Groups) {
			t.Errorf("%s groups are not sorted: %v", name, list.Groups)
		}
		if !slices.IsSortedFunc(list.People, func(a, b Person) int { return strings.Compare(a.Person, b.Person) }) {
			t.Errorf("%s people are not sorted by person", name)
		}
		for _, person := range list.People {
			if person.Person != strings.ToLower(person.Person) || len(person.Memberships) == 0 {
				t.Errorf("%s person %q is not lowercase or has no membership", name, person.Person)
			}
			if !slices.IsSortedFunc(person.Memberships, func(a, b Membership) int { return strings.Compare(a.Group, b.Group) }) {
				t.Errorf("%s memberships of %s are not sorted by group", name, person.Person)
			}
			for _, m := range person.Memberships {
				if !slices.Contains(list.Groups, m.Group) {
					t.Errorf("%s lists %s in %s, which is no roster group", name, person.Person, m.Group)
				}
				if m.EndsAt != nil && m.EndsAt.Location() != time.UTC {
					t.Errorf("%s writes the end of %s in %s outside UTC", name, person.Person, m.Group)
				}
				if m.EndMissing && m.EndsAt != nil {
					t.Errorf("%s marks the end of %s in %s missing beside an end", name, person.Person, m.Group)
				}
			}
		}
	}
}

// TestTheListFixtureCoversEachKindOfEnd: list.json holds the four people the fixture promises:
// one with no end, one ended by an expiry, one by the end attribute (midnight UTC), and one whose
// end is missing; list-after-removal.json is the same list after one removal.
func TestTheListFixtureCoversEachKindOfEnd(t *testing.T) {
	t.Parallel()
	read := func(name string) List {
		data, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		var list List
		decodeStrict(t, name, data, &list)
		return list
	}
	list, after := read("list.json"), read("list-after-removal.json")
	var noEnd, ended, missing int
	for _, person := range list.People {
		for _, m := range person.Memberships {
			switch {
			case m.EndMissing:
				missing++
			case m.EndsAt == nil:
				noEnd++
			default:
				ended++
				if !m.EndsAt.Equal(m.EndsAt.Truncate(24 * time.Hour)) {
					t.Errorf("list.json end of %s is not a midnight UTC", person.Person)
				}
			}
		}
	}
	if noEnd != 1 || ended != 2 || missing != 1 {
		t.Errorf("list.json holds %d memberships with no end, %d ended and %d missing an end, want 1, 2 and 1", noEnd, ended, missing)
	}
	if len(after.People) != len(list.People)-1 || after.Digest == list.Digest || !slices.Equal(after.Groups, list.Groups) {
		t.Errorf("list-after-removal.json is not list.json less one person: %d people, digest %s", len(after.People), after.Digest)
	}
}

// membershipCase is one file of testdata/membership: a request, the status the broker answers it
// with, and the body.
type membershipCase struct {
	Request MembershipRequest `json:"request"`
	Status  int               `json:"status"`
	Answer  json.RawMessage   `json:"answer"`
}

// TestEveryMembershipFixtureDecodes: each membership case decodes with no field left over, a 200
// answers a MembershipAnswer and a refusal a Refusal, and the four promised cases are there.
func TestEveryMembershipFixtureDecodes(t *testing.T) {
	t.Parallel()
	want := map[string]struct {
		status int
		member bool
		code   string
	}{
		"direct-member.json":     {status: 200, member: true},
		"nested-member.json":     {status: 200, member: true},
		"non-member.json":        {status: 200, member: false},
		"group-not-allowed.json": {status: 403, code: "GROUP_NOT_ALLOWED"},
	}
	seen := map[string]bool{}
	err := fs.WalkDir(os.DirFS("testdata/membership"), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(filepath.Join("testdata/membership", path))
		if err != nil {
			return err
		}
		var c membershipCase
		decodeStrict(t, path, data, &c)
		if c.Request.Group == "" || c.Request.Member == "" {
			t.Errorf("%s names no group or member", path)
		}
		expected, named := want[path]
		switch c.Status {
		case 200:
			var answer MembershipAnswer
			decodeStrict(t, path, c.Answer, &answer)
			if named && (expected.status != 200 || answer.Member != expected.member) {
				t.Errorf("%s answers 200 member %v, want %d member %v", path, answer.Member, expected.status, expected.member)
			}
		default:
			var refusal Refusal
			decodeStrict(t, path, c.Answer, &refusal)
			if refusal.Code == "" || refusal.Error == "" {
				t.Errorf("%s refuses with no code or error: %+v", path, refusal)
			}
			if named && (expected.status != c.Status || refusal.Code != expected.code) {
				t.Errorf("%s answers %d %s, want %d %s", path, c.Status, refusal.Code, expected.status, expected.code)
			}
		}
		seen[path] = true
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for name := range want {
		if !seen[name] {
			t.Errorf("testdata/membership has no %s", name)
		}
	}
}
