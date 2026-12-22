package w3

import (
	"strings"
	"testing"
)

func TestLedgerRefusesOversizedBody(t *testing.T) {
	body := strings.Repeat("x", 65530) + "\n## Ledger\nold\n"
	if _, err := SpliceLedger(body, "## Ledger\nnew\n"); err == nil {
		t.Fatal("accepted a body above GitHub's character limit")
	}
	if _, err := SpliceLedger("intro\n## Ledger\nold\n", "## Ledger\nnew\n"); err != nil {
		t.Fatal(err)
	}
}

func TestCitationPinsFollowTheirClause(t *testing.T) {
	line := "- x (`internal/bus/async.go:225-252` at this head), base `a_test.go:151` and (`:307`), fixed on `main` by #1 `1e3411a725aa` (`cmd/listener/main_test.go:901`), (`b.go:5` at `940ad3a2b1fb`); the next clause (`:160`), (`c.go:7`, `09146afdc9a8`)"
	got := ParseCitations(line)
	want := []struct {
		name, pin, commit string
		start, end        int
	}{
		{"internal/bus/async.go", "head", "", 225, 252},
		{"a_test.go", "base", "", 151, 151},
		{"a_test.go", "base", "", 307, 307},
		{"cmd/listener/main_test.go", "main", "", 901, 901},
		{"b.go", "named", "940ad3a2b1fb", 5, 5},
		{"b.go", "named", "940ad3a2b1fb", 160, 160},
		{"c.go", "", "", 7, 7},
	}
	if len(got) != len(want) {
		t.Fatalf("parsed %d citations, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		g := got[i]
		if g.Name != w.name || g.Pin != w.pin || g.Commit != w.commit || g.Start != w.start || g.End != w.end {
			t.Errorf("citation %d = %+v, want %+v", i, g, w)
		}
	}
}

func TestArtifactMembersAndHeadClaims(t *testing.T) {
	members := ArtifactMembers("- C P584-*: dispatch://INFRA-8446/artifact/step2-live-and-manifest-b2f34681-tar-gz (`manifest.md` and `patches/`); `main` changed none of `relay_socket.go`")
	if len(members) != 2 || members[0].File != "manifest.md" || members[1].File != "patches/" {
		t.Fatalf("artifact members = %+v, want manifest.md and patches/", members)
	}
	claims := HeadClaims("- Issue pod at `3bd920b6ae84`, this head\n- at `09146afdc9a8`, the head before that merge\n- this head (`eb2934face43`)")
	if len(claims) != 2 || claims[1][0] != "3bd920b6ae84" || claims[3][0] != "eb2934face43" {
		t.Fatalf("head claims = %v, want lines 1 and 3 only", claims)
	}
}

func TestAnAdaptedItemIsFoundAtItsOwnLines(t *testing.T) {
	src := `package p

func TestWrapper(t *testing.T) {
	t.Parallel()
	helper(t, 1)
}

// helper reads the consumer and fails when the server refuses it.
func helper(t *testing.T, n int) {
	got := read(n)
	if got != n {
		t.Fatalf("read %d, want %d", got, n)
	}
}

// keep holds the lane until the claim's window has passed, and then
// hands the copy over to the next holder whose record names the role.
func keep() {
	other()
}
`
	s, err := ParseSource("p_test.go", []byte(src), nil)
	if err != nil {
		t.Fatal(err)
	}
	moved := Item{Kind: "statement", Text: "got := read(n)"}
	if start, end, how, ok := locateItem(s, "TestWrapper", moved); !ok || start != 10 || end != 10 || how != "text in helper" {
		t.Errorf("an item moved into the helper the wrapper calls = lines %d-%d by %q (%v), want line 10 by text in helper", start, end, how, ok)
	}
	if start, _, how, _ := locateItem(s, "TestWrapper", Item{Kind: "statement", Text: "t.Parallel()"}); start != 4 || how != "text" {
		t.Errorf("an item still in the wrapper = line %d by %q, want line 4 by text", start, how)
	}
	reworded := Item{Kind: "comment", Text: "// keep holds the lane while its claim is alive, then passes the kept copy to a holder."}
	if start, end, how, ok := locateItem(s, "keep", reworded); !ok || start != 16 || end != 17 || how != "comment" {
		t.Errorf("a reworded doc comment = lines %d-%d by %q (%v), want its comment, lines 16-17", start, end, how, ok)
	}
}
