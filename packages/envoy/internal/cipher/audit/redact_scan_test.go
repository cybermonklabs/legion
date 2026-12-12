package audit

import (
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
)

// knownCredentialRuns answers exactly the matches knownCredential.FindAllStringIndex answers, on
// texts made of every token shape whole and cut short, every anchor alone, PEM blocks whole, open
// and back to back, and ordinary text, so skipping to the anchors loses, adds and moves no match.
func TestKnownCredentialRunsAreTheWholePatternsMatches(t *testing.T) {
	t.Parallel()
	if knownCredentialAnchored == nil || len(credentialAnchors) == 0 {
		t.Fatal("every known-credential alternative starts with a literal, so the anchored scan must be in use")
	}
	pemStart, pemEnd := shaped("-----BEGIN ", "PRIVATE KEY-----"), shaped("-----END ", "PRIVATE KEY-----")
	pieces := []string{
		shaped("gh", "p_"), shaped("gh", "s_"), shaped("github", "_pat_"), shaped("AK", "IA"), shaped("AS", "IA"),
		shaped("ya", "29."), shaped("xo", "xd-"), shaped("xo", "xb-"), shaped("xo", "x"), "gh", "A", "-----BEGIN ",
		pemStart, pemEnd, shaped("-----BEGIN RSA ", "PRIVATE KEY-----"), "\n",
		strings.Repeat("a1", 10), strings.Repeat("Z9", 9), "A1B2C3D4E5F6G7H8", "_x_", "%2F", "+=", "-", ".", " ", "é", "界",
		strings.Repeat("w", 40),
	}
	rng := rand.New(rand.NewPCG(7123, 2026))
	texts := []string{"", "plain text", strings.Repeat("w", 1<<16), pemStart + "body" + pemEnd + pemStart + "open"}
	// Anchors closer than one in denseAnchorBytes, past denseAnchorTries, with whole tokens and an
	// open PEM block after them: the scan hands the rest of each text to the whole pattern.
	token := shaped("gh", "p_") + strings.Repeat("a1", 18)
	for _, dense := range []string{strings.Repeat("gh", 4096), strings.Repeat("AKI", 8000), strings.Repeat(shaped("xo", "x"), 3000)} {
		texts = append(texts, dense+token+dense+pemStart+"tail", token+dense+shaped("AK", "IA")+strings.Repeat("Z9", 9)+dense)
	}
	for range 4000 {
		var b strings.Builder
		for range 1 + rng.IntN(24) {
			b.WriteString(pieces[rng.IntN(len(pieces))])
		}
		texts = append(texts, b.String())
	}
	matched := 0
	for _, text := range texts {
		want := knownCredential.FindAllStringIndex(text, -1)
		got := knownCredentialRuns(text)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("knownCredentialRuns(%q) = %v; the whole pattern matches %v", text, got, want)
		}
		matched += len(want)
	}
	if matched < 1000 {
		t.Fatalf("the generated texts held %d matches; too few to show the scan keeps them", matched)
	}
}
