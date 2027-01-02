package dispatchsettings

import (
	"encoding/json"
	"os"
	"testing"
)

func TestKnownRefusalSourcesEqualBun(t *testing.T) {
	raw, err := os.ReadFile("testdata/broker_refusal_sources.json")
	if err != nil {
		t.Fatal(err)
	}
	var bun []string
	if err := json.Unmarshal(raw, &bun); err != nil {
		t.Fatal(err)
	}
	ours := knownRefusalSources()
	if len(ours) != len(bun) {
		t.Fatalf("Go has %d patterns, Bun has %d", len(ours), len(bun))
	}
	for at := range bun {
		if ours[at] != bun[at] {
			t.Errorf("pattern %d:\nGo:  %s\nBun: %s", at, ours[at], bun[at])
		}
	}
}

func TestIsKnownBrokerRefusal(t *testing.T) {
	person, other, session := "ann@example.com", "bob@example.com", "s-1"
	cases := []struct {
		text    string
		context refusalContext
		want    bool
	}{
		{"The machine login has ended.", refusalContext{}, true},
		{"The machine login has ended", refusalContext{}, false},
		{"too many token requests; try again later", refusalContext{}, true},
		{"ann@example.com's credentials are held by Dispatch; they work again when ann@example.com signs in to Dispatch, or when Dispatch can confirm ann@example.com with Google again", refusalContext{}, true},
		{"ann@example.com's credentials are held by Dispatch; they work again when bob@example.com signs in to Dispatch, or when Dispatch can confirm ann@example.com with Google again", refusalContext{}, false},
		{"ANN@example.com revoked this machine's sign-in, so the key this proof was signed with trades nothing. Sign in again with `agent-secrets login`.", refusalContext{person: &person}, true},
		{"ann@example.com revoked this machine's sign-in, so the key this proof was signed with trades nothing. Sign in again with `agent-secrets login`.", refusalContext{person: &other}, false},
		{"No registration says this pod may write under the session name 's-1'. A pod writes under a session name its deployment registered for it.", refusalContext{session: &session}, true},
		{"No registration says this pod may write under the session name 's-2'. A pod writes under a session name its deployment registered for it.", refusalContext{session: &session}, false},
		{"No registration says this pod may write under the session name 's\u00a01'. A pod writes under a session name its deployment registered for it.", refusalContext{}, false},
		{"pod_session_not_registered: No registration says this pod may write under the session name 's-1'. A pod writes under a session name its deployment registered for it.", refusalContext{session: &session}, true},
		{"INVALID_THING: The machine login has ended.", refusalContext{}, true},
		{"The subject token was refused: exchange: the subject token carries no such claim: the subject token's sub claim is not 40 lowercase hex characters, or 64 for a SHA-256 repository.", refusalContext{}, true},
	}
	for _, c := range cases {
		if got := isKnownBrokerRefusal(c.text, c.context); got != c.want {
			t.Errorf("isKnownBrokerRefusal(%q) = %v, want %v", c.text, got, c.want)
		}
	}
}
