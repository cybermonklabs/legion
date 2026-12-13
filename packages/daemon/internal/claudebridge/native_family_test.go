package claudebridge

import "testing"

// The family of a native UUID is every bit but its low 31 (familyOf). The vectors are written by
// hand from dispatchUUID, whose low 31 bits are 0x33333333: attempt 1 XORs them to 0x33333332,
// attempt 2 to 0x33333331 and attempt 2147483647 to 0x4ccccccc. Each attempt's UUID and the legacy
// UUID share one family, as two attempts' UUIDs do, though no two of them are equal. A UUID that
// differs in the bit above the low 31, in its version, or in any other bit of the family, is
// another message's. An ID that is not a UUID in its 36-character text form has no family.
func TestUUIDsOfOneMessageShareAFamilyAndNoOthersDo(t *testing.T) {
	legacy, ok := familyOf(dispatchUUID)
	if !ok {
		t.Fatalf("the legacy UUID %s has no family", dispatchUUID)
	}
	for _, row := range []struct {
		name, uuid string
		same       bool
	}{
		{name: "attempt 1", uuid: "33333333-3333-4333-8333-333333333332", same: true},
		{name: "attempt 2", uuid: "33333333-3333-4333-8333-333333333331", same: true},
		{name: "attempt 2147483647", uuid: "33333333-3333-4333-8333-33334ccccccc", same: true},
		{name: "attempt 2147483647 in upper case", uuid: "33333333-3333-4333-8333-33334CCCCCCC", same: true},
		{name: "the bit above the low 31", uuid: "33333333-3333-4333-8333-3333b3333333"},
		{name: "another version", uuid: "33333333-3333-5333-8333-333333333333"},
		{name: "the highest bit", uuid: "b3333333-3333-4333-8333-333333333333"},
		{name: "another message", uuid: "44444444-4444-4444-8444-444444444445"},
	} {
		t.Run(row.name, func(t *testing.T) {
			family, ok := familyOf(row.uuid)
			if !ok {
				t.Fatalf("%s has no family", row.uuid)
			}
			if (family == legacy) != row.same {
				t.Fatalf("%s shares the legacy UUID's family: %t, want %t", row.uuid, family == legacy, row.same)
			}
		})
	}
	for _, id := range []string{
		"",
		"opaque-message",
		"33333333333343338333333333333333",
		"33333333-3333-4333-8333_333333333333",
		"33333333-3333-4333-8333-33333333333g",
		"33333333-3333-4333-8333-3333333333333",
	} {
		if _, ok := familyOf(id); ok {
			t.Errorf("%q, which is no UUID in its text form, has a family", id)
		}
	}
}
