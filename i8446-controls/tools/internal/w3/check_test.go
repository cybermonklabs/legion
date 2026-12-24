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

func TestAnArmCarriesOnlyWhereTheHeadChangesNoFileOfItsPackage(t *testing.T) {
	changed := []string{"packages/envoy/internal/bus/async.go", "packages/envoy/internal/bus/every_send_payload_test.go"}
	if !carriedArm(changed, "cmd/listener") {
		t.Error("an arm of cmd/listener did not carry across a change to internal/bus alone")
	}
	if carriedArm(changed, "internal/bus") {
		t.Error("an arm of internal/bus carried across a change to internal/bus")
	}
	if !carriedArm(changed, "internal/bu") || !carriedArm([]string{"packages/envoy/internal/business/x.go"}, "internal/bus") {
		t.Error("a package matched another whose name it starts")
	}
	if carriedArm(nil, "") {
		t.Error("an arm naming no package carried")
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
	claims := HeadClaims("- Issue pod at `3bd920b6ae84`, this head\n- at `09146afdc9a8`, the head before that merge\n- this head (`eb2934face43`)\n- This head `08ff09c0ba84` has three closes")
	if len(claims) != 3 || claims[1][0] != "3bd920b6ae84" || claims[3][0] != "eb2934face43" || claims[4][0] != "08ff09c0ba84" {
		t.Fatalf("head claims = %v, want lines 1, 3 and 4 only", claims)
	}
}

func TestAListedRangeMatchesOnlyTheSameLines(t *testing.T) {
	held := LineRanges([]int{3, 4, 5, 9, 11, 12})
	if held != "3-5,9,11-12" {
		t.Fatalf("LineRanges = %q, want 3-5,9,11-12", held)
	}
	for _, same := range []string{"3-5,9,11-12", "9, 3-5, 11-12", "3,4,5,9,11,12"} {
		if NormalRanges(same) != held {
			t.Errorf("NormalRanges(%q) = %q, want it to equal %q", same, NormalRanges(same), held)
		}
	}
	for _, other := range []string{"3-5,11-12", "3-5,9,11-13", "3-5,9,x"} {
		if NormalRanges(other) == held {
			t.Errorf("NormalRanges(%q) equals %q, want it to differ", other, held)
		}
	}
}
