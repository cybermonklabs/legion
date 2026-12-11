package audit

import (
	"math"
	"strings"
	"testing"
)

func TestACursorHasOneFixedWidthFormInKeyOrder(t *testing.T) {
	t.Parallel()
	g := SourceGeneration{0x0f, 0x1e, 0x2d, 0x3c, 0x4b, 0x5a, 0x69, 0x78, 0x87, 0x96, 0xa5, 0xb4, 0xc3, 0xd2, 0xe1, 0xf0}
	const text = "0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0"
	if g.String() != text {
		t.Fatalf("generation text = %s", g.String())
	}
	if parsed, err := ParseSourceGeneration(text); err != nil || parsed != g {
		t.Fatalf("generation parse = %v, %v", parsed, err)
	}
	for _, bad := range []string{"", strings.ToUpper(text), text[:35], text + "0", strings.Replace(text, "-", "_", 1), "0f1e2d3c4b5a-6978-8796-a5b4c3d2e1f0-", "0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1fg"} {
		if _, err := ParseSourceGeneration(bad); err == nil {
			t.Fatalf("generation %q accepted", bad)
		}
	}

	// Positions in export order: the legacy phase by id, then (xact_id, id), a transaction's
	// rows split across positions.
	ordered := []Cursor{
		GenerationStart(g),
		{g, CursorLegacy, 0, 1}, {g, CursorLegacy, 0, 9}, {g, CursorLegacy, 0, 10}, {g, CursorLegacy, 0, math.MaxInt64},
		{g, CursorXact, 0, 0}, {g, CursorXact, 3, 900}, {g, CursorXact, 7, 1}, {g, CursorXact, 7, 2}, {g, CursorXact, 10, 1},
		{g, CursorXact, math.MaxUint64, math.MaxInt64},
	}
	for want, c := range map[string]Cursor{
		"l-00000000000000000000-0000000000000000000": ordered[0],
		"x-00000000000000000007-0000000000000000002": ordered[8],
		"x-18446744073709551615-9223372036854775807": ordered[10],
	} {
		if c.Position() != want {
			t.Fatalf("position = %s, want %s", c.Position(), want)
		}
	}
	for i, c := range ordered {
		position := c.Position()
		if err := c.Validate(); err != nil || len(position) != CursorPositionBytes {
			t.Fatalf("%+v: %v, %q", c, err, position)
		}
		if parsed, err := ParseCursor(g, position); err != nil || parsed != c {
			t.Fatalf("parse %s = %+v, %v", position, parsed, err)
		}
		if i > 0 {
			previous := ordered[i-1]
			if previous.Compare(c) >= 0 || c.Compare(previous) <= 0 || previous.Position() >= position {
				t.Fatalf("%s and %s are out of order", previous.Position(), position)
			}
		}
	}
	other := ordered[8]
	other.Generation[15]++
	if other.Compare(ordered[8]) == 0 {
		t.Fatal("positions of two generations compared equal")
	}
	for _, bad := range []string{
		"",
		"l-00000000000000000001-0000000000000000001",
		"y-00000000000000000001-0000000000000000001",
		"L-00000000000000000000-0000000000000000001",
		"x-18446744073709551616-0000000000000000001",
		"x-00000000000000000001-9223372036854775808",
		"x_00000000000000000001-0000000000000000001",
		"x-0000000000000000001-00000000000000000001",
		"x-0000000000000000000a-0000000000000000001",
		"x-00000000000000000001-000000000000000001",
		"x-+0000000000000000001-0000000000000000001",
	} {
		if _, err := ParseCursor(g, bad); err == nil {
			t.Fatalf("position %q accepted", bad)
		} else if bad != "" && strings.Contains(err.Error(), bad[2:]) {
			t.Fatalf("diagnostic repeats its input: %v", err)
		}
	}
	for _, bad := range []Cursor{{g, CursorLegacy, 1, 1}, {g, 'y', 0, 1}, {g, CursorXact, 1, -1}} {
		if err := bad.Validate(); err == nil {
			t.Fatalf("cursor %+v accepted", bad)
		}
	}
}
