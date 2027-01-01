package core

import (
	"strings"
	"testing"
)

func TestABodyWithoutAMemberTakesTheRoomOfItsOwnLength(t *testing.T) {
	t.Parallel()
	const want = `{"phase":"plan"}`
	data := []byte(`{"issue":` + strings.Repeat(" ", 1<<20) + `"TEST-1","phase":"plan"}`)
	members, err := BodyMembers(data)
	if err != nil {
		t.Fatal(err)
	}
	left := WithoutMembers(data, members, []string{"issue"})
	if string(left) != want {
		t.Fatalf("the body without issue is %.80q, want %q", left, want)
	}
	if cap(left) > 2*len(want) {
		t.Errorf("%d bytes are left in a room of %d, want a room near their own length", len(left), cap(left))
	}
}
