package credentialform_test

import (
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/credentialform"
	"github.com/sjawhar/envoy/internal/credentialform/credentialformtest"
)

func TestACredentialOfEachFormIsMaskedWhole(t *testing.T) {
	t.Parallel()
	for _, planted := range credentialformtest.Planteds(t) {
		for _, around := range []struct{ before, after string }{
			{"", ""}, {"before ", " after"}, {`{"token":"`, `"}`}, {"Bearer ", ", then more"}, {"é", "é"}, {"line\n", "\nline"},
		} {
			got, held := credentialform.Mask(around.before + planted.Text + around.after)
			if want := around.before + credentialform.Mark + around.after; got != want || !held {
				t.Errorf("Mask of %s between %q and %q = %q, %t; want %q, true", planted.Name, around.before, around.after, got, held, want)
			}
		}
	}
}

func TestTwoCredentialsWithNothingBetweenThemLeaveNoTail(t *testing.T) {
	t.Parallel()
	planteds := credentialformtest.Planteds(t)
	for _, first := range planteds {
		for _, second := range planteds {
			if got, _ := credentialform.Mask("a " + first.Text + second.Text + " z"); got != "a "+credentialform.Mark+" z" {
				t.Errorf("Mask of %s and then %s = %q; want one mark", first.Name, second.Name, got)
			}
		}
	}
}

func TestTextThatHoldsNoCredentialIsKept(t *testing.T) {
	t.Parallel()
	for _, text := range credentialformtest.Ordinary {
		if got, held := credentialform.Mask(text); got != text || held {
			t.Errorf("Mask(%q) = %q, %t; want it as it is, false", text, got, held)
		}
	}
}

// Spans skips bytes of a credential that it has found; this holds it to a search from every byte.
func TestSpansCoverWhatASearchFromEachByteFinds(t *testing.T) {
	t.Parallel()
	pieces := []string{
		"-----BEGIN PRIVATE KEY-----", "-----BEGIN RSA PRIVATE KEY-----", "-----END PRIVATE KEY-----", "BEGIN PRIVATE KEY-----", "END PRIVATE KEY-----", "-----",
		"eyJ", "eyJhbGciOiJFUzI1NiJ9", ".", ".", strings.Repeat("s", 43), "ghp_", "ghs_", "gh", "_", strings.Repeat("A", 36), strings.Repeat("A", 16),
		"github_pat_", "AKIA", "ASIA", "ya29.", "xoxd-", "xoxb-", "tskey-", "sk-ant-", "dsp_", "a", "Z", "%2B", " ", "\n", "é",
	}
	random := rand.New(rand.NewPCG(7, 350))
	held := 0
	for range 20000 {
		var text strings.Builder
		for range 1 + random.IntN(14) {
			text.WriteString(pieces[random.IntN(len(pieces))])
		}
		got := coverage(text.String(), credentialform.Spans(text.String()))
		if want := coverage(text.String(), fromEachByte(text.String())); got != want {
			t.Fatalf("Spans of %q cover\n%s, and a search from each byte\n%s", text.String(), got, want)
		}
		if strings.Contains(got, "x") {
			held++
		}
	}
	if held < 1000 {
		t.Errorf("%d of the texts held a credential, too few to test anything", held)
	}
}

func fromEachByte(text string) []credentialform.Span {
	var spans []credentialform.Span
	for _, form := range credentialform.Forms {
		for at := 0; at < len(text); {
			found := form.Whole.FindStringIndex(text[at:])
			if found == nil {
				break
			}
			spans = append(spans, credentialform.Span{From: at + found[0], To: at + found[1]})
			at += found[0] + 1
		}
	}
	return spans
}

func coverage(text string, spans []credentialform.Span) string {
	covered := []byte(strings.Repeat(".", len(text)))
	for _, span := range spans {
		for i := span.From; i < span.To; i++ {
			covered[i] = 'x'
		}
	}
	return string(covered)
}

// A search of each of these from every byte would read some 10^11 bytes, and a line of a log can be
// this long, so a cost that is square in the text's length shows as this test not ending.
func TestALongTextOfOneRepeatedOpeningIsMaskedInItsOwnLength(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		strings.Repeat("xoxb-", 1<<17),
		strings.Repeat("sk-ant-", 1<<16),
		strings.Repeat("-----BEGIN PRIVATE KEY-----", 1<<14),
		strings.Repeat("eyJ", 1<<17) + ".a." + strings.Repeat("s", 43),
	} {
		if got, _ := credentialform.Mask(text); got != credentialform.Mark {
			t.Errorf("Mask of %d bytes that open with %q left %d bytes; want one mark", len(text), text[:3], len(got))
		}
	}
}
